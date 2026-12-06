import base64
import hashlib
import io
import tempfile
import unittest
import urllib.error
from pathlib import Path
from unittest import mock

from modpack_sync.download import FetchError, Fetcher
from modpack_sync.model import FileEntry


def sha1(data: bytes) -> str:
    return hashlib.sha1(data).hexdigest()


class FakeResponse:
    def __init__(self, data: bytes):
        self._buf = io.BytesIO(data)

    def read(self, n: int = -1) -> bytes:
        return self._buf.read(n)

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        return False


class FakeOpener:
    """Scripted opener: per URL, a list of bytes (response) or exceptions (raised).

    The last scripted item is repeated once the list is used up.
    """

    def __init__(self, script: dict[str, list]):
        self.script = {k: list(v) for k, v in script.items()}
        self.requests = []

    def __call__(self, req, timeout=None):
        self.requests.append((req, timeout))
        items = self.script[req.full_url]
        item = items.pop(0) if len(items) > 1 else items[0]
        if isinstance(item, BaseException):
            raise item
        return FakeResponse(item)


def files_under(root: Path) -> list[Path]:
    return [p for p in root.rglob("*") if p.is_file()] if root.exists() else []


class FetcherTests(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        root = Path(self._tmp.name)
        self.cache = root / "cache"
        self.url = "https://cdn.example.invalid/mods/a.jar"
        self.data = b"jar bytes " * 100
        self.sha = sha1(self.data)
        self.entry = FileEntry("mods/a.jar", self.sha, len(self.data), self.url)
        patcher = mock.patch.object(Fetcher, "RETRY_DELAY", 0)
        patcher.start()
        self.addCleanup(patcher.stop)

    def fetcher(self, script):
        self.opener = FakeOpener(script)
        return Fetcher(self.cache, opener=self.opener)

    def test_download_success_and_user_agent(self):
        f = self.fetcher({self.url: [self.data]})
        path = f.fetch(self.entry)
        self.assertEqual(path, self.cache / self.sha[:2] / self.sha)
        self.assertEqual(path.read_bytes(), self.data)
        req, timeout = self.opener.requests[0]
        headers = {k.lower(): v for k, v in req.headers.items()}
        self.assertTrue(headers["user-agent"])
        self.assertEqual(timeout, Fetcher.TIMEOUT)
        self.assertEqual(files_under(self.cache), [path])  # no temp files left behind

    def test_cached_file_is_reused(self):
        f = self.fetcher({self.url: [self.data]})
        first = f.fetch(self.entry)
        second = f.fetch(self.entry)
        self.assertEqual(first, second)
        self.assertEqual(len(self.opener.requests), 1)

    def test_corrupt_cache_entry_is_refetched(self):
        f = self.fetcher({self.url: [self.data]})
        dest = f.cache_path(self.sha)
        dest.parent.mkdir(parents=True)
        dest.write_bytes(b"truncated")
        self.assertEqual(f.fetch(self.entry).read_bytes(), self.data)
        self.assertEqual(len(self.opener.requests), 1)

    def test_inline_entry_is_written_to_cache_without_network(self):
        entry = FileEntry.embed("config/x.json", self.sha, self.data)
        f = self.fetcher({})
        path = f.fetch(entry)
        self.assertEqual(path, f.cache_path(self.sha))
        self.assertEqual(path.read_bytes(), self.data)
        self.assertEqual(self.opener.requests, [])
        self.assertEqual(files_under(self.cache), [path])  # no temp files left behind

    def test_corrupted_inline_entry_raises_and_leaves_no_cache_file(self):
        # Well-formed embedded data whose bytes are not the file the sha1 names.
        entry = FileEntry.embed("config/x.json", self.sha, b"tampered bytes")
        f = self.fetcher({})
        with self.assertRaises(FetchError):
            f.fetch(entry)
        self.assertEqual(files_under(self.cache), [])
        self.assertEqual(self.opener.requests, [])

    def test_undecodable_inline_entry_raises_fetch_error(self):
        not_gzip = base64.b64encode(b"this is not gzip").decode("ascii")
        entry = FileEntry("config/x.json", self.sha, len(self.data), None, not_gzip)
        with self.assertRaises(FetchError):
            self.fetcher({}).fetch(entry)
        self.assertEqual(files_under(self.cache), [])

    def test_sha1_mismatch_raises_and_leaves_no_cache_file(self):
        f = self.fetcher({self.url: [b"wrong bytes"]})
        with self.assertRaises(FetchError):
            f.fetch(self.entry)
        self.assertEqual(len(self.opener.requests), Fetcher.ATTEMPTS)
        self.assertEqual(files_under(self.cache), [])
        self.assertFalse(f.cache_path(self.sha).exists())

    def test_retries_after_two_failures(self):
        err = urllib.error.URLError("connection reset")
        f = self.fetcher({self.url: [err, err, self.data]})
        path = f.fetch(self.entry)
        self.assertEqual(path.read_bytes(), self.data)
        self.assertEqual(len(self.opener.requests), 3)

    def test_gives_up_after_three_failures(self):
        err = urllib.error.URLError("down")
        f = self.fetcher({self.url: [err]})
        with self.assertRaises(FetchError):
            f.fetch(self.entry)
        self.assertEqual(len(self.opener.requests), Fetcher.ATTEMPTS)
        self.assertEqual(files_under(self.cache), [])

    def test_invalid_sha1_rejected(self):
        bad = FileEntry("mods/a.jar", "../../../../etc/passwd", 1, self.url)
        with self.assertRaises(ValueError):
            self.fetcher({}).fetch(bad)
        self.assertEqual(self.opener.requests, [])


if __name__ == "__main__":
    unittest.main()
