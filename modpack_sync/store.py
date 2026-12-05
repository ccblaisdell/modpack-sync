"""The shared sync folder: packs/<pack_id>/<revision>.json and blobs/<sha1[:2]>/<sha1>.

Files are written once and never edited. All writes go to a temp file in the destination
directory and are then moved into place with os.replace.
"""

from __future__ import annotations

import hashlib
import json
import logging
import os
import uuid
from collections.abc import Iterator
from contextlib import contextmanager
from pathlib import Path
from typing import IO

from modpack_sync.model import PackDefinition

log = logging.getLogger(__name__)

_CHUNK = 1 << 20


def _ignored(name: str) -> bool:
    """Hidden/temp files and Syncthing conflict copies are never definitions."""
    return name.startswith((".", "~")) or ".sync-conflict-" in name


@contextmanager
def _atomic(dest: Path) -> Iterator[IO[bytes]]:
    """Yield a binary file that ends up at `dest` only if the block completes."""
    dest.parent.mkdir(parents=True, exist_ok=True)
    tmp = dest.parent / f".tmp-{os.getpid()}-{uuid.uuid4().hex}"
    try:
        with open(tmp, "xb") as out:
            yield out
            out.flush()
            os.fsync(out.fileno())
        os.replace(tmp, dest)
    except BaseException:
        try:
            tmp.unlink()
        except FileNotFoundError:
            pass
        raise


class Store:
    def __init__(self, sync_dir: Path):
        self.sync_dir = Path(sync_dir)
        self.packs_dir = self.sync_dir / "packs"
        self.blobs_dir = self.sync_dir / "blobs"

    # -- definitions -------------------------------------------------------

    def latest(self, pack_id: str) -> PackDefinition | None:
        return self._latest_in(self.packs_dir / pack_id)

    def latest_all(self) -> dict[str, PackDefinition]:
        try:
            pack_dirs = sorted(self.packs_dir.iterdir())
        except FileNotFoundError:
            return {}
        out: dict[str, PackDefinition] = {}
        for pack_dir in pack_dirs:
            if _ignored(pack_dir.name) or not pack_dir.is_dir():
                continue
            defn = self._latest_in(pack_dir)
            if defn is not None:
                out[pack_dir.name] = defn
        return out

    def _latest_in(self, pack_dir: Path) -> PackDefinition | None:
        """Newest parseable revision in one pack directory (lexical max of the stem)."""
        try:
            entries = list(pack_dir.iterdir())
        except (FileNotFoundError, NotADirectoryError):
            return None
        candidates = [
            p
            for p in entries
            if not _ignored(p.name) and p.name.endswith(".json") and p.is_file()
        ]
        for path in sorted(candidates, key=lambda p: p.stem, reverse=True):
            defn = self._read(path)
            if defn is not None:
                return defn
        return None

    @staticmethod
    def _read(path: Path) -> PackDefinition | None:
        try:
            return PackDefinition.from_json(json.loads(path.read_text(encoding="utf-8")))
        except (OSError, ValueError, KeyError, TypeError, AttributeError) as e:
            log.warning("skipping unreadable definition %s: %s", path, e)
            return None

    def publish(self, defn: PackDefinition) -> Path:
        for entry in defn.files:
            if entry.is_blob and not self.has_blob(entry.sha1):
                raise ValueError(f"blob for {entry.path} ({entry.sha1}) is not in the store")
        dest = self.packs_dir / defn.pack_id / f"{defn.revision}.json"
        if dest.exists():
            raise FileExistsError(f"revision already published: {dest}")
        with _atomic(dest) as out:
            out.write(defn.dumps().encode("utf-8"))
        return dest

    # -- blobs -------------------------------------------------------------

    def blob_path(self, sha1: str) -> Path:
        return self.blobs_dir / sha1[:2] / sha1

    def has_blob(self, sha1: str) -> bool:
        return self.blob_path(sha1).is_file()

    def put_blob(self, sha1: str, src: Path) -> None:
        """Copy `src` into the store as blob `sha1`. Verifies the bytes while copying."""
        dest = self.blob_path(sha1)
        if dest.exists():
            return
        hasher = hashlib.sha1()
        with Path(src).open("rb") as f, _atomic(dest) as out:
            while chunk := f.read(_CHUNK):
                hasher.update(chunk)
                out.write(chunk)
            actual = hasher.hexdigest()
            if actual != sha1.lower():
                raise ValueError(f"sha1 mismatch for {src}: expected {sha1}, got {actual}")
