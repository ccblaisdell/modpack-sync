import io
import json
import unittest
import urllib.error
from pathlib import Path
from unittest import mock

from modpack_sync import resolve
from modpack_sync.model import LocalFile, LocalPack, Loader
from modpack_sync.resolve import MAX_BLOB_NON_MOD, ResolveError, modrinth_lookup_sha1, resolve as resolve_pack

DUMMY = Path("/nonexistent")
SHA_A = "a" * 40
SHA_B = "b" * 40
SHA_C = "c" * 40


def local_file(path, sha1, size=10, url=None):
    return LocalFile(path=path, abs_path=DUMMY / path, sha1=sha1, size=size, url=url)


def pack(files):
    return LocalPack(
        pack_id="p",
        name="P",
        launcher="modrinth",
        game_dir=DUMMY,
        minecraft="1.21.1",
        loader=Loader("neoforge", "21.1.267"),
        files=files,
    )


class FakeLookup:
    def __init__(self, known):
        self.known = known
        self.calls = []

    def __call__(self, sha1s):
        self.calls.append(list(sha1s))
        return {s: self.known[s] for s in sha1s if s in self.known}


class FakeResponse(io.BytesIO):
    def __enter__(self):
        return self

    def __exit__(self, *exc):
        return False


def version_obj(sha1, url, other_sha1="f" * 40):
    return {
        "files": [
            {"url": "https://example.invalid/other.jar", "filename": "other.jar",
             "hashes": {"sha1": other_sha1, "sha512": "x"}, "primary": True},
            {"url": url, "filename": "mod.jar",
             "hashes": {"sha1": sha1, "sha512": "y"}, "primary": False},
        ]
    }


class ResolveTests(unittest.TestCase):
    def test_file_with_url_keeps_it_and_is_not_looked_up(self):
        lookup = FakeLookup({})
        entries = resolve_pack(
            pack([local_file("mods/x.jar", SHA_A, url="https://cf.invalid/x.jar")]), lookup
        )
        self.assertEqual(lookup.calls, [])
        self.assertEqual(len(entries), 1)
        self.assertEqual(entries[0].url, "https://cf.invalid/x.jar")
        self.assertFalse(entries[0].is_blob)

    def test_jar_and_zip_hits_get_urls_misses_become_blobs(self):
        lookup = FakeLookup({SHA_A: "https://cdn.invalid/a.jar"})
        files = [
            local_file("mods/a.jar", SHA_A),
            local_file("resourcepacks/b.zip", SHA_B),
            local_file("config/c.json", SHA_C),
        ]
        entries = {e.path: e for e in resolve_pack(pack(files), lookup)}
        self.assertEqual(lookup.calls, [[SHA_A, SHA_B]])
        self.assertEqual(entries["mods/a.jar"].url, "https://cdn.invalid/a.jar")
        self.assertIsNone(entries["resourcepacks/b.zip"].url)
        self.assertIsNone(entries["config/c.json"].url)

    def test_cache_prevents_repeat_lookups_and_is_filled_by_hits(self):
        cache = {SHA_A: "https://cache.invalid/a.jar"}
        lookup = FakeLookup({SHA_B: "https://cdn.invalid/b.jar"})
        entries = {
            e.path: e
            for e in resolve_pack(
                pack([local_file("mods/a.jar", SHA_A), local_file("mods/b.jar", SHA_B)]),
                lookup,
                cache,
            )
        }
        self.assertEqual(lookup.calls, [[SHA_B]])
        self.assertEqual(entries["mods/a.jar"].url, "https://cache.invalid/a.jar")
        self.assertEqual(cache[SHA_B], "https://cdn.invalid/b.jar")

    def test_fully_cached_pack_does_not_call_lookup(self):
        cache = {SHA_A: "https://cache.invalid/a.jar"}
        lookup = FakeLookup({})
        resolve_pack(pack([local_file("mods/a.jar", SHA_A)]), lookup, cache)
        self.assertEqual(lookup.calls, [])

    def test_misses_are_not_cached(self):
        cache = {}
        resolve_pack(pack([local_file("mods/a.jar", SHA_A)]), FakeLookup({}), cache)
        self.assertEqual(cache, {})

    def test_lookup_error_propagates(self):
        def failing(sha1s):
            raise ResolveError("offline")

        with self.assertRaises(ResolveError):
            resolve_pack(pack([local_file("mods/a.jar", SHA_A)]), failing)

    def test_huge_blob_outside_mods_is_dropped(self):
        big = MAX_BLOB_NON_MOD + 1
        files = [
            local_file("config/huge.bin", SHA_A, size=big),
            local_file("config/small.bin", SHA_B, size=MAX_BLOB_NON_MOD),
        ]
        entries = resolve_pack(pack(files), FakeLookup({}))
        self.assertEqual([e.path for e in entries], ["config/small.bin"])

    def test_huge_blob_under_mods_is_kept(self):
        big = MAX_BLOB_NON_MOD + 1
        entries = resolve_pack(
            pack([local_file("mods/huge-unknown.jar", SHA_A, size=big)]), FakeLookup({})
        )
        self.assertEqual(len(entries), 1)
        self.assertTrue(entries[0].is_blob)
        self.assertEqual(entries[0].size, big)

    def test_huge_file_with_url_outside_mods_is_kept(self):
        big = MAX_BLOB_NON_MOD + 1
        entries = resolve_pack(
            pack([local_file("resourcepacks/big.zip", SHA_A, size=big, url="https://x.invalid/b.zip")]),
            FakeLookup({}),
        )
        self.assertEqual(len(entries), 1)
        self.assertEqual(entries[0].url, "https://x.invalid/b.zip")


