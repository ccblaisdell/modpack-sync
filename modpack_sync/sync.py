"""Background jobs and the Play-time fetch.

* publish: write a definition (never mod files) for each local Modrinth/CurseForge pack.
* stubs: make a lightweight Prism instance for each recently edited synced pack. Nothing
  is downloaded; the instance's pre-launch command runs ``fetch`` when Play is clicked.
* fetch: download one pack's files into its Prism instance (run by Prism before launch).
* peers: files with no public download are copied from another PC at fetch time (peer.py).
"""

from __future__ import annotations

import json
import logging
import os
import shutil
import sys
import time
from datetime import datetime, timezone
from logging.handlers import RotatingFileHandler
from pathlib import Path
from typing import TYPE_CHECKING, Callable

from modpack_sync import paths, peer, prism, resolve
from modpack_sync.download import Fetcher, FetchError
from modpack_sync.hashcache import HashCache
from modpack_sync.model import (
    FileEntry,
    PackDefinition,
    SourceInstance,
    content_hash,
    make_revision,
    revision_time,
)
from modpack_sync.resolve import ResolveError
from modpack_sync.sources import curseforge_app, modrinth_app
from modpack_sync.sources.common import newest_mtime, scan
from modpack_sync.store import Store

if TYPE_CHECKING:
    from modpack_sync.config import Config

logger = logging.getLogger(__name__)

# An instance whose files changed this recently is probably still being edited.
RECENT_SECONDS = 30
# A pack that already has a published definition is republished at most this often.
MIN_REPUBLISH_SECONDS = 600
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
    for inst in found:
        inst.host = cfg.host
    return found


def publish_once(
    cfg: Config,
    store: Store,
    hashes: HashCache,
    *,
    discover_sources: Callable[[Config], list[SourceInstance]] = discover_local,
    now: Callable[[], float] = time.time,
    lookup: Callable[[list[str]], dict[str, str]] = resolve.modrinth_lookup_sha1,
    cf_lookup: resolve.CfLookup | None = None,
    url_cache: dict[str, str],
) -> list[str]:
    """Publish a new revision for every local pack whose content changed. Returns pack_ids published.

    A pack is skipped while its files changed in the last RECENT_SECONDS, and while its newest
    revision is younger than MIN_REPUBLISH_SECONDS. Packs being played are published too.

    CurseForge fingerprint lookups run only when cfg.curseforge_api_key is set; `cf_lookup`
    replaces the real CurseForge call (for tests).
    """
    if cfg.curseforge_api_key is None:
        cf = None
    elif cf_lookup is not None:
        cf = cf_lookup
    else:
        api_key = cfg.curseforge_api_key
        cf = lambda items: resolve.curseforge_lookup(items, api_key)  # noqa: E731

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
        if now() - mtime < RECENT_SECONDS:
            logger.debug("%s changed in the last %ds, skipping", inst.name, RECENT_SECONDS)
            continue
        if _published_too_recently(store, pack_id, now()):
            logger.debug("%s was published less than %ds ago, skipping", inst.name, MIN_REPUBLISH_SECONDS)
            continue
        try:
            if _publish_one(
                cfg, store, hashes, inst, mtime,
                now=now, lookup=lookup, cf_lookup=cf, url_cache=url_cache,
            ):
                published.append(pack_id)
        except ResolveError as e:
            logger.warning("could not resolve files for %s, will retry: %s", inst.name, e)
        except Exception:
            logger.exception("publishing %s failed", inst.name)
    return published


# Republish an unchanged pack when it has been edited/played this much more recently than
# its published source_modified, so the "recently edited" filter stays accurate.
REFRESH_SECONDS = 24 * 3600
FETCH_SCRIPT = "fetch.py"
REQUEST_POLL_SECONDS = 2


def _publish_one(
    cfg: Config,
    store: Store,
    hashes: HashCache,
    inst: SourceInstance,
    mtime: float,
    *,
    now: Callable[[], float],
    lookup: Callable[[list[str]], dict[str, str]],
    cf_lookup: resolve.CfLookup | None,
    url_cache: dict[str, str],
) -> bool:
    local = scan(inst, hashes)
    digest = content_hash(local.minecraft, local.loader, local.files)
    latest = store.latest(local.pack_id)
    if (
        latest is not None
        and latest.content_hash == digest
        and latest.source_modified is not None
        and mtime - latest.source_modified < REFRESH_SECONDS
    ):
        return False

    entries, skipped = resolve.resolve(local, lookup=lookup, cache=url_cache, cf_lookup=cf_lookup)
    defn = PackDefinition(
        pack_id=local.pack_id,
        name=inst.name,
        revision=make_revision(cfg.host, datetime.fromtimestamp(now(), timezone.utc)),
        origin_host=cfg.host,
        origin_launcher=inst.launcher,
        minecraft=local.minecraft,
        loader=local.loader,
        files=entries,
        # Hash of what's on disk, not of `entries`: resolve() may turn some files into peer
        # entries, and the next poll compares against a fresh scan of the disk.
        content_hash=digest,
        source_modified=mtime,
        skipped=skipped,
    )
    store.publish(defn)
    logger.info("published %s as %s", defn.pack_id, defn.revision)
    try:
        store.prune(defn.pack_id)
    except OSError:
        logger.warning("could not remove old revisions of %s", defn.pack_id, exc_info=True)
    return True


