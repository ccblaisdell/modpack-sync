"""Reader for Modrinth App instances (<ModrinthApp>/app.db + profiles/)."""

from __future__ import annotations

import json
import logging
import sqlite3
import urllib.request
from contextlib import closing
from pathlib import Path
from typing import Any

from modpack_sync.model import LOADERS, Loader, SourceInstance

log = logging.getLogger(__name__)

_QUERY = """
SELECT i.id AS id, i.path AS path, i.name AS name, c.game_version AS game_version,
       c.loader AS loader, c.loader_version AS loader_version
FROM instances AS i
JOIN instance_content_sets AS c ON c.id = i.applied_content_set_id
WHERE i.install_stage = 'installed'
"""


def discover(modrinth_dir: Path) -> list[SourceInstance]:
    """List installed Modrinth App instances under modrinth_dir.

    Uses app.db read-only; if that is unavailable (missing file, missing tables, or
    the database cannot be opened) falls back to profiles/*/profile.json.
    """
    modrinth_dir = Path(modrinth_dir)
    profiles = modrinth_dir / "profiles"
    rows = _read_db(modrinth_dir / "app.db")
    if rows is None:
        log.info("%s: app.db unusable, reading profile.json files", modrinth_dir)
        rows = _read_profile_jsons(profiles)

    instances: list[SourceInstance] = []
    for row in rows:
        try:
            inst = _make_instance(profiles, row)
        except Exception as exc:  # one bad instance must not stop discovery
            log.warning("skipping Modrinth instance %r: %s", row.get("path"), exc)
            continue
        if inst is not None:
            instances.append(inst)
    return instances


def _read_db(db: Path) -> list[dict[str, Any]] | None:
    """Rows of the instance query, or None when the database cannot be used."""
    if not db.is_file():
        return None
    uri = "file:" + urllib.request.pathname2url(str(db)) + "?mode=ro&immutable=0"
    try:
        with closing(sqlite3.connect(uri, uri=True, timeout=5)) as conn:
            conn.row_factory = sqlite3.Row
            return [dict(r) for r in conn.execute(_QUERY).fetchall()]
    except sqlite3.Error as exc:
        log.warning("cannot read %s: %s", db, exc)
        return None


def _read_profile_jsons(profiles: Path) -> list[dict[str, Any]]:
    rows: list[dict[str, Any]] = []
    if not profiles.is_dir():
        return rows
    for d in sorted(profiles.iterdir()):
        pj = d / "profile.json"
        if not d.is_dir() or not pj.is_file():
            continue
        try:
            data = json.loads(pj.read_text(encoding="utf-8-sig"))
            meta = data.get("metadata") or {}
            loader_version = meta.get("loader_version")
            if isinstance(loader_version, dict):
                loader_version = loader_version.get("id")
            rows.append(
                {
                    "path": d.name,
                    "name": meta.get("name") or data.get("name") or d.name,
                    "game_version": meta.get("game_version"),
                    "loader": meta.get("loader"),
                    "loader_version": loader_version,
                }
            )
        except (OSError, ValueError, AttributeError) as exc:
            log.warning("skipping unreadable %s: %s", pj, exc)
    return rows


def _make_instance(profiles: Path, row: dict[str, Any]) -> SourceInstance | None:
    game_dir = profiles / row["path"]
    if not game_dir.is_dir():
        log.info("skipping Modrinth instance %r: no game directory", row["path"])
        return None
    loader_type = str(row.get("loader") or "").strip().lower()
    if loader_type not in LOADERS:
        log.warning("skipping Modrinth instance %r: unknown loader %r", row["path"], row.get("loader"))
        return None
    minecraft = row.get("game_version")
    if not minecraft:
        log.warning("skipping Modrinth instance %r: no game version", row["path"])
        return None
    loader_version = None if loader_type == "vanilla" else (row.get("loader_version") or None)
    return SourceInstance(
        name=str(row.get("name") or row["path"]),
        launcher="modrinth",
        game_dir=game_dir,
        minecraft=str(minecraft),
        loader=Loader(loader_type, str(loader_version) if loader_version else None),
        instance_key=str(row.get("id") or row["path"]),
    )
