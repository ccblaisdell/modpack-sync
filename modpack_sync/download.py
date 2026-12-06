"""Fetch definition files into a local cache, verifying sha1.

Cache layout: ``<cache_dir>/<sha1[:2]>/<sha1>``. Files are only ever moved into place
after their sha1 has been verified, so a cache entry is either complete and correct or
absent.

Peer entries (files no URL can supply) are handed to ``peer_fetch``, which writes the bytes
to a temp path; the Fetcher verifies them and moves them into the cache. See peer.py.
"""

from __future__ import annotations

import contextlib
import hashlib
import http.client
import logging
import os
import re
import tempfile
import time
import urllib.request
from pathlib import Path
from typing import Callable

from .model import FileEntry


try:
    from .resolve import USER_AGENT
except ImportError:  # resolve.py not available yet
    USER_AGENT = "modpack-sync/0.1"

log = logging.getLogger(__name__)

_SHA1_RE = re.compile(r"[0-9a-fA-F]{40}")
_CHUNK = 1 << 20


class FetchError(Exception):
    """A file could not be fetched or failed verification."""


class _Mismatch(Exception):
    """Downloaded bytes did not match the expected sha1."""


def _sha1_file(path: Path) -> str:
    h = hashlib.sha1()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(_CHUNK), b""):
            h.update(chunk)
    return h.hexdigest()


# Writes the bytes of a peer entry to the given path, or raises FetchError.
PeerFetch = Callable[[FileEntry, Path], None]


class Fetcher:
    ATTEMPTS = 3
    TIMEOUT = 60
    RETRY_DELAY = 2.0  # seconds between attempts; tests set this to 0

    def __init__(
        self,
        cache_dir: Path,
        opener: Callable = urllib.request.urlopen,
        peer_fetch: PeerFetch | None = None,
    ) -> None:
        self.cache_dir = Path(cache_dir)
        self.opener = opener
        self.peer_fetch = peer_fetch

    def cache_path(self, sha1: str) -> Path:
        sha1 = _checked_sha1(sha1)
        return self.cache_dir / sha1[:2] / sha1

    def fetch(self, entry: FileEntry) -> Path:
        """Return the cached path holding ``entry``'s content, downloading it if needed."""
        dest = self.cache_path(entry.sha1)
        if dest.is_file():
            if _sha1_file(dest) == dest.name:
                return dest
            log.warning("cache entry %s is corrupt; fetching again", dest)
            dest.unlink()

        if entry.peer:
            self._from_peer(entry, dest)
        elif entry.is_inline:
            self._from_inline(entry, dest)
        else:
            self._download(entry, dest)
        return dest

    # -- files from other PCs ----------------------------------------------------

    def _from_peer(self, entry: FileEntry, dest: Path) -> None:
        if self.peer_fetch is None:
            raise FetchError(f"{entry.path} is only on another PC, and peer fetching is not set up")
        sha1 = _checked_sha1(entry.sha1)
        dest.parent.mkdir(parents=True, exist_ok=True)
        fd, tmp = tempfile.mkstemp(dir=dest.parent, prefix=".", suffix=".part")
        os.close(fd)
        try:
            try:
                self.peer_fetch(entry, Path(tmp))
            except OSError as e:
                raise FetchError(f"copying {entry.path} from a peer failed: {e}") from e
            if _sha1_file(Path(tmp)) != sha1:
                raise FetchError(f"peer copy of {entry.path} failed sha1 verification")
            os.replace(tmp, dest)
        except BaseException:
            with contextlib.suppress(OSError):
                os.unlink(tmp)
            raise

    # -- embedded files ----------------------------------------------------------

    def _from_inline(self, entry: FileEntry, dest: Path) -> None:
        sha1 = _checked_sha1(entry.sha1)
        try:
            raw = entry.inline_bytes()
        except (ValueError, OSError, EOFError) as e:
            raise FetchError(f"embedded data for {entry.path} is unreadable: {e}") from e
        if hashlib.sha1(raw).hexdigest() != sha1:
            raise FetchError(f"embedded data for {entry.path} failed sha1 verification")
        dest.parent.mkdir(parents=True, exist_ok=True)
        fd, tmp = tempfile.mkstemp(dir=dest.parent, prefix=".", suffix=".part")
        try:
            with os.fdopen(fd, "wb") as out:
                out.write(raw)
            os.replace(tmp, dest)
        except BaseException:
            with contextlib.suppress(OSError):
                os.unlink(tmp)
            raise

    # -- URLs ------------------------------------------------------------------

    def _download(self, entry: FileEntry, dest: Path) -> None:
        last: BaseException | None = None
        for attempt in range(1, self.ATTEMPTS + 1):
            try:
                self._download_once(entry, dest)
                return
            except (OSError, http.client.HTTPException, _Mismatch) as e:
                last = e
                log.warning(
                    "download of %s failed (attempt %d/%d): %s",
                    entry.path, attempt, self.ATTEMPTS, e,
                )
                if attempt < self.ATTEMPTS and self.RETRY_DELAY:
                    time.sleep(self.RETRY_DELAY)
        raise FetchError(f"could not download {entry.path} from {entry.url}: {last}") from last

    def _download_once(self, entry: FileEntry, dest: Path) -> None:
        if not entry.url:
            raise FetchError(f"{entry.path} has no URL")
        req = urllib.request.Request(entry.url, headers={"User-Agent": USER_AGENT})
        dest.parent.mkdir(parents=True, exist_ok=True)
        fd, tmp = tempfile.mkstemp(dir=dest.parent, prefix=".", suffix=".part")
        try:
            h = hashlib.sha1()
            with os.fdopen(fd, "wb") as out, self.opener(req, timeout=self.TIMEOUT) as resp:
                while True:
                    chunk = resp.read(_CHUNK)
                    if not chunk:
                        break
                    h.update(chunk)
                    out.write(chunk)
            if h.hexdigest() != _checked_sha1(entry.sha1).lower():
                raise _Mismatch(f"sha1 mismatch for {entry.path}")
            os.replace(tmp, dest)
        except BaseException:
            with contextlib.suppress(OSError):
                os.unlink(tmp)
            raise


def _checked_sha1(sha1: str) -> str:
    if not isinstance(sha1, str) or not _SHA1_RE.fullmatch(sha1):
        raise ValueError(f"invalid sha1 {sha1!r}")
    return sha1.lower()
