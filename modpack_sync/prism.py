"""Install and update a Prism Launcher instance from a PackDefinition.

Safety rules (the instance is one people play in):

* Every path is validated and every file is fetched before anything on disk changes.
* Files are staged in a scratch directory and only moved into place once all of them are
  ready; ``os.replace`` is used for each write so readers never see partial content.
* Only files recorded in the state file (``.modpack-sync.json``) as installed by us are ever
  removed or overwritten. A file that exists but was never installed by us is kept, and a
  managed file whose content the user changed is kept when the pack drops it.
* Protected paths (saves, options.txt, servers.dat, screenshots, ...) are refused outright.
"""

from __future__ import annotations

import contextlib
import hashlib
import json
import logging
import os
import re
import shutil
import tempfile
from pathlib import Path, PurePosixPath
from typing import Callable

from .model import FileEntry, Loader, PackDefinition

log = logging.getLogger(__name__)

STATE_FILE = ".modpack-sync.json"
INSTANCE_CFG = "instance.cfg"
MMC_PACK = "mmc-pack.json"
INSTANCE_PREFIX = "msync-"
GAME_DIR = "minecraft"
DOT_MINECRAFT = ".minecraft"

CFG_TEMPLATE = "[General]\nConfigVersion=1.2\nInstanceType=OneSix\niconKey=default\nname={name}\n"

# Never written by an install (DESIGN.md "What gets synced" exclusions, lower-cased).
PROTECTED_TOP_DIRS = frozenset({
    "saves", "logs", "crash-reports", "screenshots", "downloads", "cache", ".cache",
    ".fabric", ".mixin.out", "debug", "backups", "local", ".vscode", ".idea",
    "particular_cache",
})
PROTECTED_TOP_FILES = frozenset({
    "options.txt", "optionsof.txt", "optionsshaders.txt", "servers.dat", "servers.dat_old",
    "usercache.json", "usernamecache.json", "realms_persistence.json", "command_history.txt",
    "minecraftinstance.json", "profile.json", ".curseclient", "instance.cfg", "mmc-pack.json",
    STATE_FILE,
})
PROTECTED_ANYWHERE_NAMES = frozenset({".ds_store", "thumbs.db", "desktop.ini"})

_SHA1_RE = re.compile(r"[0-9a-fA-F]{40}")
_CHUNK = 1 << 20


# -- layout ------------------------------------------------------------------

def instance_dir(instances_dir: Path, pack_id: str) -> Path:
    return Path(instances_dir) / f"{INSTANCE_PREFIX}{pack_id}"


def game_dir(inst_dir: Path) -> Path:
    """An existing ``.minecraft`` is reused; otherwise ``minecraft``."""
    dot = Path(inst_dir) / DOT_MINECRAFT
    if dot.is_dir():
        return dot
    return Path(inst_dir) / GAME_DIR


def installed_revision(instances_dir: Path, pack_id: str) -> str | None:
    state = _read_state(game_dir(instance_dir(instances_dir, pack_id)))
    return state["revision"] if state else None


def mmc_pack(defn: PackDefinition) -> dict:
    if not defn.minecraft:
        raise ValueError("definition has no minecraft version")
    comps: list[dict] = [{"uid": "net.minecraft", "version": defn.minecraft, "important": True}]
    lt, lv = defn.loader.type, defn.loader.version
    if lt == "vanilla":
        pass
    elif lt == "forge":
        comps.append(_component("net.minecraftforge", lv))
    elif lt == "neoforge":
        comps.append(_component("net.neoforged", lv))
    elif lt == "fabric":
        comps.append(_component("net.fabricmc.intermediary", defn.minecraft))
        comps.append(_component("net.fabricmc.fabric-loader", lv))
    elif lt == "quilt":
        comps.append(_component("net.fabricmc.intermediary", defn.minecraft))
        comps.append(_component("org.quiltmc.quilt-loader", lv))
    else:
        raise ValueError(f"unknown loader type {lt!r}")
    return {"formatVersion": 1, "components": comps}


def _component(uid: str, version: str | None) -> dict:
    if not version:
        raise ValueError(f"{uid} needs a version")
    return {"uid": uid, "version": version}


# -- placeholder ("stub") instances ----------------------------------------------

