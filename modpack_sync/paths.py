"""Platform-specific locations of launchers and our own data. See DESIGN.md."""

from __future__ import annotations

import logging
import os
import sys
from pathlib import Path
from typing import TYPE_CHECKING

logger = logging.getLogger(__name__)

if TYPE_CHECKING:
    from .config import Config

PRISM_CFG = "prismlauncher.cfg"
DEFAULT_INSTANCE_DIR = "instances"


def _platform() -> str:
    if sys.platform == "darwin":
        return "darwin"
    if sys.platform == "win32":
        return "win32"
    return "linux"


def _env_path(name: str) -> Path | None:
    value = os.environ.get(name)
    return Path(value) if value else None


def _appdata() -> Path:
    return _env_path("APPDATA") or Path.home() / "AppData" / "Roaming"


def _userprofile() -> Path:
    return _env_path("USERPROFILE") or Path.home()


def _existing(candidates: list[Path]) -> list[Path]:
    """Keep only existing directories, de-duplicated, in order."""
    out: list[Path] = []
    for c in candidates:
        if c not in out and c.is_dir():
            out.append(c)
    return out


def data_dir() -> Path:
    """Our own data dir (config.toml, logs, caches). Created if missing."""
    plat = _platform()
    if plat == "darwin":
        base = Path.home() / "Library" / "Application Support"
    elif plat == "win32":
        base = _env_path("LOCALAPPDATA") or Path.home() / "AppData" / "Local"
    else:
        xdg = _env_path("XDG_DATA_HOME")
        # XDG Base Directory spec: relative XDG_DATA_HOME values must be ignored.
        base = xdg if xdg is not None and xdg.is_absolute() else Path.home() / ".local" / "share"
    path = base / "modpack-sync"
    path.mkdir(parents=True, exist_ok=True)
    return path


def cache_dir() -> Path:
    return data_dir() / "cache"


def _modrinth_candidates() -> list[Path]:
    plat = _platform()
    home = Path.home()
    if plat == "darwin":
        return [home / "Library" / "Application Support" / "ModrinthApp"]
    if plat == "win32":
        return [_appdata() / "ModrinthApp"]
    return [
        home / ".local" / "share" / "ModrinthApp",
        home / ".var" / "app" / "com.modrinth.ModrinthApp" / "data" / "ModrinthApp",
    ]


def _curseforge_candidates() -> list[Path]:
    plat = _platform()
    if plat == "darwin":
        return [Path.home() / "Documents" / "curseforge" / "minecraft" / "Instances"]
    if plat == "win32":
        return [_userprofile() / "curseforge" / "minecraft" / "Instances"]
    # The CurseForge Flatpak (com.overwolf.curseforge, e.g. on Bazzite) uses the
    # same home-relative location as macOS.
    return [Path.home() / "Documents" / "curseforge" / "minecraft" / "Instances"]


def _prism_candidates() -> list[Path]:
    plat = _platform()
    home = Path.home()
    if plat == "darwin":
        return [home / "Library" / "Application Support" / "PrismLauncher"]
    if plat == "win32":
        return [_appdata() / "PrismLauncher"]
    return [
        home / ".local" / "share" / "PrismLauncher",
        home / ".var" / "app" / "org.prismlauncher.PrismLauncher" / "data" / "PrismLauncher",
    ]


def modrinth_dirs(cfg: Config) -> list[Path]:
    """Modrinth App data dirs (configured or auto-detected) that exist."""
    candidates = cfg.modrinth_dirs if cfg.modrinth_dirs is not None else _modrinth_candidates()
    return _existing(candidates)


def curseforge_instances_dirs(cfg: Config) -> list[Path]:
    """CurseForge App Instances dirs (configured or auto-detected) that exist."""
    if cfg.curseforge_instances_dirs is not None:
        candidates = cfg.curseforge_instances_dirs
    else:
        candidates = _curseforge_candidates()
    return _existing(candidates)


def prism_dirs(cfg: Config) -> list[Path]:
    """Prism Launcher data dirs that exist (auto-detected), or as configured.

    A configured prism_dir is created if missing, so packs are already waiting the
    first time someone opens a freshly installed Prism. Auto-detected dirs are
    only used if they exist.
    """
    if cfg.prism_dirs is not None:
        for d in cfg.prism_dirs:
            try:
                d.mkdir(parents=True, exist_ok=True)
            except OSError as e:
                logger.warning("cannot create Prism dir %s: %s", d, e)
        return _existing(cfg.prism_dirs)
    return _existing(_prism_candidates())


def prism_instances_dir(prism_dir: Path) -> Path:
    """Instances dir of a Prism install, honouring InstanceDir= in prismlauncher.cfg.

    The key is read from the [General] section or from before any section header.
    A relative value is resolved against prism_dir; default is "instances".
    """
    value = _read_instance_dir_setting(prism_dir / PRISM_CFG)
    if not value:
        return prism_dir / DEFAULT_INSTANCE_DIR
    candidate = Path(value)
    return candidate if candidate.is_absolute() else prism_dir / candidate


def _read_instance_dir_setting(cfg_path: Path) -> str | None:
    try:
        text = cfg_path.read_text(encoding="utf-8", errors="replace")
    except OSError:
        return None
    section: str | None = None  # None = before any [section] header
    for raw_line in text.splitlines():
        line = raw_line.strip()
        if not line or line.startswith((";", "#")):
            continue
        if line.startswith("[") and line.endswith("]"):
            section = line[1:-1].strip()
            continue
        if section not in (None, "General"):
            continue
        key, sep, value = line.partition("=")
        if sep and key.strip().lower() == "instancedir":
            value = value.strip()
            if len(value) >= 2 and value[0] == value[-1] and value[0] in "\"'":
                value = value[1:-1]
            return value or None
    return None
