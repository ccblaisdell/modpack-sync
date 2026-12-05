"""SHA-1 cache keyed by (absolute path, size, mtime_ns), persisted as JSON."""

from __future__ import annotations

import hashlib
import json
import logging
import os
import tempfile
from pathlib import Path

logger = logging.getLogger(__name__)

_CHUNK_SIZE = 1024 * 1024


def _hash_file(file: Path) -> str:
    h = hashlib.sha1()
    with file.open("rb") as f:
        for chunk in iter(lambda: f.read(_CHUNK_SIZE), b""):
            h.update(chunk)
    return h.hexdigest()


class HashCache:
    def __init__(self, path: Path) -> None:
        self._path = Path(path)
        # abs path -> (size, mtime_ns, sha1)
        self._entries: dict[str, tuple[int, int, str]] = {}
        self._dirty = False
        self._load()

    def _load(self) -> None:
        try:
            with self._path.open("r", encoding="utf-8") as f:
                data = json.load(f)
        except FileNotFoundError:
            return
        except (OSError, ValueError) as e:  # ValueError covers bad JSON and bad UTF-8
            logger.warning("ignoring unreadable hash cache %s: %s", self._path, e)
            return
        if not isinstance(data, dict):
            logger.warning("ignoring malformed hash cache %s", self._path)
            return
        for key, val in data.items():
            if (
                isinstance(val, dict)
                and isinstance(val.get("size"), int)
                and isinstance(val.get("mtime_ns"), int)
                and isinstance(val.get("sha1"), str)
            ):
                self._entries[key] = (val["size"], val["mtime_ns"], val["sha1"])

    def sha1(self, file: Path) -> str:
        file = Path(file)
        key = os.path.abspath(file)
        before = os.stat(file)
        entry = self._entries.get(key)
        if entry is not None and entry[0] == before.st_size and entry[1] == before.st_mtime_ns:
            return entry[2]
        digest = _hash_file(file)
        after = os.stat(file)
        # Only cache when the file did not change while we were reading it.
        if (after.st_size, after.st_mtime_ns) == (before.st_size, before.st_mtime_ns):
            self._entries[key] = (before.st_size, before.st_mtime_ns, digest)
            self._dirty = True
        return digest

    def save(self) -> None:
        if not self._dirty:
            return
        data = {
            key: {"size": size, "mtime_ns": mtime_ns, "sha1": digest}
            for key, (size, mtime_ns, digest) in self._entries.items()
        }
        self._path.parent.mkdir(parents=True, exist_ok=True)
        fd, tmp = tempfile.mkstemp(
            dir=self._path.parent, prefix=self._path.name + ".", suffix=".tmp"
        )
        try:
            with os.fdopen(fd, "w", encoding="utf-8") as f:
                json.dump(data, f)
            os.replace(tmp, self._path)
        except BaseException:
            try:
                os.unlink(tmp)
            except OSError:
                pass
            raise
        self._dirty = False
