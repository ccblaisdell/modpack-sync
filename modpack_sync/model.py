"""Shared data types. Every other module builds on these; see DESIGN.md."""

from __future__ import annotations

import base64
import gzip
import hashlib
import json
import re
import unicodedata
from dataclasses import dataclass, field
from datetime import datetime, timezone
from pathlib import Path

# 2: no blobs; small files embedded as `data`; source_modified, skipped.
# 3: pack_id is "<host>-<hash of launcher + instance id>" instead of the slugified name.
#    Older definitions are ignored, so PCs running an older version can't mix name-based
#    ids back in.
# 4: files with no public URL are "peer" entries: their bytes come from another PC on the
#    home network at Play time (see peer.py). Older definitions are ignored.
FORMAT = 4
LOADERS = ("vanilla", "forge", "neoforge", "fabric", "quilt")


def slugify(name: str) -> str:
    """Pack id from a display name: lowercase ascii, non [a-z0-9] runs -> '-'."""
    ascii_name = unicodedata.normalize("NFKD", name).encode("ascii", "ignore").decode()
    slug = re.sub(r"[^a-z0-9]+", "-", ascii_name.lower()).strip("-")[:64].strip("-")
    return slug or "pack"


def make_pack_id(host: str, launcher: str, instance_key: str) -> str:
    """Stable, collision-free pack id: "<host>-<8 hex>".

    Derived from the PC, the launcher and the launcher's own instance ID, not the pack's
    name, so two different packs that share a name never merge and renaming a pack
    doesn't turn it into a new one.
    """
    digest = hashlib.sha1(f"{launcher}\0{instance_key}".encode("utf-8")).hexdigest()[:8]
    return f"{slugify(host)}-{digest}"


def make_revision(host: str, now: datetime | None = None) -> str:
    now = now or datetime.now(timezone.utc)
    return now.astimezone(timezone.utc).strftime("%Y%m%dT%H%M%SZ") + "-" + slugify(host)


_REVISION_STAMP = re.compile(r"\d{8}T\d{6}Z")


def revision_time(revision: str) -> float | None:
    """Unix time of the UTC stamp at the start of a revision, or None if it has none."""
    m = _REVISION_STAMP.match(revision)
    if m is None:
        return None
    try:
        stamp = datetime.strptime(m.group(0), "%Y%m%dT%H%M%SZ")
    except ValueError:
        return None
    return stamp.replace(tzinfo=timezone.utc).timestamp()


@dataclass(frozen=True)
class Loader:
    type: str  # one of LOADERS
    version: str | None = None


@dataclass
class LocalFile:
    """A file found in a source instance's game directory."""

    path: str  # relative, '/' separated, e.g. "mods/sodium.jar"
    abs_path: Path
    sha1: str
    size: int
    url: str | None = None  # known download URL (e.g. from CurseForge metadata)


@dataclass
class KnownFile:
    """Download info a launcher already recorded for a file (CurseForge App)."""

    url: str
    sha1: str | None = None


@dataclass
class SourceInstance:
    """A Modrinth App / CurseForge App instance found cheaply, before hashing any files."""

    name: str
    launcher: str  # "modrinth" | "curseforge"
    game_dir: Path
    minecraft: str
    loader: Loader
    # file name (basename, e.g. "sodium.jar") -> known download info
    known_files: dict[str, KnownFile] = field(default_factory=dict)
    # The launcher's own stable ID for this instance (Modrinth App instances.id,
    # CurseForge guid). Survives renames.
    instance_key: str = ""
    # This PC's name (Config.host); set by discovery.
    host: str = ""

    @property
    def pack_id(self) -> str:
        return make_pack_id(self.host, self.launcher, self.instance_key or self.game_dir.name)


@dataclass
class LocalPack:
    """A modpack as it exists in a Modrinth App / CurseForge App instance on this PC."""

    pack_id: str
    name: str
    launcher: str  # "modrinth" | "curseforge"
    game_dir: Path
    minecraft: str
    loader: Loader
    files: list[LocalFile] = field(default_factory=list)


