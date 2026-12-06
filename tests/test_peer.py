"""Tests for peer.py: token, address book, PeerServer, fetch_from_peers, and peer fetching
through sync.fetch_pack. Real servers run on 127.0.0.1 with ephemeral ports; nothing leaves
the machine and the home directory is never touched.
"""

from __future__ import annotations

import hashlib
import http.client
import http.server
import ipaddress
import json
import socket
import tempfile
import threading
import unittest
from pathlib import Path
from unittest.mock import patch

from modpack_sync import peer, prism, sync
from modpack_sync.config import Config, load_config
from modpack_sync.download import Fetcher, FetchError
from modpack_sync.model import FileEntry, Loader, PackDefinition, SourceInstance
from modpack_sync.store import Store

T_NOW = 1_800_000_000.0
DAY = 86400
TOKEN = "1" * 64
OTHER_TOKEN = "2" * 64
CONFLICT_TOKEN = "3" * 64


def sha1(data: bytes) -> str:
    return hashlib.sha1(data).hexdigest()


class TempCase(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        self.root = Path(self._tmp.name)
        self.sync_dir = self.root / "sync"
        self.sync_dir.mkdir()


def write_peer_record(sync_dir: Path, host: str, port: int, addresses: list[str]) -> None:
    d = Path(sync_dir) / peer.PEERS_DIR
    d.mkdir(parents=True, exist_ok=True)
    rec = {"host": host, "port": port, "addresses": addresses, "updated": T_NOW}
    (d / f"{host}.json").write_text(json.dumps(rec), encoding="utf-8")


def closed_port() -> int:
    """A loopback port nothing listens on (connection refused)."""
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


class TokenTests(TempCase):
    def test_ensure_token_creates_once_and_is_stable(self) -> None:
        first = peer.ensure_token(self.sync_dir)
        self.assertRegex(first, r"^[0-9a-f]{64}$")
        self.assertEqual(peer.ensure_token(self.sync_dir), first)
        self.assertEqual((self.sync_dir / peer.TOKEN_FILE).read_text(encoding="utf-8"), first + "\n")
        self.assertEqual(peer.accepted_tokens(self.sync_dir), {first})

    def test_existing_token_is_kept(self) -> None:
        (self.sync_dir / peer.TOKEN_FILE).write_text(TOKEN + "\n", encoding="utf-8")
        self.assertEqual(peer.ensure_token(self.sync_dir), TOKEN)

    def test_invalid_token_file_is_not_overwritten(self) -> None:
        path = self.sync_dir / peer.TOKEN_FILE
        path.write_text("", encoding="utf-8")  # e.g. Syncthing still writing it
        with self.assertRaises(OSError):
            peer.ensure_token(self.sync_dir)
        self.assertEqual(path.read_text(encoding="utf-8"), "")

    def test_conflict_copies_are_accepted_and_junk_is_not(self) -> None:
        (self.sync_dir / peer.TOKEN_FILE).write_text(TOKEN + "\n", encoding="utf-8")
        conflict = f"{peer.TOKEN_FILE}.sync-conflict-20261206-101010-ABCDEFG"
        (self.sync_dir / conflict).write_text(CONFLICT_TOKEN + "\n", encoding="utf-8")
        (self.sync_dir / f"{peer.TOKEN_FILE}.bad").write_text("not a token", encoding="utf-8")
        (self.sync_dir / "unrelated.txt").write_text(OTHER_TOKEN, encoding="utf-8")
        self.assertEqual(peer.accepted_tokens(self.sync_dir), {TOKEN, CONFLICT_TOKEN})
        self.assertEqual(peer.ensure_token(self.sync_dir), TOKEN)


class AddressBookTests(TempCase):
    def test_write_self_then_read_peers(self) -> None:
        dest = peer.write_self(self.sync_dir, "sam", 47621, now=lambda: 123.0)
        self.assertEqual(dest, self.sync_dir / "peers" / "sam.json")
        rec = peer.read_peers(self.sync_dir)["sam"]
        self.assertEqual(rec["host"], "sam")
        self.assertEqual(rec["port"], 47621)
        self.assertEqual(rec["updated"], 123.0)
        for addr in rec["addresses"]:
            parsed = ipaddress.IPv4Address(addr)  # raises if not IPv4
            self.assertFalse(parsed.is_loopback)

    def test_local_addresses_never_include_loopback(self) -> None:
        for addr in peer.local_addresses():
            self.assertFalse(ipaddress.IPv4Address(addr).is_loopback)

    def test_read_peers_ignores_conflicts_temp_files_and_bad_records(self) -> None:
        write_peer_record(self.sync_dir, "bea", 47621, ["192.168.1.20"])
        d = self.sync_dir / "peers"
        (d / "bea.sync-conflict-20261206-101010-XYZ.json").write_text(json.dumps({"host": "x"}))
        (d / ".tmp-123.json").write_text("{}")
        (d / "broken.json").write_text("{not json")
        (d / "wrong.json").write_text(json.dumps({"host": "w", "port": "x", "addresses": []}))
        self.assertEqual(list(peer.read_peers(self.sync_dir)), ["bea"])

    def test_read_peers_with_no_folder_is_empty(self) -> None:
        self.assertEqual(peer.read_peers(self.sync_dir), {})

    def test_peers_folder_does_not_show_up_as_packs(self) -> None:
        peer.write_self(self.sync_dir, "sam", 47621)
        self.assertEqual(Store(self.sync_dir).latest_all(), {})


class ServerTests(TempCase):
    def setUp(self) -> None:
        super().setUp()
        (self.sync_dir / peer.TOKEN_FILE).write_text(TOKEN + "\n", encoding="utf-8")
        self.game = self.root / "game"
        (self.game / "mods").mkdir(parents=True)
        self.data = b"hand-added mod bytes"
        self.jar = self.game / "mods" / "hand.jar"
        self.jar.write_bytes(self.data)
        self.sha = sha1(self.data)
        self.server = peer.PeerServer(self.sync_dir, 0, bind="127.0.0.1")
        self.addCleanup(self.server.close)
        self.server.set_index({self.sha: self.jar})
        self.server.start()

    def get(self, path: str, token: str | None = TOKEN) -> tuple[int, bytes]:
        conn = http.client.HTTPConnection("127.0.0.1", self.server.port, timeout=5)
        try:
            headers = {} if token is None else {peer.TOKEN_HEADER: token}
            conn.request("GET", path, headers=headers)
            resp = conn.getresponse()
            return resp.status, resp.read()
        finally:
            conn.close()

    def test_indexed_file_with_valid_token_is_served(self) -> None:
        status, body = self.get(f"/file/{self.sha}")
        self.assertEqual(status, 200)
        self.assertEqual(body, self.data)

    def test_wrong_or_missing_token_is_403(self) -> None:
        self.assertEqual(self.get(f"/file/{self.sha}", token=OTHER_TOKEN)[0], 403)
        self.assertEqual(self.get(f"/file/{self.sha}", token="")[0], 403)
        self.assertEqual(self.get(f"/file/{self.sha}", token=None)[0], 403)

    def test_unknown_sha1_is_404(self) -> None:
        self.assertEqual(self.get(f"/file/{'f' * 40}")[0], 404)

    def test_paths_other_than_file_sha1_are_404(self) -> None:
        for path in ("/", "/file/", "/file/../game", f"/file/{self.sha}/x", "/packs", "/file/xyz"):
            with self.subTest(path=path):
                self.assertEqual(self.get(path)[0], 404)

    def test_file_whose_content_changed_is_not_served(self) -> None:
        self.jar.write_bytes(b"tampered")
        status, body = self.get(f"/file/{self.sha}")
        self.assertEqual(status, 404)
        self.assertNotIn(b"tampered", body)

    def test_token_removed_from_folder_stops_working(self) -> None:
        (self.sync_dir / peer.TOKEN_FILE).write_text(OTHER_TOKEN + "\n", encoding="utf-8")
        self.assertEqual(self.get(f"/file/{self.sha}")[0], 403)
        self.assertEqual(self.get(f"/file/{self.sha}", token=OTHER_TOKEN)[0], 200)

    def test_index_refresh_takes_effect(self) -> None:
        self.server.set_index({})
        self.assertEqual(self.get(f"/file/{self.sha}")[0], 404)

    def test_one_log_line_per_request_and_no_token_in_it(self) -> None:
        with self.assertLogs("modpack_sync.peer", level="INFO") as logs:
            self.get(f"/file/{self.sha}")
            self.get(f"/file/{self.sha}", token=OTHER_TOKEN)
            self.get(f"/file/{'f' * 40}")
        self.assertEqual(len(logs.records), 3)
        text = "\n".join(logs.output)
        self.assertNotIn(TOKEN, text)
        self.assertNotIn(OTHER_TOKEN, text)

    def test_bind_conflict_raises_oserror(self) -> None:
        with self.assertRaises(OSError):
            peer.PeerServer(self.sync_dir, self.server.port, bind="127.0.0.1")


class CountingServer(peer.PeerServer):
    def __init__(self, *args, **kwargs) -> None:
        self.hits = 0
        super().__init__(*args, **kwargs)

    def resolve(self, sha1: str):
        self.hits += 1
        return super().resolve(sha1)


class FetchFromPeersTests(TempCase):
    def setUp(self) -> None:
        super().setUp()
        (self.sync_dir / peer.TOKEN_FILE).write_text(TOKEN + "\n", encoding="utf-8")
        self.data = b"a hand-added library jar"
        self.sha = sha1(self.data)
        self.src = self.root / "src.jar"
        self.src.write_bytes(self.data)
        self.dest = self.root / "out" / "x.part"

    def serve(self, index: dict | None = None) -> CountingServer:
        server = CountingServer(self.sync_dir, 0, bind="127.0.0.1")
        self.addCleanup(server.close)
        server.set_index({self.sha: self.src} if index is None else index)
        server.start()
        return server

    def test_prefers_origin_host(self) -> None:
        origin = self.serve()
        other = self.serve()
        write_peer_record(self.sync_dir, "alex", origin.port, ["127.0.0.1"])
        write_peer_record(self.sync_dir, "bea", other.port, ["127.0.0.1"])

        ok = peer.fetch_from_peers(self.sync_dir, self.sha, self.dest, "alex", "sam")

        self.assertTrue(ok)
        self.assertEqual(self.dest.read_bytes(), self.data)
        self.assertEqual((origin.hits, other.hits), (1, 0))

    def test_falls_back_to_another_peer_when_origin_is_down(self) -> None:
        other = self.serve()
        write_peer_record(self.sync_dir, "alex", closed_port(), ["127.0.0.1"])
        write_peer_record(self.sync_dir, "bea", other.port, ["127.0.0.1"])

        self.assertTrue(peer.fetch_from_peers(self.sync_dir, self.sha, self.dest, "alex", "sam"))
        self.assertEqual(self.dest.read_bytes(), self.data)

    def test_falls_back_when_origin_no_longer_has_the_file(self) -> None:
        origin = self.serve(index={})
        other = self.serve()
        write_peer_record(self.sync_dir, "alex", origin.port, ["127.0.0.1"])
        write_peer_record(self.sync_dir, "bea", other.port, ["127.0.0.1"])

        self.assertTrue(peer.fetch_from_peers(self.sync_dir, self.sha, self.dest, "alex", "sam"))
        self.assertEqual(self.dest.read_bytes(), self.data)

    def test_tries_each_address_in_turn(self) -> None:
        write_peer_record(self.sync_dir, "alex", 47621, ["192.168.1.10", "100.64.0.5"])
        with patch.object(peer, "_download", side_effect=[False, True]) as download:
            self.assertTrue(peer.fetch_from_peers(self.sync_dir, self.sha, self.dest, "alex", "sam"))
        self.assertEqual([c.args[0] for c in download.call_args_list], ["192.168.1.10", "100.64.0.5"])

    def test_own_host_is_never_asked(self) -> None:
        mine = self.serve()
        write_peer_record(self.sync_dir, "sam", mine.port, ["127.0.0.1"])
        self.assertFalse(peer.fetch_from_peers(self.sync_dir, self.sha, self.dest, "sam", "sam"))
        self.assertEqual(mine.hits, 0)

    def test_returns_false_when_nobody_has_it(self) -> None:
        none = self.serve(index={})
        write_peer_record(self.sync_dir, "alex", none.port, ["127.0.0.1"])
        write_peer_record(self.sync_dir, "bea", closed_port(), ["127.0.0.1"])

        self.assertFalse(peer.fetch_from_peers(self.sync_dir, self.sha, self.dest, "alex", "sam"))
        self.assertFalse(self.dest.exists())

    def test_no_token_means_no_fetch(self) -> None:
        (self.sync_dir / peer.TOKEN_FILE).unlink()
        server = self.serve()
        write_peer_record(self.sync_dir, "alex", server.port, ["127.0.0.1"])
        self.assertFalse(peer.fetch_from_peers(self.sync_dir, self.sha, self.dest, "alex", "sam"))
        self.assertEqual(server.hits, 0)

    def test_bytes_that_do_not_match_the_sha1_are_rejected(self) -> None:
        class Liar(http.server.BaseHTTPRequestHandler):
            def do_GET(self) -> None:
                self.send_response(200)
                self.send_header("Content-Length", "5")
                self.end_headers()
                self.wfile.write(b"evil!")

            def log_message(self, *args) -> None:
                pass

        liar = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Liar)
        threading.Thread(target=liar.serve_forever, daemon=True).start()
        self.addCleanup(liar.server_close)
        self.addCleanup(liar.shutdown)
        write_peer_record(self.sync_dir, "alex", liar.server_address[1], ["127.0.0.1"])

        self.assertFalse(peer.fetch_from_peers(self.sync_dir, self.sha, self.dest, "alex", "sam"))
        self.assertFalse(self.dest.exists())