def _published_too_recently(store: Store, pack_id: str, t: float) -> bool:
    """True if the pack's newest revision was published less than MIN_REPUBLISH_SECONDS before t.

    A pack with no definition yet, or a revision whose stamp can't be read, is never limited.
    """
    latest = store.latest(pack_id)
    if latest is None:
        return False
    published_at = revision_time(latest.revision)
    if published_at is None:
        return False
    return t - published_at < MIN_REPUBLISH_SECONDS


# Flatpak Prism can't see the sync folder or run host programs, so its pre-launch command
# runs this script inside the instance dir. The script asks the host's modpack-sync service
# (via files in the instance dir) to fetch the pack, and waits for the result.
HANDSHAKE_SCRIPT = ".msync-fetch.sh"
REQUEST, ACCEPTED, RESULT = ".msync-request", ".msync-accepted", ".msync-result"
_HANDSHAKE = """#!/bin/sh
# Written by modpack-sync. Prism runs this before launch; the host service does the fetch.
d="$(cd "$(dirname "$0")" && pwd)"
rm -f "$d/.msync-result" "$d/.msync-accepted"
date +%s > "$d/.msync-request"
i=0
while [ ! -f "$d/.msync-result" ]; do
  sleep 1
  i=$((i + 1))
  if [ ! -f "$d/.msync-accepted" ] && [ "$i" -ge 30 ]; then
    rm -f "$d/.msync-request"
    echo "modpack-sync: the modpack-sync service isn't running on this PC"
    exit 1
  fi
  if [ "$i" -ge 3600 ]; then echo "modpack-sync: timed out"; exit 1; fi
done
code="$(head -n 1 "$d/.msync-result")"
tail -n +2 "$d/.msync-result"
rm -f "$d/.msync-result" "$d/.msync-accepted"
exit "$code"
"""


def is_flatpak_prism(prism_dir: Path) -> bool:
    return "/.var/app/" in Path(prism_dir).as_posix()


def prelaunch_command(prism_dir: Path, pack_id: str) -> str:
    """The Prism pre-launch command that fetches `pack_id` when Play is clicked.

    Plain words (no shell, no Prism variables) so quoting can't go wrong.
    """
    if is_flatpak_prism(prism_dir):
        inst = prism.instance_dir(paths.prism_instances_dir(prism_dir), pack_id)
        words = ["sh", str(inst / HANDSHAKE_SCRIPT)]
    else:
        app = Path(__file__).resolve().parent.parent
        python = Path(sys.executable)
        if sys.platform == "win32" and python.name.lower() == "python.exe":
            python = python.with_name("pythonw.exe")  # no console window
        words = [str(python), str(app / FETCH_SCRIPT), pack_id]
    return " ".join(f'"{w}"' if " " in w else w for w in words)


def serve_fetch_requests(cfg: Config, fetch: Callable[[Config, str], str] | None = None) -> int:
    """Handle pre-launch fetch requests from Flatpak Prism instances. Returns count handled."""
    fetch = fetch or fetch_pack
    handled = 0
    for prism_dir in paths.prism_dirs(cfg):
        if not is_flatpak_prism(prism_dir):
            continue
        instances_dir = paths.prism_instances_dir(prism_dir)
        for req in sorted(instances_dir.glob(f"{prism.INSTANCE_PREFIX}*/{REQUEST}")):
            inst = req.parent
            pack_id = inst.name[len(prism.INSTANCE_PREFIX):]
            try:
                (inst / ACCEPTED).write_text("1\n", encoding="utf-8")
                req.unlink(missing_ok=True)
                try:
                    code, msg = 0, fetch(cfg, pack_id)
                except FetchFailed as e:
                    code, msg = 1, str(e)
                except Exception as e:  # never leave Prism waiting
                    logger.exception("fetch of %s failed", pack_id)
                    code, msg = 1, f"{pack_id}: unexpected error: {e}"
                logger.info("fetch request %s: %s", pack_id, msg)
                tmp = inst / (RESULT + ".tmp")
                tmp.write_text(f"{code}\nmodpack-sync: {msg}\n", encoding="utf-8")
                os.replace(tmp, inst / RESULT)
                handled += 1
            except OSError as e:
                logger.warning("could not answer fetch request in %s: %s", inst, e)
    return handled


