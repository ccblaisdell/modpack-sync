"""Tests for the CurseForge fallback: fingerprints, lookup, resolve, config key and publish.

No network: urllib.request.urlopen is patched everywhere it is used.
"""

from __future__ import annotations

import hashlib
import io
import json
import os
import tempfile
import time
import unittest
import urllib.error
from pathlib import Path
from unittest import mock

from modpack_sync import resolve, sync
from modpack_sync.config import CURSEFORGE_KEY_ENV, Config, load_config, write_default_config
from modpack_sync.hashcache import HashCache
from modpack_sync.model import LocalFile, LocalPack, Loader, SourceInstance
from modpack_sync.resolve import ResolveError
from modpack_sync.store import Store

# Fingerprints of synthetic bytes, computed by the implementation and cross-checked against
# packageFingerprint of 14 real CurseForge jars (smallest 8 and six of 100 KB to 1.2 MB).
VECTORS = [
    (b"", 1540447798),
    (b"abc", 1621425345),
    (b"hello world", 2824650221),
    (bytes(range(256)), 2094645347),
]

KEY = "test-key-123"
URLOPEN = "urllib.request.urlopen"


def sha1(data: bytes) -> str:
    return hashlib.sha1(data).hexdigest()


class FakeResponse(io.BytesIO):
    def __enter__(self):
        return self

    def __exit__(self, *exc):
        return False


def cf_body(matches) -> FakeResponse:
    return FakeResponse(json.dumps({"data": {"exactMatches": matches}}).encode("utf-8"))


def cf_match(sha1_value: str, url: str | None, algo: int = 1, file_id: int = 1) -> dict:
    return {
        "id": 99,
        "file": {
            "id": file_id,
            "fileName": "mod.jar",
            "downloadUrl": url,
            "fileFingerprint": 1,
            "hashes": [{"value": sha1_value, "algo": algo}],
        },
    }