GROUPS_FILE = "instgroups.json"
GROUP_NAME = "Shared packs"


def display_name(defn: PackDefinition) -> str:
    """Name shown in Prism: the pack's name plus the PC it was built on."""
    return f"{defn.name} · {defn.origin_host}"


def remove_orphan_stubs(instances_dir: Path, live_pack_ids: set[str]) -> list[str]:
    """Delete placeholder instances whose pack is gone, if they were never downloaded.

    An instance with a state file (its files were fetched, so someone may have played
    it) or a saves folder is always kept. Returns the pack_ids removed.
    """
    removed: list[str] = []
    instances_dir = Path(instances_dir)
    for inst in sorted(instances_dir.glob(f"{INSTANCE_PREFIX}*")):
        pack_id = inst.name[len(INSTANCE_PREFIX):]
        if not inst.is_dir() or pack_id in live_pack_ids:
            continue
        game = game_dir(inst)
        if (game / STATE_FILE).exists() or (game / "saves").exists():
            continue
        shutil.rmtree(inst, ignore_errors=True)
        _remove_from_group(instances_dir, inst.name)
        removed.append(pack_id)
    return removed


def _remove_from_group(instances_dir: Path, inst_name: str) -> None:
    path = instances_dir / GROUPS_FILE
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
        members = data["groups"][GROUP_NAME]["instances"]
    except (OSError, ValueError, KeyError, TypeError):
        return
    if inst_name in members:
        members.remove(inst_name)
        _atomic_write(path, json.dumps(data, indent=4).encode("utf-8"))


def write_stub(defn: PackDefinition, instances_dir: Path, prelaunch_command: str) -> bool:
    """Create or refresh the lightweight Prism instance for ``defn``. Downloads nothing.

    The instance has Prism's per-instance pre-launch command set to ``prelaunch_command``,
    which fetches the pack's files when someone clicks Play. Returns True if the instance
    was newly created.
    """
    instances_dir = Path(instances_dir)
    inst = instance_dir(instances_dir, defn.pack_id)
    created = not inst.exists()
    pack_json = json.dumps(mmc_pack(defn), indent=1).encode("utf-8")
    inst.mkdir(parents=True, exist_ok=True)
    _write_instance_cfg(
        inst / INSTANCE_CFG,
        display_name(defn),
        {"OverrideCommands": "true", "PreLaunchCommand": prelaunch_command},
    )
    mmc = inst / MMC_PACK
    if not mmc.is_file() or mmc.read_bytes() != pack_json:
        _atomic_write(mmc, pack_json)
    if created:
        _add_to_group(instances_dir, inst.name)
    return created


def _add_to_group(instances_dir: Path, inst_name: str) -> None:
    """Best effort: list the instance under GROUP_NAME in Prism's instgroups.json."""
    path = instances_dir / GROUPS_FILE
    try:
        data = json.loads(path.read_text(encoding="utf-8")) if path.is_file() else {}
        if not isinstance(data, dict):
            data = {}
        groups = data.setdefault("groups", {})
        group = groups.setdefault(GROUP_NAME, {"hidden": False, "instances": []})
        members = group.setdefault("instances", [])
        if inst_name not in members:
            members.append(inst_name)
        data.setdefault("formatVersion", "1")
        _atomic_write(path, json.dumps(data, indent=4).encode("utf-8"))
    except (OSError, ValueError) as e:
        log.warning("could not add %s to the %r group: %s", inst_name, GROUP_NAME, e)


# -- install -----------------------------------------------------------------