class ServeIndexTests(TempCase):
    def setUp(self) -> None:
        super().setUp()
        self.cfg = Config(sync_dir=self.sync_dir, host="sam", data_dir=self.root / "data")
        self.store = Store(self.sync_dir)
        self.game = self.root / "inst" / "game"
        (self.game / "mods").mkdir(parents=True)
        self.jar_bytes = b"hand jar"
        (self.game / "mods" / "hand.jar").write_bytes(self.jar_bytes)
        self.inst = SourceInstance(
            name="Mine", launcher="modrinth", game_dir=self.game, minecraft="1.21.1",
            loader=Loader("neoforge", "21.1.267"), instance_key="k1", host="sam",
        )

    def test_source_instance_peer_entries_are_indexed(self) -> None:
        jar_sha = sha1(self.jar_bytes)
        self.store.publish(PackDefinition(
            pack_id=self.inst.pack_id, name="Mine", revision="20261205T230000Z-sam",
            origin_host="sam", origin_launcher="modrinth", minecraft="1.21.1",
            loader=Loader("neoforge", "21.1.267"),
            files=[
                FileEntry("mods/hand.jar", jar_sha, len(self.jar_bytes), peer=True),
                FileEntry.embed("config/a.json", sha1(b"{}"), b"{}"),
            ],
        ))
        with patch.object(sync, "discover_local", return_value=[self.inst]), \
                patch.object(peer, "paths") as mock_paths:
            mock_paths.prism_dirs.return_value = []
            index = peer.build_serve_index(self.cfg, self.store)

        self.assertEqual(index, {jar_sha: self.game / "mods" / "hand.jar"})

    def test_prism_state_file_entries_are_indexed(self) -> None:
        prism_root = self.root / "prism"
        instances = prism_root / "instances"
        game = instances / "msync-fresh" / "minecraft"
        (game / "mods").mkdir(parents=True)
        (game / "mods" / "lib.jar").write_bytes(b"lib")
        lib_sha = sha1(b"lib")
        state = {
            "pack_id": "fresh", "revision": "r",
            "files": {"mods/lib.jar": lib_sha, "../escape.jar": "a" * 40, "saves/w.dat": "b" * 40},
        }
        (game / prism.STATE_FILE).write_text(json.dumps(state), encoding="utf-8")

        with patch.object(sync, "discover_local", return_value=[]), \
                patch.object(peer, "paths") as mock_paths:
            mock_paths.prism_dirs.return_value = [prism_root]
            mock_paths.prism_instances_dir.side_effect = lambda d: Path(d) / "instances"
            index = peer.build_serve_index(self.cfg, self.store)

        self.assertEqual(index, {lib_sha: game / "mods" / "lib.jar"})