def _recent(cfg: Config, defn: PackDefinition, now: float) -> bool:
    if cfg.install_max_age_days == 0:
        return True
    if defn.source_modified is None:
        return False
    return now - defn.source_modified <= cfg.install_max_age_days * 86400


def stubs_once(
    cfg: Config,
    store: Store,
    *,
    local_pack_ids: set[str],
    now: Callable[[], float] = time.time,
) -> list[str]:
    """Create/refresh placeholder Prism instances. Downloads nothing. Returns new pack_ids."""
    created: list[str] = []
    latest = store.latest_all()
    t = now()
    for prism_dir in paths.prism_dirs(cfg):
        instances_dir = paths.prism_instances_dir(prism_dir)
        for pack_id, defn in sorted(latest.items()):
            if pack_id in local_pack_ids and not cfg.install_own_packs:
                continue
            exists = prism.instance_dir(instances_dir, pack_id).exists()
            if not exists and not _recent(cfg, defn, t):
                continue
            try:
                if prism.write_stub(defn, instances_dir, prelaunch_command(prism_dir, pack_id)):
                    logger.info("added %s to Prism (%s)", defn.name, instances_dir)
                    created.append(pack_id)
                if is_flatpak_prism(prism_dir):
                    script = prism.instance_dir(instances_dir, pack_id) / HANDSHAKE_SCRIPT
                    if not script.is_file() or script.read_text(encoding="utf-8") != _HANDSHAKE:
                        script.write_text(_HANDSHAKE, encoding="utf-8")
            except Exception:
                logger.exception("could not add %s to Prism", pack_id)
        if latest:  # never prune against an empty (not yet synced) folder
            for pack_id in prism.remove_orphan_stubs(instances_dir, set(latest)):
                logger.info("removed placeholder %s: its pack no longer exists", pack_id)
    return created


class FetchFailed(Exception):
    """Fetching a pack before launch failed; the message is shown to the player."""


def fetch_pack(
    cfg: Config,
    pack_id: str,
    *,
    fetcher: Fetcher | None = None,
) -> str:
    """Bring pack_id's Prism instance up to date with its newest definition.

    Run by Prism right before launch. Returns a one-line summary. Raises FetchFailed.
    """
    inst = None
    for prism_dir in paths.prism_dirs(cfg):
        candidate = prism.instance_dir(paths.prism_instances_dir(prism_dir), pack_id)
        if candidate.is_dir():
            inst = candidate
            break
    if inst is None:
        raise FetchFailed(f"no Prism instance for {pack_id}")
    instances_dir = inst.parent

    defn = Store(cfg.sync_dir).latest(pack_id)
    have = prism.installed_revision(instances_dir, pack_id)
    if defn is None:
        if have:
            return f"{pack_id}: no definition available; playing installed {have}"
        raise FetchFailed(f"{pack_id}: its definition hasn't synced to this PC yet")
    if have == defn.revision:
        return f"{pack_id}: up to date ({have})"

    # The cache only stages this one install, so each fetch gets its own directory: two
    # packs launching at once can't delete each other's files, and nothing is kept after.
    private = None
    if fetcher is None:
        private = paths.cache_dir() / f"fetch-{pack_id}-{os.getpid()}"
        fetcher = Fetcher(private, peer_fetch=_peer_fetch(cfg, defn.origin_host, set()))
    try:
        # Everything is fetched before the instance is touched, so a failure leaves it as it was.
        staged, unavailable = _fetch_all(defn, fetcher)
        if unavailable:
            raise FetchFailed(
                f"{len(unavailable)} file(s) for {defn.name} are only on {defn.origin_host}: "
                f"turn {defn.origin_host} on and press Play again"
            )
        prism.install(defn, instances_dir, fetch=lambda entry: staged[entry.path])
    except FetchError as e:
        raise FetchFailed(f"{pack_id}: download failed: {e}") from e
    finally:
        if private is not None:
            shutil.rmtree(private, ignore_errors=True)
        else:
            for e in defn.files:
                try:
                    fetcher.cache_path(e.sha1).unlink(missing_ok=True)
                except (OSError, ValueError):
                    pass
    note = f", {len(defn.skipped)} file(s) unavailable" if defn.skipped else ""
    return f"{pack_id}: installed {defn.revision} ({len(defn.files)} files{note})"