def install(
    defn: PackDefinition,
    instances_dir: Path,
    fetch: Callable[[FileEntry], Path],
) -> None:
    """Create or update the Prism instance for ``defn``.

    Raises ValueError for unsafe or invalid definitions and whatever ``fetch`` raises; in
    both cases nothing on disk has changed.
    """
    instances_dir = Path(instances_dir)
    pack_json = mmc_pack(defn)
    plan = _plan_paths(defn)

    inst = instance_dir(instances_dir, defn.pack_id)
    game = game_dir(inst)
    old_files = _old_managed(game)

    # 1. Fetch everything. Any exception here leaves the instance untouched.
    fetched: dict[str, Path] = {}
    for entry in defn.files:
        fetched[entry.path] = Path(fetch(entry))

    # 2. Decide what to do with each file (read-only).
    actions: list[tuple[FileEntry, bool, bool]] = []  # (entry, copy_from_stage, managed)
    for entry, parts in plan:
        target = game.joinpath(*parts)
        _check_ancestors(game, parts)
        if target.is_dir():
            raise ValueError(f"{entry.path} is a directory in the instance")
        if target.is_file():
            if _sha1_file(target) == entry.sha1.lower():
                actions.append((entry, False, True))
            elif entry.path in old_files:
                actions.append((entry, True, True))  # our previous install; update it
            else:
                log.warning("keeping existing user file %s (not overwritten)", entry.path)
                actions.append((entry, False, False))
        else:
            actions.append((entry, True, True))

    # 3. Stage copies in a scratch directory inside instances_dir, verifying each one.
    instances_dir.mkdir(parents=True, exist_ok=True)
    stage = Path(tempfile.mkdtemp(prefix=".msync-stage-", dir=instances_dir))
    staged: dict[str, Path] = {}
    try:
        for i, (entry, copy, _managed) in enumerate(actions):
            if not copy:
                continue
            tmp = stage / str(i)
            shutil.copyfile(fetched[entry.path], tmp)
            if _sha1_file(tmp) != entry.sha1.lower():
                raise ValueError(f"{entry.path}: fetched content does not match its sha1")
            staged[entry.path] = tmp

        # 4. Commit.
        _commit(defn, inst, game, pack_json, actions, staged, old_files)
    finally:
        shutil.rmtree(stage, ignore_errors=True)


def _commit(
    defn: PackDefinition,
    inst: Path,
    game: Path,
    pack_json: dict,
    actions: list[tuple[FileEntry, bool, bool]],
    staged: dict[str, Path],
    old_files: dict[str, str],
) -> None:
    inst.mkdir(parents=True, exist_ok=True)
    _write_instance_cfg(inst / INSTANCE_CFG, display_name(defn))
    _atomic_write(inst / MMC_PACK, json.dumps(pack_json, indent=1).encode("utf-8"))

    game.mkdir(parents=True, exist_ok=True)
    managed: dict[str, str] = {}
    for entry, copy, is_managed in actions:
        target = game.joinpath(*_safe_parts(entry.path))
        target.parent.mkdir(parents=True, exist_ok=True)
        if copy:
            os.replace(staged[entry.path], target)
        if is_managed:
            managed[entry.path] = entry.sha1.lower()

    # Remove files the previous revision installed that this one no longer has, but only
    # if they are still exactly what we installed.
    new_paths = {e.path for e in defn.files}
    for path, sha1 in old_files.items():
        if path in new_paths:
            continue
        try:
            parts = _safe_parts(path)
        except ValueError:
            log.warning("ignoring unsafe path %r in state file", path)
            continue
        target = game.joinpath(*parts)
        if not target.is_file():
            continue
        if _sha1_file(target) == sha1:
            target.unlink()
            _prune_empty_dirs(target.parent, game)
        else:
            log.info("keeping %s: modified since it was installed", path)

    state = {"pack_id": defn.pack_id, "revision": defn.revision, "files": managed}
    _atomic_write(game / STATE_FILE, json.dumps(state, indent=1, sort_keys=True).encode("utf-8"))


# -- validation --------------------------------------------------------------

def _safe_parts(raw: str) -> tuple[str, ...]:
    """Validate a definition path ('/' separated) and return its components."""
    if not isinstance(raw, str) or not raw:
        raise ValueError("empty file path")
    if "\\" in raw or "\x00" in raw or ":" in raw:
        raise ValueError(f"unsafe file path {raw!r}")
    if raw.startswith("/"):
        raise ValueError(f"absolute file path {raw!r}")
    pieces = raw.split("/")
    if any(p in ("", ".", "..") for p in pieces):
        raise ValueError(f"unsafe file path {raw!r}")
    parts = PurePosixPath(*pieces).parts
    if not parts or PurePosixPath(*parts).is_absolute():
        raise ValueError(f"unsafe file path {raw!r}")
    first = parts[0].lower()
    if first in PROTECTED_TOP_DIRS:
        raise ValueError(f"protected path {raw!r}")
    if len(parts) == 1 and first in PROTECTED_TOP_FILES:
        raise ValueError(f"protected path {raw!r}")
    if any(p.lower().endswith(".log") or p.lower() in PROTECTED_ANYWHERE_NAMES for p in parts):
        raise ValueError(f"protected path {raw!r}")
    return parts


