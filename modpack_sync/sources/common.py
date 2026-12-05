"""Shared helpers for launcher readers: which game files to sync, and scanning them."""

from __future__ import annotations

import logging
import os
from collections.abc import Iterator
from fnmatch import fnmatchcase
from pathlib import Path
from typing import TYPE_CHECKING

from modpack_sync.model import LocalFile, LocalPack, SourceInstance

if TYPE_CHECKING:  # avoid a hard import; the cache module is written separately
    from modpack_sync.hashcache import HashCache

log = logging.getLogger(__name__)

# Matched case-insensitively on the first path component only (DESIGN.md).
EXCLUDED_DIRS: frozenset[str] = frozenset(
    {
        "saves",
        "logs",
        "crash-reports",
        "screenshots",
        "downloads",
        "cache",
        ".cache",
        ".fabric",
        ".mixin.out",
        "debug",
        "backups",
        "local",
        ".vscode",
        ".idea",
        "particular_cache",
        # Per-player / per-world data and mod caches: big, rebuildable, sometimes private
        # (server addresses, account data).
        ".bobby",  # Bobby: cached chunks per server/world
        "essential",  # Essential mod: account data, cosmetics, libraries
        ".essential",
        "automodpack",  # AutoModpack: client copies of server modpacks
        "pfm",  # Pack-format caches
        "modernfix",
        "journeymap",  # per-world map data
        "xaero",
        "xaerominimap",
        "xaeroworldmap",
        "xaerowaypoints",
        "voxelmap",
        "replay_recordings",
        ".replay_cache",
        "server-resource-packs",
        "distant_horizons_server_data",
    }
)

# Directory names (matched case-insensitively) skipped at any depth.
EXCLUDED_DIRS_ANYWHERE: frozenset[str] = frozenset({"cache", ".cache", "caches", ".connector"})

# Matched case-insensitively, top-level files of the game directory only.
EXCLUDED_TOP_FILES: frozenset[str] = frozenset(
    {
        "options.txt",
        "optionsof.txt",
        "optionsshaders.txt",
        "servers.dat",
        "servers.dat_old",
        "usercache.json",
        "usernamecache.json",
        "realms_persistence.json",
        "command_history.txt",
        "minecraftinstance.json",
        "profile.json",
        ".curseclient",
        "instance.cfg",
        "mmc-pack.json",
    }
)

# Glob patterns matched case-insensitively against the file name, at any depth.
EXCLUDED_ANYWHERE: frozenset[str] = frozenset(
    {
        "*.log",
        "*.log.gz",
        "*.bak",
        ".ds_store",
        "thumbs.db",
        "desktop.ini",
        ".sl_password",  # SimpleLogin stores a password here
    }
)


def _excluded_anywhere(name_lower: str) -> bool:
    return any(fnmatchcase(name_lower, pattern) for pattern in EXCLUDED_ANYWHERE)


def iter_game_files(game_dir: Path) -> Iterator[tuple[str, Path]]:
    """Yield (relative '/' path, absolute path) for every syncable file, sorted by path.

    Symlinks (files and directories) are skipped, and directories are not followed.
    """
    game_dir = Path(game_dir)
    found: list[tuple[str, Path]] = []
    for dirpath, dirnames, filenames in os.walk(game_dir):
        here = Path(dirpath)
        rel_parts = here.relative_to(game_dir).parts
        kept_dirs = []
        for name in dirnames:
            if (here / name).is_symlink():
                continue
            if not rel_parts and name.lower() in EXCLUDED_DIRS:
                continue
            if name.lower() in EXCLUDED_DIRS_ANYWHERE:
                continue
            kept_dirs.append(name)
        dirnames[:] = kept_dirs  # prune in place so os.walk does not descend

        for name in filenames:
            full = here / name
            if full.is_symlink() or not full.is_file():
                continue
            parts = (*rel_parts, name)
            if len(parts) == 1 and name.lower() in EXCLUDED_TOP_FILES:
                continue
            if _excluded_anywhere(name.lower()):
                continue
            found.append(("/".join(parts), full))
    found.sort(key=lambda item: item[0])
    yield from found


def newest_mtime(game_dir: Path) -> float:
    """Latest modification time over all syncable files (0.0 when there are none)."""
    return max((p.stat().st_mtime for _, p in iter_game_files(game_dir)), default=0.0)


def scan(inst: SourceInstance, hashes: HashCache) -> LocalPack:
    """Hash every syncable file of an instance into a LocalPack.

    A file gets a download URL only when the launcher recorded one for its base name
    and the recorded sha1 (if any) matches the file's actual sha1.
    """
    files: list[LocalFile] = []
    for rel, full in iter_game_files(inst.game_dir):
        sha1 = hashes.sha1(full).lower()
        size = full.stat().st_size
        url = None
        known = inst.known_files.get(rel.rsplit("/", 1)[-1])
        if known is not None and (known.sha1 is None or known.sha1.lower() == sha1):
            url = known.url
        files.append(LocalFile(path=rel, abs_path=full, sha1=sha1, size=size, url=url))
    log.debug("scanned %s: %d files", inst.name, len(files))
    return LocalPack(
        pack_id=inst.pack_id,
        name=inst.name,
        launcher=inst.launcher,
        game_dir=inst.game_dir,
        minecraft=inst.minecraft,
        loader=inst.loader,
        files=files,
    )