class FakeUrlopen:
    def __init__(self, responder):
        self.responder = responder
        self.requests = []

    def __call__(self, req, timeout=None):
        body = json.loads(req.data.decode("utf-8"))
        self.requests.append({"req": req, "body": body, "timeout": timeout})
        return self.responder(body)


class ModrinthLookupTests(unittest.TestCase):
    def test_request_shape_and_result_selection(self):
        def responder(body):
            return FakeResponse(json.dumps({s: version_obj(s, f"https://cdn.invalid/{s[:4]}.jar")
                                            for s in body["hashes"] if s == SHA_A}).encode())

        fake = FakeUrlopen(responder)
        with mock.patch("urllib.request.urlopen", fake):
            result = modrinth_lookup_sha1([SHA_A, SHA_B])

        self.assertEqual(result, {SHA_A: f"https://cdn.invalid/{SHA_A[:4]}.jar"})
        self.assertEqual(len(fake.requests), 1)
        req = fake.requests[0]["req"]
        self.assertEqual(req.full_url, "https://api.modrinth.com/v2/version_files")
        self.assertEqual(req.get_method(), "POST")
        self.assertEqual(req.get_header("Content-type"), "application/json")
        self.assertEqual(req.get_header("User-agent"), resolve.USER_AGENT)
        self.assertEqual(fake.requests[0]["body"], {"hashes": [SHA_A, SHA_B], "algorithm": "sha1"})
        self.assertEqual(fake.requests[0]["timeout"], 30)

    def test_picks_file_matching_hash_not_primary(self):
        payload = {SHA_A: version_obj(SHA_A, "https://cdn.invalid/right.jar")}
        fake = FakeUrlopen(lambda body: FakeResponse(json.dumps(payload).encode()))
        with mock.patch("urllib.request.urlopen", fake):
            self.assertEqual(modrinth_lookup_sha1([SHA_A]), {SHA_A: "https://cdn.invalid/right.jar"})

    def test_empty_input_makes_no_request(self):
        fake = FakeUrlopen(lambda body: FakeResponse(b"{}"))
        with mock.patch("urllib.request.urlopen", fake):
            self.assertEqual(modrinth_lookup_sha1([]), {})
        self.assertEqual(fake.requests, [])

    def test_batches_of_500(self):
        hashes = [f"{i:040x}" for i in range(1200)]
        fake = FakeUrlopen(lambda body: FakeResponse(b"{}"))
        with mock.patch("urllib.request.urlopen", fake):
            self.assertEqual(modrinth_lookup_sha1(hashes), {})
        sizes = [len(r["body"]["hashes"]) for r in fake.requests]
        self.assertEqual(sizes, [500, 500, 200])
        sent = [h for r in fake.requests for h in r["body"]["hashes"]]
        self.assertEqual(sent, hashes)

    def test_http_error_raises_resolve_error(self):
        def responder(body):
            raise urllib.error.HTTPError("https://api.modrinth.com/v2/version_files", 500, "boom", {}, None)

        with mock.patch("urllib.request.urlopen", FakeUrlopen(responder)):
            with self.assertRaises(ResolveError):
                modrinth_lookup_sha1([SHA_A])

    def test_network_error_raises_resolve_error(self):
        def responder(body):
            raise urllib.error.URLError("no route to host")

        with mock.patch("urllib.request.urlopen", FakeUrlopen(responder)):
            with self.assertRaises(ResolveError):
                modrinth_lookup_sha1([SHA_A])

    def test_bad_json_raises_resolve_error(self):
        fake = FakeUrlopen(lambda body: FakeResponse(b"<html>oops</html>"))
        with mock.patch("urllib.request.urlopen", fake):
            with self.assertRaises(ResolveError):
                modrinth_lookup_sha1([SHA_A])


if __name__ == "__main__":
    unittest.main()
