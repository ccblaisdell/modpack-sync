"""Reader for CurseForge App instances (Instances/<dir>/minecraftinstance.json)."""

from __future__ import annotations

import json
import logging
from pathlib import Path
from typing import Any

from modpack_sync.model import LOADERS, KnownFile, Loader, SourceInstance

log = logging.getLogger(__name__)


def discover(instances_dir: Path) -> list[SourceInstance]:
    """One SourceInstance per Instances/*/minecraftinstance.json; broken ones are skipped."""
    instances_dir = Path(instances_dir)
    try:
        candidates = sorted(instances_dir.iterdir())
    except OSError as exc:
        log.warning("cannot list %s: %s", instances_dir, exc)
        return []

    instances: list[SourceInstance] = []
    for d in candidates:
        mi = d / "minecraftinstance.json"
        if not d.is_dir() or not mi.is_file():
            continue
        try:
            instances.append(_load(d, mi))
        except Exception as exc:  # one broken instance must not stop discovery
            log.warning("skipping CurseForge instance %s: %s", d, exc)
    return instances


def parse_base_mod_loader(name: str | None) -> Loader:
    """Parse baseModLoader.name, e.g. 'neoforge-21.1.267' or 'fabric-0.15.7-1.20.1'.

    None or empty means vanilla. Raises ValueError for a loader type we do not know.
    """
    if not name or not name.strip():
        return Loader("vanilla", None)
    parts = name.strip().split("-")
    loader_type = parts[0].lower()
    if loader_type not in LOADERS:
        raise ValueError(f"unknown mod loader {name!r}")
    if loader_type == "vanilla":
        return Loader("vanilla", None)
    version = parts[1] if len(parts) > 1 and parts[1] else None
    return Loader(loader_type, version)


def _load(d: Path, mi: Path) -> SourceInstance:
    data = json.loads(mi.read_text(encoding="utf-8-sig"))
    if not isinstance(data, dict):
        raise ValueError("minecraftinstance.json is not an object")

    base = data.get("baseModLoader")
    if isinstance(base, dict):
        loader_name = base.get("name")
        base_mc = base.get("minecraftVersion")
    else:
        loader_name = base if isinstance(base, str) else None
        base_mc = None

    minecraft = data.get("gameVersion") or base_mc
    if not minecraft:
        raise ValueError("no Minecraft version")

    return SourceInstance(
        name=str(data.get("name") or d.name),
        launcher="curseforge",
        game_dir=d,
        minecraft=str(minecraft),
        loader=parse_base_mod_loader(loader_name),
        known_files=_known_files(data.get("installedAddons")),
        instance_key=str(data.get("guid") or d.name),
    )


def _known_files(addons: Any) -> dict[str, KnownFile]:
    known: dict[str, KnownFile] = {}
    if not isinstance(addons, list):
        return known
    for addon in addons:
        if not isinstance(addon, dict) or addon.get("allowModDistribution") is False:
            continue
        installed = addon.get("installedFile")
        if not isinstance(installed, dict):
            continue
        url = installed.get("downloadUrl")
        file_name = addon.get("fileNameOnDisk") or installed.get("fileName")
        if not url or not file_name:
            continue
        base = str(file_name).replace("\\", "/").rsplit("/", 1)[-1]
        sha1 = None
        for h in installed.get("hashes") or []:
            if isinstance(h, dict) and h.get("type") == 1 and h.get("value"):
                sha1 = str(h["value"]).lower()
                break
        known[base] = KnownFile(url=str(url), sha1=sha1)
    return known