def _peer_fetch(
    cfg: Config, origin_host: str, dead: set[tuple[str, int]]
) -> Callable[[FileEntry, Path], None]:
    """How a peer entry's bytes are fetched: from origin_host first, then any other PC.

    ``dead`` belongs to one fetch_pack call: addresses that refused a connection are skipped
    for the rest of that call.
    """

    def fetch(entry: FileEntry, tmp: Path) -> None:
        if not peer.fetch_from_peers(
            cfg.sync_dir, entry.sha1, tmp, origin_host, cfg.host, dead=dead
        ):
            raise FetchError(f"{entry.path} is not on any PC that is on right now")

    return fetch


def _fetch_all(defn: PackDefinition, fetcher: Fetcher) -> tuple[dict[str, Path], list[str]]:
    """Fetch every file of ``defn``. Returns (path -> cached file, peer paths nobody had).

    Downloaded and embedded files come first, so the caller's message counts every missing
    peer file. A failure of any other file raises FetchError.
    """
    staged: dict[str, Path] = {}
    unavailable: list[str] = []
    for entry in sorted(defn.files, key=lambda e: e.peer):  # False (not a peer) sorts first
        try:
            staged[entry.path] = fetcher.fetch(entry)
        except FetchError:
            if not entry.peer:
                raise
            unavailable.append(entry.path)
    return staged, unavailable


def run_pass(cfg: Config) -> tuple[list[str], list[str]]:
    """One publish + stubs pass with state saved afterwards. Returns (published, added)."""
    cache_dir = paths.cache_dir()
    cache_dir.mkdir(parents=True, exist_ok=True)
    url_cache_path = paths.data_dir() / "urlcache.json"
    hashes = HashCache(cache_dir / "hashes.json")
    url_cache = _load_url_cache(url_cache_path)
    store = Store(cfg.sync_dir)

    published: list[str] = []
    added: list[str] = []
    try:
        published = publish_once(cfg, store, hashes, url_cache=url_cache)
    except Exception:
        logger.exception("publish pass failed")
    try:
        local_ids = {inst.pack_id for inst in discover_local(cfg)}
        added = stubs_once(cfg, store, local_pack_ids=local_ids)
    except Exception:
        logger.exception("Prism pass failed")
    try:
        hashes.save()
    except Exception:
        logger.exception("could not save hash cache")
    try:
        _save_url_cache(url_cache_path, url_cache)
    except Exception:
        logger.exception("could not save URL cache")
    return published, added


def _start_peer_server(cfg: Config) -> peer.PeerServer | None:
    try:
        server = peer.PeerServer(cfg.sync_dir, cfg.peer_port)
    except OSError as e:
        logger.warning("not serving files to other PCs: port %d is unavailable (%s)", cfg.peer_port, e)
        return None
    server.start()
    return server


def _peer_pass(cfg: Config, store: Store, server: peer.PeerServer | None) -> None:
    """Publish this PC's address, make sure the token exists, and refresh what can be served."""
    try:
        peer.ensure_token(cfg.sync_dir)
    except Exception as e:
        logger.warning("peer token not ready: %s", e)
    try:
        peer.write_self(cfg.sync_dir, cfg.host, cfg.peer_port)
    except Exception:
        logger.exception("could not write this PC's peer address")
    if server is not None:
        try:
            server.set_index(peer.build_serve_index(cfg, store))
        except Exception:
            logger.exception("could not refresh the list of files served to other PCs")


def run_forever(cfg: Config) -> None:
    """Run publish + install passes every cfg.poll_seconds until killed."""
    setup_logging(paths.data_dir() / "modpack-sync.log")
    logger.info("modpack-sync starting: sync dir %s, host %s, every %ss", cfg.sync_dir, cfg.host, cfg.poll_seconds)
    store = Store(cfg.sync_dir)
    server = _start_peer_server(cfg)
    while True:
        _peer_pass(cfg, store, server)
        try:
            run_pass(cfg)
        except Exception:
            logger.exception("pass failed")
        deadline = time.monotonic() + cfg.poll_seconds
        while time.monotonic() < deadline:
            try:
                serve_fetch_requests(cfg)
            except Exception:
                logger.exception("serving fetch requests failed")
            time.sleep(REQUEST_POLL_SECONDS)


def setup_logging(log_path: Path) -> None:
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
