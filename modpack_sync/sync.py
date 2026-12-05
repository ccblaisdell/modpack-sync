"""The two background jobs: publish local modpacks, install synced ones; and the loop."""

from __future__ import annotations

import json
import logging
import os
import sys
import time
from datetime import datetime, timezone
from logging.handlers import RotatingFileHandler
from pathlib import Path
from typing import TYPE_CHECKING, Callable

from modpack_sync import paths, prism, procs, resolve
from modpack_sync.download import Fetcher, FetchError
from modpack_sync.hashcache import HashCache
from modpack_sync.model import PackDefinition, SourceInstance, content_hash, make_revision
from modpack_sync.resolve import ResolveError
from modpack_sync.sources import curseforge_app, modrinth_app
from modpack_sync.sources.common import newest_mtime, scan
from modpack_sync.store import Store

if TYPE_CHECKING:
    from modpack_sync.config import Config

logger = logging.getLogger(__name__)

# An instance whose files changed this recently is probably still being edited.
RECENT_SECONDS = 30
LOG_MAX_BYTES = 1024 * 1024
LOG_BACKUPS = 3


def discover_local(cfg: Config) -> list[SourceInstance]:
    """All Modrinth App and CurseForge App instances on this PC."""
    found: list[SourceInstance] = []
    for d in paths.modrinth_dirs(cfg):
        try:
            found.extend(modrinth_app.discover(d))
        except Exception:
            logger.exception("could not read Modrinth App data in %s", d)
    for d in paths.curseforge_instances_dirs(cfg):
        try:
            found.extend(curseforge_app.discover(d))
        except Exception:
            logger.exception("could not read CurseForge App instances in %s", d)
    return found


def publish_once(
    cfg: Config,
    store: Store,
    hashes: HashCache,
    *,
    discover_sources: Callable[[Config], list[SourceInstance]] = discover_local,
    now: Callable[[], float] = time.time,
    in_use: Callable[[Path], bool] = procs.is_path_in_use,
    lookup: Callable[[list[str]], dict[str, str]] = resolve.modrinth_lookup_sha1,
    url_cache: dict[str, str],
) -> list[str]:
    """Publish a new revision for every local pack whose content changed. Returns pack_ids published."""
    # Pick one instance per pack_id: the one edited most recently.
    candidates: dict[str, tuple[SourceInstance, float]] = {}
    for inst in discover_sources(cfg):
        try:
            mtime = newest_mtime(inst.game_dir)
        except OSError:
            logger.warning("cannot read %s, skipping", inst.game_dir)
            continue
        best = candidates.get(inst.pack_id)
        if best is None:
            candidates[inst.pack_id] = (inst, mtime)
        elif mtime > best[1]:
            logger.info("pack %s exists in several instances; using %s", inst.pack_id, inst.game_dir)
            candidates[inst.pack_id] = (inst, mtime)

    published: list[str] = []
    for pack_id in sorted(candidates):
        inst, mtime = candidates[pack_id]
        if in_use(inst.game_dir):
            logger.debug("%s is being played, skipping", inst.name)
            continue
        if now() - mtime < RECENT_SECONDS:
            logger.debug("%s changed in the last %ds, skipping", inst.name, RECENT_SECONDS)
            continue
        try:
            if _publish_one(cfg, store, hashes, inst, now=now, lookup=lookup, url_cache=url_cache):
                published.append(pack_id)
        except ResolveError as e:
            logger.warning("could not resolve files for %s, will retry: %s", inst.name, e)
        except Exception:
            logger.exception("publishing %s failed", inst.name)
    return published


def _publish_one(
    cfg: Config,
    store: Store,
    hashes: HashCache,
    inst: SourceInstance,
    *,
    now: Callable[[], float],
    lookup: Callable[[list[str]], dict[str, str]],
    url_cache: dict[str, str],
) -> bool:
    local = scan(inst, hashes)
    digest = content_hash(local.minecraft, local.loader, local.files)
    latest = store.latest(local.pack_id)
    if latest is not None and latest.content_hash == digest:
        return False

    entries = resolve.resolve(local, lookup=lookup, cache=url_cache)
    by_path = {f.path: f for f in local.files}
    for entry in entries:
        if entry.is_blob:
            store.put_blob(entry.sha1, by_path[entry.path].abs_path)

    defn = PackDefinition(
        pack_id=local.pack_id,
        name=inst.name,
        revision=make_revision(cfg.host, datetime.fromtimestamp(now(), timezone.utc)),
        origin_host=cfg.host,
        origin_launcher=inst.launcher,
        minecraft=local.minecraft,
        loader=local.loader,
        files=entries,
        # Hash of what's on disk, not of `entries`: resolve() may drop oversized files,
        # and the next poll compares against a fresh scan of the disk.
        content_hash=digest,
    )
    store.publish(defn)
    logger.info("published %s as %s", defn.pack_id, defn.revision)
    return True


