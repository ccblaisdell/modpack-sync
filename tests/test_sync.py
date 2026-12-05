"""Tests for sync.publish_once / install_once using fakes (no network, temp dirs)."""

from __future__ import annotations

import hashlib
import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from modpack_sync import sync
from modpack_sync.config import Config
from modpack_sync.download import FetchError
from modpack_sync.model import KnownFile, Loader, PackDefinition, SourceInstance
from modpack_sync.resolve import ResolveError

T_NOW = 1_800_000_000.0  # fixed "current" time for the fakes
OLD = T_NOW - 3600  # files last touched an hour ago (not "recent")


class FakeHashes:
    def sha1(self, path: Path) -> str:
        return hashlib.sha1(Path(path).read_bytes()).hexdigest()


class FakeStore:
    """In-memory stand-in for modpack_sync.store.Store."""

    def __init__(self) -> None:
        self.defs: dict[str, list[PackDefinition]] = {}
        self.blobs: dict[str, Path] = {}
        self.published: list[PackDefinition] = []

    def latest(self, pack_id: str) -> PackDefinition | None:
        found = self.defs.get(pack_id)
        return max(found, key=lambda d: d.revision) if found else None

    def latest_all(self) -> dict[str, PackDefinition]:
        return {pid: self.latest(pid) for pid in self.defs if self.defs[pid]}

    def put_blob(self, sha1: str, src: Path) -> None:
        self.blobs.setdefault(sha1, Path(src))

    def has_blob(self, sha1: str) -> bool:
        return sha1 in self.blobs

    def publish(self, defn: PackDefinition) -> Path:
        for entry in defn.files:
            if entry.is_blob and not self.has_blob(entry.sha1):
                raise ValueError("missing blob")
        self.defs.setdefault(defn.pack_id, []).append(defn)
        self.published.append(defn)
        return Path(f"packs/{defn.pack_id}/{defn.revision}.json")


class FakeFetcher:
    """Stand-in for download.Fetcher; prism.install is mocked so fetch is never really called."""

    def fetch(self, entry) -> Path:
        raise AssertionError("fetch should not be called directly in these tests")


def make_game_dir(root: Path, files: dict[str, bytes], mtime: float = OLD) -> Path:
    game = root
    game.mkdir(parents=True, exist_ok=True)
    for rel, data in files.items():
        p = game / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_bytes(data)
        os.utime(p, (mtime, mtime))
    return game


def make_instance(game: Path, name: str, launcher: str = "modrinth") -> SourceInstance:
    return SourceInstance(
        name=name,
        launcher=launcher,
        game_dir=game,
        minecraft="1.21.1",
        loader=Loader("neoforge", "21.1.267"),
        known_files={},
    )


