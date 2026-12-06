"""User configuration: <data dir>/config.toml. All keys optional. See DESIGN.md."""

from __future__ import annotations

import logging
import os
import socket
import tomllib
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

from . import paths

logger = logging.getLogger(__name__)

CONFIG_FILENAME = "config.toml"
DEFAULT_SYNC_DIR_NAME = "ModpackSync"
DEFAULT_POLL_SECONDS = 60
DEFAULT_PEER_PORT = 47621

_TEMPLATE = """\
# modpack-sync configuration. Every key is optional; commented-out lines show defaults.

# Shared folder that Syncthing keeps in sync between PCs.
# sync_dir = "~/ModpackSync"

# Name of this PC in published revisions. Default: hostname, lowercased.
# It is part of every pack id built on this PC: changing it later makes this PC's packs
# show up elsewhere as new packs (the old placeholders are cleaned up if never played).
# host = "my-pc"

# Seconds between polls.
# poll_seconds = 60

# Install packs even when a local Modrinth/CurseForge instance already has the same pack.
# install_own_packs = false

# Only packs edited (on the PC that built them) in the last N days are added to Prism.
# Packs already in Prism keep getting updates. 0 = no age limit.
# install_max_age_days = 30

# Launcher data dirs. Normally auto-detected; set these only to override.
# A string or a list of strings is accepted. Dirs that do not exist are ignored.
# modrinth_dir = "~/.local/share/ModrinthApp"
# curseforge_instances_dir = "~/Documents/curseforge/minecraft/Instances"
# prism_dir = "~/.local/share/PrismLauncher"

# TCP port other PCs use to copy left-out files from this one (LAN/Tailscale only).
# Allow it through the firewall. The Windows setup script does this for you.
# peer_port = 47621

# CurseForge API key (free, from console.curseforge.com). Only needed on a PC that builds
# packs: it finds mods that Modrinth doesn't have on CurseForge. The MODPACK_SYNC_CURSEFORGE_KEY
# environment variable works too.
# curseforge_api_key = "..."
"""

CURSEFORGE_KEY_ENV = "MODPACK_SYNC_CURSEFORGE_KEY"


def _default_data_dir() -> Path:
    return paths.data_dir()


def _default_host() -> str:
    # "MacBook-Air-3.lan" -> "macbook-air-3": drop the network domain suffix.
    return socket.gethostname().split(".")[0].lower() or "pc"


@dataclass
class Config:
    sync_dir: Path
    host: str
    poll_seconds: int = DEFAULT_POLL_SECONDS
    install_own_packs: bool = False
    install_max_age_days: int = 30
    modrinth_dirs: list[Path] | None = None  # None = auto-detect
    curseforge_instances_dirs: list[Path] | None = None
    prism_dirs: list[Path] | None = None
    curseforge_api_key: str | None = None  # None = no CurseForge lookups
    peer_port: int = DEFAULT_PEER_PORT  # port other PCs fetch files from this PC on
    data_dir: Path = field(default_factory=_default_data_dir)


def _get_str(raw: dict[str, Any], key: str) -> str | None:
    if key not in raw:
        return None
    value = raw[key]
    if not isinstance(value, str) or not value.strip():
        raise ValueError(f"config key {key!r} must be a non-empty string")
    return value.strip()


def _get_nonneg_int(raw: dict[str, Any], key: str, default: int) -> int:
    value = raw.get(key, default)
    if isinstance(value, bool) or not isinstance(value, int) or value < 0:
        raise ValueError(f"config key {key!r} must be a whole number >= 0")
    return value


def _get_int(raw: dict[str, Any], key: str, default: int) -> int:
    if key not in raw:
        return default
    value = raw[key]
    if isinstance(value, bool) or not isinstance(value, int):
        raise ValueError(f"config key {key!r} must be an integer")
    if value <= 0:
        raise ValueError(f"config key {key!r} must be positive")
    return value


def _get_port(raw: dict[str, Any], key: str, default: int) -> int:
    value = _get_int(raw, key, default)
    if value > 65535:
        raise ValueError(f"config key {key!r} must be a TCP port (1-65535)")
    return value


def _get_bool(raw: dict[str, Any], key: str, default: bool) -> bool:
    if key not in raw:
        return default
    value = raw[key]
    if not isinstance(value, bool):
        raise ValueError(f"config key {key!r} must be true or false")
    return value


def _get_dirs(raw: dict[str, Any], key: str) -> list[Path] | None:
    if key not in raw:
        return None
    value = raw[key]
    if isinstance(value, str):
        items = [value]
    elif isinstance(value, list) and all(isinstance(v, str) for v in value):
        items = value
    else:
        raise ValueError(f"config key {key!r} must be a string or a list of strings")
    return [Path(v).expanduser() for v in items]


def _read_toml(path: Path) -> dict[str, Any]:
    try:
        # utf-8-sig: Windows PowerShell 5.1 and Notepad may save with a byte-order mark,
        # which TOML itself rejects.
        return tomllib.loads(path.read_text(encoding="utf-8-sig"))
    except FileNotFoundError:
        return {}
    except tomllib.TOMLDecodeError as e:
        raise ValueError(f"{path}: invalid TOML: {e}") from e


def load_config(path: Path | None = None) -> Config:
    """Load config.toml. A missing file means all defaults."""
    data_dir = paths.data_dir()
    if path is None:
        path = data_dir / CONFIG_FILENAME
    raw = _read_toml(Path(path))

    sync_dir_text = _get_str(raw, "sync_dir")
    sync_dir = (
        Path(sync_dir_text).expanduser()
        if sync_dir_text is not None
        else Path.home() / DEFAULT_SYNC_DIR_NAME
    )
    host = _get_str(raw, "host") or _default_host()

    return Config(
        sync_dir=sync_dir,
        host=host,
        poll_seconds=_get_int(raw, "poll_seconds", DEFAULT_POLL_SECONDS),
        install_own_packs=_get_bool(raw, "install_own_packs", False),
        install_max_age_days=_get_nonneg_int(raw, "install_max_age_days", 30),
        modrinth_dirs=_get_dirs(raw, "modrinth_dir"),
        curseforge_instances_dirs=_get_dirs(raw, "curseforge_instances_dir"),
        prism_dirs=_get_dirs(raw, "prism_dir"),
        peer_port=_get_port(raw, "peer_port", DEFAULT_PEER_PORT),
        curseforge_api_key=_get_str(raw, "curseforge_api_key")
        or os.environ.get(CURSEFORGE_KEY_ENV, "").strip()
        or None,
        data_dir=data_dir,
    )


def write_default_config(path: Path | None = None) -> Path:
    """Write a commented config template if no file exists yet. Never overwrites."""
    if path is None:
        path = paths.data_dir() / CONFIG_FILENAME
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    try:
        with path.open("x", encoding="utf-8") as f:
            f.write(_TEMPLATE)
    except FileExistsError:
        logger.debug("config already exists at %s; not overwriting", path)
    return path
