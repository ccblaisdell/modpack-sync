"""Command line: python3 -m modpack_sync <command>."""

from __future__ import annotations

import argparse
import logging
import subprocess
import sys

from modpack_sync import __version__, paths, prism, service, sync
from modpack_sync.config import load_config, write_default_config
from modpack_sync.store import Store


def _status() -> int:
    cfg = load_config()
    config_path = paths.data_dir() / "config.toml"
    print(f"modpack-sync {__version__}")
    print(f"config:      {config_path} ({'found' if config_path.exists() else 'missing, using defaults'})")
    print(f"host:        {cfg.host}")
    print(f"sync dir:    {cfg.sync_dir} ({'exists' if cfg.sync_dir.is_dir() else 'missing'})")
    print(f"poll:        every {cfg.poll_seconds}s")
    print(f"own packs:   {'installed too' if cfg.install_own_packs else 'not installed here (install_own_packs = false)'}")
    print(f"data dir:    {paths.data_dir()}")

    print("\nLauncher folders found:")
    modrinth = paths.modrinth_dirs(cfg)
    curseforge = paths.curseforge_instances_dirs(cfg)
    prisms = paths.prism_dirs(cfg)
    for label, dirs in (("Modrinth App", modrinth), ("CurseForge App", curseforge), ("Prism Launcher", prisms)):
        if dirs:
            for d in dirs:
                print(f"  {label}: {d}")
        else:
            print(f"  {label}: none")

    print("\nLocal packs (built on this PC):")
    local = sync.discover_local(cfg)
    if not local:
        print("  none")
    for inst in local:
        print(f"  {inst.pack_id:<30} {inst.name} [{inst.launcher}] MC {inst.minecraft} {inst.loader.type}")

    print("\nSynced packs:")
    latest = Store(cfg.sync_dir).latest_all()
    if not latest:
        print("  none yet (check that the ModpackSync folder is synced and has packs/)")
    local_ids = {inst.pack_id for inst in local}
    for pack_id, defn in sorted(latest.items()):
        own = " (built here)" if pack_id in local_ids else ""
        line = f"  {pack_id:<30} {defn.name} MC {defn.minecraft} {defn.loader.type}, latest {defn.revision}"
        print(line + own)
        peer_paths = sorted(f.path for f in defn.files if f.peer)
        if peer_paths:
            jars = [p for p in peer_paths if p.lower().endswith((".jar", ".zip"))]
            print(f"      fetched from a PC on the network at Play (no public download): "
                  f"{len(peer_paths)} file(s), {len(jars)} jar/zip"
                  + (f", e.g. {', '.join(jars[:3])}" if jars else ""))
        if defn.skipped:
            print(f"      skipped: {len(defn.skipped)} file(s)")
        for inst_root in prisms:
            instances_dir = paths.prism_instances_dir(inst_root)
            installed = prism.installed_revision(instances_dir, pack_id)
            if not prism.instance_dir(instances_dir, pack_id).exists():
                state = "not in Prism (older than install_max_age_days, or built here)"
            elif installed is None:
                state = "in Prism; files download when Play is clicked"
            elif installed == defn.revision:
                state = "downloaded, up to date"
            else:
                state = f"downloaded {installed}; update downloads at next Play"
            print(f"      Prism {instances_dir}: {state}")
    if latest and not prisms:
        print("  (no Prism Launcher found, so nothing is installed)")
    return 0


def _once() -> int:
    cfg = load_config()
    published, added = sync.run_pass(cfg)
    print(f"published: {', '.join(published) or 'nothing new'}")
    print(f"added to Prism: {', '.join(added) or 'nothing new'}")
    return 0


def _fetch(pack_id: str) -> int:
    """Run by Prism's pre-launch command. Non-zero exit makes Prism cancel the launch."""
    cfg = load_config()
    sync.setup_logging(paths.data_dir() / "modpack-sync.log")
    log = logging.getLogger("modpack_sync.fetch")
    try:
        summary = sync.fetch_pack(cfg, pack_id)
    except sync.FetchFailed as e:
        log.error("fetch failed: %s", e)
        print(f"modpack-sync: {e}", file=sys.stderr)
        return 1
    log.info("fetch: %s", summary)
    print(f"modpack-sync: {summary}")
    return 0


def _run() -> int:
    sync.run_forever(load_config())
    return 0


def _init_config() -> int:
    path = write_default_config()
    print(f"config file: {path}")
    return 0


def _install_service() -> int:
    print(f"installed auto-start: {service.install_service()}")
    return 0


def _uninstall_service() -> int:
    print(f"removed auto-start: {service.uninstall_service()}")
    return 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(prog="modpack_sync", description="Share modpacks between PCs via Syncthing.")
    sub = parser.add_subparsers(dest="command", required=True, metavar="command")
    sub.add_parser("run", help="run forever, publishing and installing every poll interval")
    sub.add_parser("once", help="do one publish + install pass and exit")
    sub.add_parser("status", help="show config, detected launchers, local and synced packs")
    sub.add_parser("init-config", help="write a commented config.toml if there isn't one")
    sub.add_parser("install-service", help="start modpack-sync automatically at login")
    sub.add_parser("uninstall-service", help="remove the auto-start entry")
    fetch = sub.add_parser("fetch", help="download a pack's files into its Prism instance (Prism runs this before launch)")
    fetch.add_argument("pack_id")
    args = parser.parse_args(argv)
    if args.command == "fetch":
        return _fetch(args.pack_id)

    handlers = {
        "run": _run,
        "once": _once,
        "status": _status,
        "init-config": _init_config,
        "install-service": _install_service,
        "uninstall-service": _uninstall_service,
    }
    if args.command != "run":
        # run_forever sets up file logging itself; other commands log to stderr.
        logging.basicConfig(level=logging.INFO, format="%(levelname)s %(message)s", stream=sys.stderr)
    try:
        return handlers[args.command]()
    except subprocess.CalledProcessError as e:
        detail = (e.stderr or e.stdout or "").strip()
        print(f"error: {' '.join(map(str, e.cmd))} failed: {detail}", file=sys.stderr)
        return 1
    except (OSError, ValueError, RuntimeError) as e:
        print(f"error: {e}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
