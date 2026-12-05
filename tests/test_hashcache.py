"""Tests for modpack_sync.hashcache. Temp dirs only."""

import hashlib
import json
import os
import tempfile
import unittest
from pathlib import Path

from modpack_sync.hashcache import HashCache


class HashCacheTests(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.cache_file = self.root / "cache" / "hashes.json"

    def make_file(self, name: str, data: bytes) -> Path:
        p = self.root / name
        p.write_bytes(data)
        return p

    def test_sha1_matches_hashlib(self) -> None:
        data = b"hello world" * 300_000  # larger than one read chunk
        f = self.make_file("big.bin", data)
        cache = HashCache(self.cache_file)
        self.assertEqual(cache.sha1(f), hashlib.sha1(data).hexdigest())

    def test_missing_cache_file_is_empty(self) -> None:
        f = self.make_file("a.txt", b"abc")
        cache = HashCache(self.root / "does-not-exist.json")
        self.assertEqual(cache.sha1(f), hashlib.sha1(b"abc").hexdigest())

    def test_corrupt_cache_file_is_ignored(self) -> None:
        self.cache_file.parent.mkdir(parents=True)
        self.cache_file.write_text("{not json", encoding="utf-8")
        f = self.make_file("a.txt", b"abc")
        with self.assertLogs("modpack_sync.hashcache", level="WARNING"):
            cache = HashCache(self.cache_file)
        self.assertEqual(cache.sha1(f), hashlib.sha1(b"abc").hexdigest())

    def test_malformed_entries_are_skipped(self) -> None:
        f = self.make_file("a.txt", b"abc")
        self.cache_file.parent.mkdir(parents=True)
        self.cache_file.write_text(
            json.dumps({str(f): {"size": "x", "mtime_ns": 1, "sha1": "zz"}}), encoding="utf-8"
        )
        cache = HashCache(self.cache_file)
        self.assertEqual(cache.sha1(f), hashlib.sha1(b"abc").hexdigest())

    def test_cache_hit_when_size_and_mtime_unchanged(self) -> None:
        f = self.make_file("a.txt", b"abcd")
        st = os.stat(f)
        cache = HashCache(self.cache_file)
        cache.sha1(f)
        # Change content but keep size and mtime: a cache hit must return the old digest.
        f.write_bytes(b"wxyz")
        os.utime(f, ns=(st.st_atime_ns, st.st_mtime_ns))
        self.assertEqual(cache.sha1(f), hashlib.sha1(b"abcd").hexdigest())

    def test_cache_miss_when_mtime_changes(self) -> None:
        f = self.make_file("a.txt", b"abcd")
        st = os.stat(f)
        cache = HashCache(self.cache_file)
        cache.sha1(f)
        f.write_bytes(b"wxyz")
        os.utime(f, ns=(st.st_atime_ns, st.st_mtime_ns + 1_000_000_000))
        self.assertEqual(cache.sha1(f), hashlib.sha1(b"wxyz").hexdigest())

    def test_cache_miss_when_size_changes(self) -> None:
        f = self.make_file("a.txt", b"abcd")
        cache = HashCache(self.cache_file)
        cache.sha1(f)
        f.write_bytes(b"abcdef")
        self.assertEqual(cache.sha1(f), hashlib.sha1(b"abcdef").hexdigest())

    def test_save_and_reload_avoids_rehashing(self) -> None:
        f = self.make_file("a.txt", b"abcd")
        st = os.stat(f)
        cache = HashCache(self.cache_file)
        cache.sha1(f)
        cache.save()
        self.assertTrue(self.cache_file.is_file())

        # Same size and mtime, different content: the reloaded cache must still answer from disk.
        f.write_bytes(b"wxyz")
        os.utime(f, ns=(st.st_atime_ns, st.st_mtime_ns))
        reloaded = HashCache(self.cache_file)
        self.assertEqual(reloaded.sha1(f), hashlib.sha1(b"abcd").hexdigest())

    def test_save_is_noop_when_unchanged(self) -> None:
        cache = HashCache(self.cache_file)
        cache.save()
        self.assertFalse(self.cache_file.exists())
        self.assertFalse(self.cache_file.parent.exists())

    def test_save_leaves_no_temp_files(self) -> None:
        f = self.make_file("a.txt", b"abc")
        cache = HashCache(self.cache_file)
        cache.sha1(f)
        cache.save()
        cache.save()  # second save: nothing changed, still clean
        self.assertEqual([p.name for p in self.cache_file.parent.iterdir()], ["hashes.json"])

    def test_save_only_once_when_clean_after_save(self) -> None:
        f = self.make_file("a.txt", b"abc")
        cache = HashCache(self.cache_file)
        cache.sha1(f)
        cache.save()
        self.cache_file.unlink()
        cache.save()  # not dirty any more, so no rewrite
        self.assertFalse(self.cache_file.exists())

    def test_cache_key_is_absolute_path(self) -> None:
        f = self.make_file("a.txt", b"abc")
        cache = HashCache(self.cache_file)
        cache.sha1(f)
        cache.save()
        stored = json.loads(self.cache_file.read_text(encoding="utf-8"))
        self.assertEqual(list(stored), [os.path.abspath(f)])


if __name__ == "__main__":
    unittest.main()