class PeerFetchPackTests(TempCase):
    """sync.fetch_pack with peer entries, through the real Fetcher and client."""

    def setUp(self) -> None:
        super().setUp()
        (self.sync_dir / peer.TOKEN_FILE).write_text(TOKEN + "\n", encoding="utf-8")
        self.cfg = Config(sync_dir=self.sync_dir, host="sam", data_dir=self.root / "data")
        self.store = Store(self.sync_dir)
        self.plain = b'{"fov": 70}'
        self.jar = b"a jar only alex has"
        self.revision = "20261205T230000Z-alex"
        self.defn = PackDefinition(
            pack_id="fresh", name="Fresh", revision=self.revision, origin_host="alex",
            origin_launcher="modrinth", minecraft="1.21.1", loader=Loader("neoforge", "21.1.267"),
            files=[
                FileEntry.embed("config/a.json", sha1(self.plain), self.plain),
                FileEntry("mods/hand.jar", sha1(self.jar), len(self.jar), peer=True),
            ],
            source_modified=T_NOW - DAY,
        )
        self.store.publish(self.defn)

        prism_patch = patch("modpack_sync.sync.paths")
        mock_paths = prism_patch.start()
        self.addCleanup(prism_patch.stop)
        self.prism_root = self.root / "prism"
        self.instances = self.prism_root / "instances"
        mock_paths.prism_dirs.return_value = [self.prism_root]
        mock_paths.prism_instances_dir.side_effect = lambda d: Path(d) / "instances"
        mock_paths.cache_dir.return_value = self.root / "cache"
        self.assertEqual(
            sync.stubs_once(self.cfg, self.store, local_pack_ids=set(), now=lambda: T_NOW), ["fresh"]
        )
        self.instance = prism.instance_dir(self.instances, "fresh")

    def snapshot(self) -> dict:
        out = {}
        for p in sorted(self.instance.rglob("*")):
            out[p.relative_to(self.instance).as_posix()] = "<dir>" if p.is_dir() else p.read_bytes()
        return out

    def test_peer_file_is_fetched_from_origin_host(self) -> None:
        src = self.root / "alex-game" / "mods" / "hand.jar"
        src.parent.mkdir(parents=True)
        src.write_bytes(self.jar)
        origin = CountingServer(self.sync_dir, 0, bind="127.0.0.1")
        self.addCleanup(origin.close)
        origin.set_index({sha1(self.jar): src})
        origin.start()
        write_peer_record(self.sync_dir, "alex", origin.port, ["127.0.0.1"])

        sync.fetch_pack(self.cfg, "fresh")

        game = prism.game_dir(self.instance)
        self.assertEqual((game / "mods" / "hand.jar").read_bytes(), self.jar)
        self.assertEqual((game / "config" / "a.json").read_bytes(), self.plain)
        self.assertEqual(prism.installed_revision(self.instances, "fresh"), self.revision)

    def test_unavailable_peer_file_fails_naming_origin_and_leaves_instance_unchanged(self) -> None:
        before = self.snapshot()

        with self.assertRaises(sync.FetchFailed) as ctx:
            sync.fetch_pack(self.cfg, "fresh")

        message = str(ctx.exception)
        self.assertIn("1 file(s) for Fresh are only on alex", message)
        self.assertIn("turn alex on and press Play again", message)
        self.assertEqual(self.snapshot(), before)
        self.assertIsNone(prism.installed_revision(self.instances, "fresh"))

    def test_missing_peer_files_are_counted_together(self) -> None:
        more = [
            FileEntry("mods/one.jar", sha1(b"1"), 1, peer=True),
            FileEntry("mods/two.jar", sha1(b"2"), 1, peer=True),
        ]
        self.store.publish(PackDefinition(
            pack_id="fresh", name="Fresh", revision="20261206T000000Z-alex",
            origin_host="alex", origin_launcher="modrinth", minecraft="1.21.1",
            loader=Loader("neoforge", "21.1.267"), files=self.defn.files + more,
            source_modified=T_NOW - DAY,
        ))
        with self.assertRaises(sync.FetchFailed) as ctx:
            sync.fetch_pack(self.cfg, "fresh")
        self.assertIn("3 file(s) for Fresh are only on alex", str(ctx.exception))

    def test_dead_origin_is_tried_once_per_fetch_not_once_per_file(self) -> None:
        many = [
            FileEntry(f"mods/hand{i:02d}.jar", sha1(bytes([i])), 1, peer=True) for i in range(20)
        ]
        self.store.publish(PackDefinition(
            pack_id="fresh", name="Fresh", revision="20261206T000000Z-alex",
            origin_host="alex", origin_launcher="modrinth", minecraft="1.21.1",
            loader=Loader("neoforge", "21.1.267"), files=self.defn.files[:1] + many,
            source_modified=T_NOW - DAY,
        ))
        dead_port = closed_port()
        write_peer_record(self.sync_dir, "alex", dead_port, ["127.0.0.1"])

        with patch.object(peer, "_download", wraps=peer._download) as download:
            with self.assertRaises(sync.FetchFailed) as ctx:
                sync.fetch_pack(self.cfg, "fresh")

        self.assertEqual(download.call_count, 1)  # the dead address was tried once only
        self.assertIn("20 file(s) for Fresh are only on alex", str(ctx.exception))

    def test_a_fetcher_without_peer_support_fails_cleanly(self) -> None:
        fetcher = Fetcher(self.root / "c2")
        with self.assertRaises(FetchError):
            fetcher.fetch(self.defn.files[1])


