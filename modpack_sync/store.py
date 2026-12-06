"""The shared sync folder: packs/<pack_id>/<revision>.json (definitions only, never mod files).

Files are written once and never edited. All writes go to a temp file in the destination
directory and are then moved into place with os.replace.
"""

from __future__ import annotations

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

    @staticmethod
    def _revision_files(pack_dir: Path) -> list[Path]:
        """Revision files in one pack directory, newest first (lexical order of the stem)."""
        try:
            entries = list(pack_dir.iterdir())
        except (FileNotFoundError, NotADirectoryError):
            return []
        candidates = [
            p
            for p in entries
            if not _ignored(p.name) and p.name.endswith(".json") and p.is_file()
        ]
        return sorted(candidates, key=lambda p: p.stem, reverse=True)

    def _latest_in(self, pack_dir: Path) -> PackDefinition | None:
        """Newest parseable revision in one pack directory."""
        for path in self._revision_files(pack_dir):
            defn = self._read(path)
            if defn is not None:
                return defn
        return None

    def prune(self, pack_id: str, keep: int = 5) -> int:
        """Delete all but the newest `keep` revision files of one pack. Returns how many were removed."""
        removed = 0
        for path in self._revision_files(self.packs_dir / pack_id)[keep:]:
            path.unlink(missing_ok=True)
            log.debug("pruned old revision %s", path)
            removed += 1
        return removed

    @staticmethod
    def _read(path: Path) -> PackDefinition | None:
        try:
            return PackDefinition.from_json(json.loads(path.read_text(encoding="utf-8")))
        except (OSError, ValueError, KeyError, TypeError, AttributeError) as e:
            log.warning("skipping unreadable definition %s: %s", path, e)
            return None

    def publish(self, defn: PackDefinition) -> Path:
        for entry in defn.files:
            kinds = [entry.url is not None, entry.data is not None, entry.peer]
            if sum(kinds) != 1:
                raise ValueError(f"{entry.path} needs exactly one of url / embedded data / peer")
        dest = self.packs_dir / defn.pack_id / f"{defn.revision}.json"
        if dest.exists():
            raise FileExistsError(f"revision already published: {dest}")
        with _atomic(dest) as out:
            out.write(defn.dumps().encode("utf-8"))
        return dest