@dataclass
class FileEntry:
    """One file of a pack: downloaded from `url`, embedded as `data`, or fetched from a peer.

    `data` is the file's bytes, gzip-compressed then base64-encoded. A `peer` entry has no
    url and no data: its bytes come from another PC on the home network, identified by
    sha1 (see peer.py). Exactly one of `url` / `data` / `peer` applies. File content is
    never put in the sync folder.
    """

    path: str
    sha1: str
    size: int
    url: str | None = None
    data: str | None = None
    peer: bool = False

    @property
    def is_inline(self) -> bool:
        return self.data is not None

    @property
    def is_peer(self) -> bool:
        return self.peer

    def inline_bytes(self) -> bytes:
        if self.data is None:
            raise ValueError(f"{self.path} has no embedded data")
        return gzip.decompress(base64.b64decode(self.data))

    @classmethod
    def embed(cls, path: str, sha1: str, raw: bytes) -> "FileEntry":
        data = base64.b64encode(gzip.compress(raw, mtime=0)).decode("ascii")
        return cls(path, sha1, len(raw), None, data)


def content_hash(minecraft: str, loader: Loader, files: list[FileEntry] | list[LocalFile]) -> str:
    """Stable hash of what a pack contains (ignores URLs, names, revisions)."""
    h = hashlib.sha256()
    h.update(f"{minecraft}\n{loader.type}\n{loader.version or ''}\n".encode())
    for f in sorted(files, key=lambda f: f.path):
        h.update(f"{f.path}\0{f.sha1}\n".encode())
    return h.hexdigest()


@dataclass
class PackDefinition:
    pack_id: str
    name: str
    revision: str
    origin_host: str
    origin_launcher: str
    minecraft: str
    loader: Loader
    files: list[FileEntry]
    content_hash: str = ""
    # Unix time of the newest file in the source instance when published (when the pack
    # was last edited or played on the PC that built it).
    source_modified: float | None = None
    # Paths left out of the definition. Normally empty: files without a public URL are peer
    # entries instead, fetched from another PC at Play.
    skipped: list[str] = field(default_factory=list)

    def __post_init__(self) -> None:
        if not self.content_hash:
            self.content_hash = content_hash(self.minecraft, self.loader, self.files)

    def to_json(self) -> dict:
        return {
            "format": FORMAT,
            "pack_id": self.pack_id,
            "name": self.name,
            "revision": self.revision,
            "origin": {"host": self.origin_host, "launcher": self.origin_launcher},
            "minecraft": self.minecraft,
            "loader": {"type": self.loader.type, "version": self.loader.version},
            "content_hash": self.content_hash,
            "source_modified": self.source_modified,
            "skipped": sorted(self.skipped),
            "files": [
                {"path": f.path, "sha1": f.sha1, "size": f.size, "url": f.url}
                | ({"data": f.data} if f.data is not None else {})
                | ({"peer": True} if f.peer else {})
                for f in sorted(self.files, key=lambda f: f.path)
            ],
        }

    @classmethod
    def from_json(cls, d: dict) -> "PackDefinition":
        if d.get("format") != FORMAT:
            raise ValueError(f"unsupported definition format {d.get('format')!r}")
        return cls(
            pack_id=d["pack_id"],
            name=d["name"],
            revision=d["revision"],
            origin_host=d["origin"]["host"],
            origin_launcher=d["origin"]["launcher"],
            minecraft=d["minecraft"],
            loader=Loader(d["loader"]["type"], d["loader"].get("version")),
            files=[
                FileEntry(
                    f["path"], f["sha1"], f["size"], f.get("url"), f.get("data"),
                    peer=f.get("peer") is True,
                )
                for f in d["files"]
            ],
            content_hash=d["content_hash"],
            source_modified=d.get("source_modified"),
            skipped=list(d.get("skipped") or []),
        )

    def dumps(self) -> str:
        return json.dumps(self.to_json(), indent=1, ensure_ascii=False)