class FingerprintTests(unittest.TestCase):
    def test_matches_known_vectors(self) -> None:
        for data, expected in VECTORS:
            with self.subTest(data=data[:12]):
                self.assertEqual(resolve.curseforge_fingerprint(data), expected)

    def test_whitespace_bytes_are_ignored(self) -> None:
        # Tab, LF, CR and space are stripped before hashing.
        self.assertEqual(resolve.curseforge_fingerprint(b"a b\tc\r\nd"), resolve.curseforge_fingerprint(b"abcd"))
        self.assertEqual(resolve.curseforge_fingerprint(b"abcd"), 3376380438)

    def test_other_control_bytes_are_kept(self) -> None:
        # Vertical tab (11) is not whitespace for CurseForge.
        self.assertNotEqual(resolve.curseforge_fingerprint(b"a\x0bb"), resolve.curseforge_fingerprint(b"ab"))

    def test_file_fingerprint_reads_the_file(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "x.jar"
            path.write_bytes(b"hello world")
            self.assertEqual(resolve.curseforge_fingerprint_file(path), 2824650221)
            self.assertEqual(resolve.curseforge_fingerprint_file(str(path)), 2824650221)


class CurseForgeLookupTests(unittest.TestCase):
    def sha(self, i: int) -> str:
        return f"{i:040x}"

    def run_lookup(self, files, responses):
        """Run curseforge_lookup with urlopen returning `responses` in order; returns (result, requests)."""
        requests = []

        def fake_urlopen(req, timeout=None):
            requests.append((req, timeout))
            item = responses.pop(0) if isinstance(responses, list) and responses else cf_body([])
            if isinstance(item, Exception):
                raise item
            return item

        with mock.patch(URLOPEN, side_effect=fake_urlopen):
            result = resolve.curseforge_lookup(files, KEY)
        return result, requests

    def test_request_shape(self) -> None:
        s = self.sha(1)
        _, requests = self.run_lookup([(s, 42)], [cf_body([])])
        self.assertEqual(len(requests), 1)
        req, timeout = requests[0]
        self.assertEqual(req.full_url, "https://api.curseforge.com/v1/fingerprints/432")
        self.assertEqual(req.get_method(), "POST")
        self.assertEqual(timeout, 30)
        headers = {k.lower(): v for k, v in req.header_items()}
        self.assertEqual(headers["x-api-key"], KEY)
        self.assertEqual(headers["content-type"], "application/json")
        self.assertEqual(headers["accept"], "application/json")
        self.assertEqual(headers["user-agent"], resolve.USER_AGENT)
        self.assertEqual(json.loads(req.data), {"fingerprints": [42]})

    def test_empty_input_makes_no_request(self) -> None:
        result, requests = self.run_lookup([], [])
        self.assertEqual(result, {})
        self.assertEqual(requests, [])

    def test_batches_of_1000(self) -> None:
        files = [(self.sha(i), 1000 + i) for i in range(2500)]
        _, requests = self.run_lookup(files, [cf_body([]), cf_body([]), cf_body([])])
        sizes = [len(json.loads(req.data)["fingerprints"]) for req, _ in requests]
        self.assertEqual(sizes, [1000, 1000, 500])

    def test_hits_from_every_batch_are_returned(self) -> None:
        files = [(self.sha(i), i) for i in range(1001)]
        first = cf_body([cf_match(self.sha(0), "https://cdn/0.jar")])
        second = cf_body([cf_match(self.sha(1000), "https://cdn/1000.jar")])
        result, _ = self.run_lookup(files, [first, second])
        self.assertEqual(result, {self.sha(0): "https://cdn/0.jar", self.sha(1000): "https://cdn/1000.jar"})

    def test_null_download_url_is_ignored(self) -> None:
        s = self.sha(1)
        result, _ = self.run_lookup([(s, 1)], [cf_body([cf_match(s, None)])])
        self.assertEqual(result, {})

    def test_sha1_mismatch_is_ignored(self) -> None:
        s, other = self.sha(1), self.sha(2)
        result, _ = self.run_lookup([(s, 1)], [cf_body([cf_match(other, "https://cdn/other.jar")])])
        self.assertEqual(result, {})

    def test_non_sha1_hash_is_ignored(self) -> None:
        s = self.sha(1)
        result, _ = self.run_lookup([(s, 1)], [cf_body([cf_match(s, "https://cdn/x.jar", algo=2)])])
        self.assertEqual(result, {})

    def test_sha1_comparison_is_case_insensitive_and_keeps_caller_spelling(self) -> None:
        s = "AB" + self.sha(1)[2:]
        result, _ = self.run_lookup([(s, 1)], [cf_body([cf_match(s.lower(), "https://cdn/x.jar")])])
        self.assertEqual(result, {s: "https://cdn/x.jar"})

    def test_http_error_raises_resolve_error_without_key(self) -> None:
        err = urllib.error.HTTPError("https://api.curseforge.com", 403, "Forbidden", {}, None)
        with self.assertRaises(ResolveError) as ctx:
            self.run_lookup([(self.sha(1), 1)], [err])
        self.assertIn("403", str(ctx.exception))
        self.assertNotIn(KEY, str(ctx.exception))

    def test_network_error_raises_resolve_error(self) -> None:
        with self.assertRaises(ResolveError):
            self.run_lookup([(self.sha(1), 1)], [urllib.error.URLError("no route")])

    def test_bad_json_raises_resolve_error(self) -> None:
        with self.assertRaises(ResolveError):
            self.run_lookup([(self.sha(1), 1)], [FakeResponse(b"<html>oops</html>")])

    def test_unexpected_shape_is_tolerated_or_raises(self) -> None:
        # A non-object top level is a format failure.
        with self.assertRaises(ResolveError):
            self.run_lookup([(self.sha(1), 1)], [FakeResponse(b"[]")])
        # Missing data/exactMatches just means no matches.
        result, _ = self.run_lookup([(self.sha(1), 1)], [FakeResponse(b"{}")])
        self.assertEqual(result, {})


def make_pack(root: Path, files: dict[str, bytes], *, url_for: dict[str, str] | None = None) -> LocalPack:
    """A LocalPack whose files really exist under `root` (so fingerprints can be computed)."""
    url_for = url_for or {}
    local = []
    for rel, data in files.items():
        path = root / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(data)
        local.append(
            LocalFile(
                path=rel,
                abs_path=path,
                sha1=sha1(data),
                size=len(data),
                url=url_for.get(rel),
            )
        )
    return LocalPack(
        pack_id="p",
        name="P",
        launcher="modrinth",
        game_dir=root,
        minecraft="1.21.1",
        loader=Loader("neoforge", "21.1.267"),
        files=local,
    )


class FakeLookup:
    def __init__(self, known=None):
        self.known = known or {}
        self.calls: list[list[str]] = []

    def __call__(self, sha1s):
        self.calls.append(list(sha1s))
        return {s: self.known[s] for s in sha1s if s in self.known}


class FakeCfLookup:
    def __init__(self, known=None, error: Exception | None = None):
        self.known = known or {}
        self.error = error
        self.calls: list[list[tuple[str, int]]] = []

    def __call__(self, items):
        self.calls.append(list(items))
        if self.error:
            raise self.error
        return {s: self.known[s] for s, _ in items if s in self.known}


class ResolveCurseForgeTests(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)

    def test_cf_is_used_only_for_jars_still_unresolved_after_modrinth(self) -> None:
        pack = make_pack(
            self.root,
            {
                "mods/on-modrinth.jar": b"modrinth-jar",
                "mods/hand-added.jar": b"hand-added-jar",
                "mods/already-url.jar": b"has-url-jar",
                "config/a.json": b"{}",
            },
            url_for={"mods/already-url.jar": "https://example/own.jar"},
        )
        modrinth = FakeLookup({sha1(b"modrinth-jar"): "https://cdn.modrinth/m.jar"})
        cf = FakeCfLookup({sha1(b"hand-added-jar"): "https://edge.forgecdn/h.jar"})
        cache: dict[str, str] = {}

        entries, skipped = resolve.resolve(pack, lookup=modrinth, cache=cache, cf_lookup=cf)

        self.assertEqual(modrinth.calls, [[sha1(b"modrinth-jar"), sha1(b"hand-added-jar")]])
        self.assertEqual(len(cf.calls), 1)
        self.assertEqual([s for s, _ in cf.calls[0]], [sha1(b"hand-added-jar")])
        self.assertEqual(cf.calls[0][0][1], resolve.curseforge_fingerprint(b"hand-added-jar"))
        urls = {e.path: e.url for e in entries if e.url}
        self.assertEqual(urls["mods/hand-added.jar"], "https://edge.forgecdn/h.jar")
        self.assertEqual(urls["mods/on-modrinth.jar"], "https://cdn.modrinth/m.jar")
        self.assertEqual(urls["mods/already-url.jar"], "https://example/own.jar")
        self.assertEqual(skipped, [])

    def test_cf_hits_are_cached_and_cached_sha1s_are_not_looked_up_again(self) -> None:
        pack = make_pack(self.root, {"mods/hand.jar": b"hand"})
        cf = FakeCfLookup({sha1(b"hand"): "https://edge/h.jar"})
        cache: dict[str, str] = {}

        resolve.resolve(pack, lookup=FakeLookup(), cache=cache, cf_lookup=cf)
        self.assertEqual(cache, {sha1(b"hand"): "https://edge/h.jar"})

        cf2 = FakeCfLookup()
        entries, skipped = resolve.resolve(pack, lookup=FakeLookup(), cache=cache, cf_lookup=cf2)
        self.assertEqual(cf2.calls, [])
        self.assertEqual([e.url for e in entries], ["https://edge/h.jar"])
        self.assertEqual(skipped, [])

    def test_no_cf_lookup_means_unresolved_jars_are_skipped(self) -> None:
        pack = make_pack(self.root, {"mods/hand.jar": b"hand"})
        entries, skipped = resolve.resolve(pack, lookup=FakeLookup())
        self.assertEqual([(e.path, e.peer) for e in entries], [("mods/hand.jar", True)])
        self.assertEqual(skipped, [])

    def test_non_jar_files_are_never_sent_to_cf(self) -> None:
        pack = make_pack(self.root, {"config/a.json": b"{}", "mods/hand.jar": b"hand"})
        cf = FakeCfLookup()
        entries, skipped = resolve.resolve(pack, lookup=FakeLookup(), cf_lookup=cf)
        self.assertEqual([s for s, _ in cf.calls[0]], [sha1(b"hand")])
        self.assertEqual([(e.path, e.peer) for e in entries],
                         [("config/a.json", False), ("mods/hand.jar", True)])  # a.json still embedded
        self.assertEqual(skipped, [])

    def test_no_request_when_nothing_is_unresolved(self) -> None:
        pack = make_pack(self.root, {"mods/x.jar": b"x"}, url_for={"mods/x.jar": "https://a/x.jar"})
        cf = FakeCfLookup()
        resolve.resolve(pack, lookup=FakeLookup(), cf_lookup=cf)
        self.assertEqual(cf.calls, [])

    def test_cf_error_propagates(self) -> None:
        pack = make_pack(self.root, {"mods/hand.jar": b"hand"})
        cf = FakeCfLookup(error=ResolveError("down"))
        with self.assertRaises(ResolveError):
            resolve.resolve(pack, lookup=FakeLookup(), cf_lookup=cf)


class ConfigKeyTests(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        env = mock.patch.dict(os.environ)
        env.start()
        self.addCleanup(env.stop)
        os.environ.pop(CURSEFORGE_KEY_ENV, None)

    def write(self, text: str) -> Path:
        path = self.root / "config.toml"
        path.write_text(text, encoding="utf-8")
        return path

    def test_default_is_none(self) -> None:
        self.assertIsNone(load_config(self.write("")).curseforge_api_key)

    def test_key_from_file(self) -> None:
        cfg = load_config(self.write('curseforge_api_key = " abc "\n'))
        self.assertEqual(cfg.curseforge_api_key, "abc")

    def test_env_var_is_fallback(self) -> None:
        os.environ[CURSEFORGE_KEY_ENV] = "from-env"
        self.assertEqual(load_config(self.write("")).curseforge_api_key, "from-env")

    def test_file_wins_over_env_var(self) -> None:
        os.environ[CURSEFORGE_KEY_ENV] = "from-env"
        cfg = load_config(self.write('curseforge_api_key = "from-file"\n'))
        self.assertEqual(cfg.curseforge_api_key, "from-file")

    def test_blank_env_var_means_none(self) -> None:
        os.environ[CURSEFORGE_KEY_ENV] = "   "
        self.assertIsNone(load_config(self.write("")).curseforge_api_key)

    def test_non_string_key_is_rejected(self) -> None:
        with self.assertRaises(ValueError):
            load_config(self.write("curseforge_api_key = 5\n"))

    def test_template_mentions_the_key_as_a_comment(self) -> None:
        path = write_default_config(self.root / "fresh.toml")
        text = path.read_text(encoding="utf-8")
        self.assertIn("# curseforge_api_key", text)
        self.assertIn("console.curseforge.com", text)
        self.assertIsNone(load_config(path).curseforge_api_key)


class PublishCurseForgeTests(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.store = Store(self.root / "sync")
        self.hashes = HashCache(self.root / "hashes.json")
        self.now = time.time() + 3600  # the jar's mtime is "now", well past RECENT_SECONDS

        game = self.root / "inst" / "pack"
        (game / "mods").mkdir(parents=True)
        self.jar = b"hand-added-mod"
        (game / "mods" / "hand.jar").write_bytes(self.jar)
        self.inst = SourceInstance(
            name="Pack",
            launcher="modrinth",
            game_dir=game,
            minecraft="1.21.1",
            loader=Loader("neoforge", "21.1.267"),
            instance_key="k1",
            host="sam",
        )
        self.url = "https://edge.forgecdn.net/hand.jar"

    def publish(self, *, api_key, cf_lookup=None) -> list[str]:
        cfg = Config(sync_dir=self.root / "sync", host="sam", data_dir=self.root / "data", curseforge_api_key=api_key)
        return sync.publish_once(
            cfg,
            self.store,
            self.hashes,
            discover_sources=lambda c: [self.inst],
            now=lambda: self.now,
            in_use=lambda p: False,
            lookup=lambda sha1s: {},
            cf_lookup=cf_lookup,
            url_cache={},
        )

    def defn(self):
        return self.store.latest(self.inst.pack_id)

    def test_key_set_uses_curseforge_url(self) -> None:
        injected = FakeCfLookup({sha1(self.jar): self.url})
        self.assertEqual(self.publish(api_key=KEY, cf_lookup=injected), [self.inst.pack_id])
        self.assertEqual(len(injected.calls), 1)
        urls = {e.path: e.url for e in self.defn().files}
        self.assertEqual(urls, {"mods/hand.jar": self.url})
        self.assertEqual(self.defn().skipped, [])

    def test_key_set_calls_the_real_lookup_with_the_key(self) -> None:
        with mock.patch.object(resolve, "curseforge_lookup", return_value={sha1(self.jar): self.url}) as real:
            self.publish(api_key=KEY)
        real.assert_called_once()
        items, key = real.call_args.args
        self.assertEqual(items, [(sha1(self.jar), resolve.curseforge_fingerprint(self.jar))])
        self.assertEqual(key, KEY)
        self.assertEqual({e.path: e.url for e in self.defn().files}, {"mods/hand.jar": self.url})

    def test_no_key_never_calls_curseforge(self) -> None:
        injected = FakeCfLookup({sha1(self.jar): self.url})
        with mock.patch.object(resolve, "curseforge_lookup") as real:
            self.publish(api_key=None, cf_lookup=injected)
        real.assert_not_called()
        self.assertEqual(injected.calls, [])
        self.assertEqual([(f.path, f.peer) for f in self.defn().files], [("mods/hand.jar", True)])
        self.assertEqual(self.defn().skipped, [])

    def test_curseforge_failure_is_retried_later_not_published(self) -> None:
        injected = FakeCfLookup(error=ResolveError("CurseForge down"))
        self.assertEqual(self.publish(api_key=KEY, cf_lookup=injected), [])
        self.assertIsNone(self.defn())


if __name__ == "__main__":
    unittest.main()