class PublishTests(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.root = Path(self._tmp.name)
        self.cfg = Config(sync_dir=self.root / "sync", host="sam", data_dir=self.root / "data")
        self.store = FakeStore()
        self.hashes = FakeHashes()
        self.url_cache: dict[str, str] = {}

    def tearDown(self) -> None:
        self._tmp.cleanup()

    def publish(self, instances, *, now=T_NOW, in_use=lambda p: False, lookup=None) -> list[str]:
        def no_lookup(sha1s):
            return {}

        return sync.publish_once(
            self.cfg,
            self.store,
            self.hashes,
            discover_sources=lambda cfg: list(instances),
            now=lambda: now,
            in_use=in_use,
            lookup=lookup or no_lookup,
            url_cache=self.url_cache,
        )

    def test_unchanged_content_does_not_republish(self) -> None:
        game = make_game_dir(self.root / "inst" / "fresh", {"config/a.json": b"{}"})
        inst = make_instance(game, "Fresh Pack")

        first = self.publish([inst], now=T_NOW)
        second = self.publish([inst], now=T_NOW + 3600)

        self.assertEqual(first, ["fresh-pack"])
        self.assertEqual(second, [])
        self.assertEqual(len(self.store.published), 1)

    def test_changed_content_publishes_new_revision(self) -> None:
        game = make_game_dir(self.root / "inst" / "fresh", {"config/a.json": b"{}"})
        inst = make_instance(game, "Fresh Pack")
        self.publish([inst], now=T_NOW)
        first_defn = self.store.latest("fresh-pack")

        (game / "config" / "a.json").write_bytes(b'{"changed": true}')
        os.utime(game / "config" / "a.json", (OLD, OLD))
        published = self.publish([inst], now=T_NOW + 3600)

        self.assertEqual(published, ["fresh-pack"])
        self.assertEqual(len(self.store.published), 2)
        latest = self.store.latest("fresh-pack")
        self.assertNotEqual(latest.revision, first_defn.revision)
        self.assertNotEqual(latest.content_hash, first_defn.content_hash)
        self.assertEqual(latest.origin_host, "sam")
        self.assertEqual(latest.origin_launcher, "modrinth")

    def test_in_use_instance_is_skipped(self) -> None:
        game = make_game_dir(self.root / "inst" / "busy", {"config/a.json": b"{}"})
        inst = make_instance(game, "Busy Pack")

        published = self.publish([inst], in_use=lambda p: p == game)

        self.assertEqual(published, [])
        self.assertEqual(self.store.published, [])

    def test_recently_modified_instance_is_skipped(self) -> None:
        game = make_game_dir(self.root / "inst" / "editing", {"config/a.json": b"{}"}, mtime=T_NOW - 5)
        inst = make_instance(game, "Editing Pack")

        published = self.publish([inst], now=T_NOW)

        self.assertEqual(published, [])
        self.assertEqual(self.store.published, [])

    def test_resolve_error_on_one_pack_does_not_stop_others(self) -> None:
        bad_game = make_game_dir(self.root / "inst" / "aaa", {"mods/bad.jar": b"bad jar"})
        good_game = make_game_dir(self.root / "inst" / "zzz", {"config/a.json": b"{}"})
        bad_sha1 = hashlib.sha1(b"bad jar").hexdigest()

        def lookup(sha1s):
            if bad_sha1 in sha1s:
                raise ResolveError("modrinth is down")
            return {}

        published = self.publish(
            [make_instance(bad_game, "AAA Pack"), make_instance(good_game, "ZZZ Pack")], lookup=lookup
        )

        self.assertEqual(published, ["zzz-pack"])
        self.assertEqual([d.pack_id for d in self.store.published], ["zzz-pack"])

    def test_duplicate_pack_id_uses_newest_mtime(self) -> None:
        older = make_game_dir(self.root / "inst" / "old", {"config/a.json": b"old"}, mtime=OLD - 1000)
        newer = make_game_dir(self.root / "inst" / "new", {"config/a.json": b"new"}, mtime=OLD)
        published = self.publish(
            [
                make_instance(older, "Same Pack", "modrinth"),
                make_instance(newer, "Same Pack", "curseforge"),
            ]
        )

        self.assertEqual(published, ["same-pack"])
        defn = self.store.latest("same-pack")
        self.assertEqual(defn.files[0].sha1, hashlib.sha1(b"new").hexdigest())
        self.assertEqual(defn.origin_launcher, "curseforge")

    def test_known_urls_are_kept_without_lookup(self) -> None:
        game = make_game_dir(self.root / "inst" / "cf", {"mods/x.jar": b"jar bytes"})
        inst = make_instance(game, "CF Pack", "curseforge")
        inst.known_files = {
            "x.jar": KnownFile(url="https://example.invalid/x.jar", sha1=hashlib.sha1(b"jar bytes").hexdigest())
        }
        self.publish([inst])

        entry = self.store.latest("cf-pack").files[0]
        self.assertEqual(entry.url, "https://example.invalid/x.jar")
        self.assertFalse(entry.is_blob)


class InstallTests(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.root = Path(self._tmp.name)
        self.store = FakeStore()
        self.cfg = Config(sync_dir=self.root / "sync", host="sam", data_dir=self.root / "data")
        self.fetcher = FakeFetcher()  # prism.install is mocked; the fetcher is only passed through

        self.patcher_prism = patch("modpack_sync.sync.prism")
        self.patcher_paths = patch("modpack_sync.sync.paths")
        self.mock_prism = self.patcher_prism.start()
        self.mock_paths = self.patcher_paths.start()
        self.addCleanup(self.patcher_prism.stop)
        self.addCleanup(self.patcher_paths.stop)
        self.addCleanup(self._tmp.cleanup)

        self.prism_root = self.root / "prism"
        self.instances = self.root / "prism" / "instances"
        self.mock_paths.prism_dirs.return_value = [self.prism_root]
        self.mock_paths.prism_instances_dir.return_value = self.instances
        self.mock_prism.installed_revision.return_value = None
        self.mock_prism.instance_dir.side_effect = lambda d, pid: Path(d) / f"msync-{pid}"

    def add_pack(self, pack_id: str) -> PackDefinition:
        defn = PackDefinition(
            pack_id=pack_id,
            name=pack_id.title(),
            revision="20261205T230000Z-alex",
            origin_host="alex",
            origin_launcher="modrinth",
            minecraft="1.21.1",
            loader=Loader("neoforge", "21.1.267"),
            files=[],
        )
        self.store.defs.setdefault(pack_id, []).append(defn)
        return defn

    def install(self, *, local=frozenset(), in_use=lambda p: False, install_own=False) -> list[str]:
        self.cfg.install_own_packs = install_own
        return sync.install_once(
            self.cfg, self.store, self.fetcher, local_pack_ids=set(local), in_use=in_use
        )

    def test_own_packs_are_skipped(self) -> None:
        self.add_pack("mine")
        self.add_pack("theirs")

        installed = self.install(local={"mine"})

        self.assertEqual(installed, ["theirs"])
        installed_ids = [c.args[0].pack_id for c in self.mock_prism.install.call_args_list]
        self.assertEqual(installed_ids, ["theirs"])

    def test_own_packs_installed_when_enabled(self) -> None:
        self.add_pack("mine")
        self.add_pack("theirs")

        installed = self.install(local={"mine"}, install_own=True)

        self.assertEqual(sorted(installed), ["mine", "theirs"])

    def test_up_to_date_pack_is_skipped(self) -> None:
        defn = self.add_pack("fresh")
        self.mock_prism.installed_revision.return_value = defn.revision

        installed = self.install()

        self.assertEqual(installed, [])
        self.mock_prism.install.assert_not_called()

    def test_outdated_pack_is_installed(self) -> None:
        self.add_pack("fresh")
        self.mock_prism.installed_revision.return_value = "20200101T000000Z-old"

        installed = self.install()

        self.assertEqual(installed, ["fresh"])
        self.mock_prism.install.assert_called_once()

    def test_in_use_instance_is_skipped(self) -> None:
        self.add_pack("busy")

        installed = self.install(in_use=lambda p: Path(p).name == "msync-busy")

        self.assertEqual(installed, [])
        self.mock_prism.install.assert_not_called()

    def test_fetch_error_does_not_stop_other_packs(self) -> None:
        self.add_pack("aaa-bad")
        self.add_pack("bbb-good")

        def fake_install(defn, instances_dir, fetch):
            if defn.pack_id == "aaa-bad":
                raise FetchError("download failed")

        self.mock_prism.install.side_effect = fake_install

        installed = self.install()

        self.assertEqual(installed, ["bbb-good"])
        self.assertEqual(self.mock_prism.install.call_count, 2)


if __name__ == "__main__":
    unittest.main()