def install_once(
    cfg: Config,
    store: Store,
    fetcher: Fetcher,
    *,
    local_pack_ids: set[str],
    in_use: Callable[[Path], bool] = procs.is_path_in_use,
) -> list[str]:
    """Install or update every synced pack into every Prism dir. Returns pack_ids installed."""
    installed: list[str] = []
    latest = store.latest_all()
    for prism_dir in paths.prism_dirs(cfg):
        instances_dir = paths.prism_instances_dir(prism_dir)
        for pack_id, defn in sorted(latest.items()):
            if pack_id in local_pack_ids and not cfg.install_own_packs:
                continue
            try:
                if prism.installed_revision(instances_dir, pack_id) == defn.revision:
                    continue
                if in_use(prism.instance_dir(instances_dir, pack_id)):
                    logger.debug("%s is running, not updating it", pack_id)
                    continue
                prism.install(defn, instances_dir, fetch=fetcher.fetch)
                logger.info("installed %s %s into %s", pack_id, defn.revision, instances_dir)
                installed.append(pack_id)
            except FetchError as e:
                logger.warning("could not download %s, will retry: %s", pack_id, e)
            except Exception:
                logger.exception("installing %s failed", pack_id)
    return installed


def run_pass(cfg: Config) -> tuple[list[str], list[str]]:
    """One publish + install pass with state saved afterwards. Returns (published, installed)."""
    cache_dir = paths.cache_dir()
    cache_dir.mkdir(parents=True, exist_ok=True)
    url_cache_path = paths.data_dir() / "urlcache.json"
    hashes = HashCache(cache_dir / "hashes.json")
    url_cache = _load_url_cache(url_cache_path)
    store = Store(cfg.sync_dir)
    fetcher = Fetcher(cache_dir, store)

    published: list[str] = []
    installed: list[str] = []
    try:
        published = publish_once(cfg, store, hashes, url_cache=url_cache)
    except Exception:
        logger.exception("publish pass failed")
    try:
        local_ids = {inst.pack_id for inst in discover_local(cfg)}
        installed = install_once(cfg, store, fetcher, local_pack_ids=local_ids)
    except Exception:
        logger.exception("install pass failed")
    try:
        hashes.save()
    except Exception:
        logger.exception("could not save hash cache")
    try:
        _save_url_cache(url_cache_path, url_cache)
    except Exception:
        logger.exception("could not save URL cache")
    return published, installed


def run_forever(cfg: Config) -> None:
    """Run publish + install passes every cfg.poll_seconds until killed."""
    _setup_logging(paths.data_dir() / "modpack-sync.log")
    logger.info("modpack-sync starting: sync dir %s, host %s, every %ss", cfg.sync_dir, cfg.host, cfg.poll_seconds)
    while True:
        try:
            run_pass(cfg)
        except Exception:
            logger.exception("pass failed")
        time.sleep(cfg.poll_seconds)


def _setup_logging(log_path: Path) -> None:
    fmt = logging.Formatter("%(asctime)s %(levelname)s %(name)s: %(message)s")
    root = logging.getLogger()
    root.setLevel(logging.INFO)
    if not any(isinstance(h, RotatingFileHandler) for h in root.handlers):
        try:
            fh = RotatingFileHandler(log_path, maxBytes=LOG_MAX_BYTES, backupCount=LOG_BACKUPS, encoding="utf-8")
            fh.setFormatter(fmt)
            root.addHandler(fh)
        except OSError as e:
            logger.warning("cannot open log file %s: %s", log_path, e)
    # pythonw.exe (Windows service task) has no stderr.
    if sys.stderr is not None and not any(
        isinstance(h, logging.StreamHandler) and not isinstance(h, RotatingFileHandler) for h in root.handlers
    ):
        sh = logging.StreamHandler(sys.stderr)
        sh.setFormatter(fmt)
        root.addHandler(sh)


def _load_url_cache(path: Path) -> dict[str, str]:
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return {}
    if not isinstance(data, dict):
        return {}
    return {str(k): str(v) for k, v in data.items()}


def _save_url_cache(path: Path, cache: dict[str, str]) -> None:
    tmp = path.with_name(path.name + ".tmp")
    tmp.write_text(json.dumps(cache, indent=0, sort_keys=True), encoding="utf-8")
    os.replace(tmp, path)