def _plan_paths(defn: PackDefinition) -> list[tuple[FileEntry, tuple[str, ...]]]:
    seen: set[str] = set()
    plan = []
    for entry in defn.files:
        parts = _safe_parts(entry.path)
        if not isinstance(entry.sha1, str) or not _SHA1_RE.fullmatch(entry.sha1):
            raise ValueError(f"invalid sha1 for {entry.path!r}")
        key = "/".join(parts).lower()
        if key in seen:
            raise ValueError(f"duplicate file path {entry.path!r}")
        seen.add(key)
        plan.append((entry, parts))
    return plan


def _check_ancestors(game: Path, parts: tuple[str, ...]) -> None:
    for i in range(1, len(parts)):
        anc = game.joinpath(*parts[:i])
        if anc.exists() and not anc.is_dir():
            raise ValueError(f"cannot create {'/'.join(parts)}: {'/'.join(parts[:i])} is a file")


# -- state -------------------------------------------------------------------

def _read_state(game: Path) -> dict | None:
    path = Path(game) / STATE_FILE
    if not path.is_file():
        return None
    try:
        state = json.loads(path.read_text(encoding="utf-8"))
        if not isinstance(state, dict) or not isinstance(state.get("files"), dict):
            raise ValueError("missing files map")
        return state
    except (OSError, ValueError) as e:
        log.warning("ignoring unreadable state file %s: %s", path, e)
        return None


def _old_managed(game: Path) -> dict[str, str]:
    state = _read_state(game)
    if not state:
        return {}
    return {
        str(p): str(s).lower()
        for p, s in state["files"].items()
        if isinstance(p, str) and isinstance(s, str)
    }


# -- files -------------------------------------------------------------------

def _sha1_file(path: Path) -> str:
    h = hashlib.sha1()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(_CHUNK), b""):
            h.update(chunk)
    return h.hexdigest()


def _atomic_write(path: Path, data: bytes) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(dir=path.parent, prefix="." + path.name + ".", suffix=".tmp")
    try:
        with os.fdopen(fd, "wb") as f:
            f.write(data)
            f.flush()
            os.fsync(f.fileno())
        os.replace(tmp, path)
    except BaseException:
        with contextlib.suppress(OSError):
            os.unlink(tmp)
        raise


def _write_instance_cfg(path: Path, name: str, extra: dict[str, str] | None = None) -> None:
    """Create instance.cfg if missing; otherwise only change the keys we own.

    `name` (and any `extra` keys) are set; every other line is kept byte-for-byte.
    """
    values = {"name": name.replace("\r", " ").replace("\n", " ").strip()}
    for k, v in (extra or {}).items():
        values[k] = v.replace("\r", " ").replace("\n", " ")
    if not path.exists():
        body = CFG_TEMPLATE.format(name=values.pop("name"))
        body += "".join(f"{k}={v}\n" for k, v in values.items())
        _atomic_write(path, body.encode("utf-8"))
        return

    raw = path.read_bytes().decode("utf-8", errors="surrogateescape")
    out: list[str] = []
    seen: set[str] = set()
    for line in raw.splitlines(keepends=True):
        key = line.split("=", 1)[0].strip() if "=" in line else None
        if key in values:
            eol = "\r\n" if line.endswith("\r\n") else "\n"
            out.append(f"{key}={values[key]}{eol}")
            seen.add(key)
        else:
            out.append(line)
    missing = [k for k in values if k not in seen]
    if missing and out and not out[-1].endswith("\n"):
        out[-1] += "\n"
    out.extend(f"{k}={values[k]}\n" for k in missing)
    new = "".join(out)
    if new != raw:
        _atomic_write(path, new.encode("utf-8", errors="surrogateescape"))


def _prune_empty_dirs(d: Path, game: Path) -> None:
    while d != game and game in d.parents:
        try:
            d.rmdir()
        except OSError:
            return
        d = d.parent