class FetcherPeerHookTests(TempCase):
    def test_peer_entry_goes_through_peer_fetch_and_is_verified(self) -> None:
        data = b"peer bytes"
        entry = FileEntry("mods/p.jar", sha1(data), len(data), peer=True)
        calls = []

        def peer_fetch(e, tmp):
            calls.append(e.path)
            tmp.write_bytes(data)

        fetcher = Fetcher(self.root / "cache", peer_fetch=peer_fetch)
        path = fetcher.fetch(entry)
        self.assertEqual(path.read_bytes(), data)
        self.assertEqual(calls, ["mods/p.jar"])
        self.assertEqual(fetcher.fetch(entry), path)  # now cached: no second call
        self.assertEqual(calls, ["mods/p.jar"])

    def test_peer_copy_with_wrong_sha1_is_rejected_and_not_cached(self) -> None:
        entry = FileEntry("mods/p.jar", sha1(b"right"), 5, peer=True)

        def peer_fetch(e, tmp):
            tmp.write_bytes(b"wrong")

        fetcher = Fetcher(self.root / "cache", peer_fetch=peer_fetch)
        with self.assertRaises(FetchError):
            fetcher.fetch(entry)
        self.assertFalse(fetcher.cache_path(entry.sha1).exists())
        self.assertEqual(list((self.root / "cache").rglob(".*.part")), [])

    def test_peer_entry_without_peer_support_raises_fetch_error(self) -> None:
        entry = FileEntry("mods/p.jar", sha1(b"x"), 1, peer=True)
        with self.assertRaises(FetchError):
            Fetcher(self.root / "cache").fetch(entry)


class PeerPortConfigTests(TempCase):
    def test_default_and_explicit_port(self) -> None:
        path = self.root / "config.toml"
        path.write_text("", encoding="utf-8")
        self.assertEqual(load_config(path).peer_port, 47621)
        path.write_text("peer_port = 50000\n", encoding="utf-8")
        self.assertEqual(load_config(path).peer_port, 50000)

    def test_out_of_range_port_is_rejected(self) -> None:
        path = self.root / "config.toml"
        for bad in ("0", "70000", "true"):
            with self.subTest(value=bad):
                path.write_text(f"peer_port = {bad}\n", encoding="utf-8")
                with self.assertRaises(ValueError):
                    load_config(path)


if __name__ == "__main__":
    unittest.main()
