# Pack Share: design and status

Status as of 2026-12-16. For setup and operation, see [README.md](../README.md) (PCs and the home server) and [HOST.md](HOST.md) (the Minecraft host).

## Goal

A family shares modpacks and plays on one home Minecraft server.

1. A builder publishes a pack from the launcher they built it in (Modrinth App or CurseForge App). Other PCs update their copy in the same launcher.
2. The server runs one published pack at a time. Anyone with the PC app can see what it runs, switch packs or worlds, back up and restore, read the console, manage whitelist, operators and bans, change settings, and see alerts.

## Constraints and decisions

- **No Prism Launcher.** The family uses the Modrinth App and the CurseForge App. Prism was used only by the retired v1.
- **A home server is the always-on store.** The Pack Share server runs there as a systemd user service, next to the Minecraft host. Home Assistant keeps a read-only replica as a backup. PCs may be off.
- **Publishing is manual.** Work in progress never leaves the builder's PC.
- **The Minecraft server runs on the same always-on home server as the pack store** (the "host"), in a Docker container (itzg/minecraft-server). The host pulls packs from the home server, so the same file hashes are used everywhere.
- **Only one server, one pack at a time.** Switching packs saves the running world under the old pack first.
- **Client-only mods are chosen per pack** on the host. Nothing is detected automatically yet.
- **Packs follow new versions by default.** A pack can be pinned. A bad update rolls back to the previous version and is not retried until a newer version is published.
- **Two tokens.** The publish token lets a PC publish packs. The host token lets a PC control the server. They are separate, so a PC that can publish is not automatically allowed to change server settings.
- **A PC pins each host's address.** The host token must only go to the host the PC first saw. So the PC saves the address from the registry in `host_urls` the first time it sees a host, and refuses a different address until `host_urls` is edited by hand. A host that moves is a deliberate change, not a silent one.
- **Admin access stays off the LAN.** RCON is published on localhost only. The host API listens on all interfaces on port 8766 by default, so the host needs a firewall that allows only the Tailscale interface, or `--addr <tailscale-address>:8766`.

## Components

### Pack Share server (home server, with a Home Assistant replica)
- Runs as a systemd user service on the home server. Stores published packs by SHA-256 in its data folder, so a new version uploads only the files the server does not already have.
- Home Assistant runs the same server as a read-only replica (the add-on with `replica_of`). It mirrors the main server every 5 minutes and refuses writes with 503. It is a backup, and PCs fall back to it.
- HTTP API: list packs, read manifests and blobs (open on the LAN), publish and unshare (publish token), the host registry, and PC inventories for the mod list shown to other PCs.
- Notifications go to PCs through the app, not phones.

### PC app (Windows, macOS, Linux)
- Background sync of published packs into the Modrinth App and CurseForge App, with desktop notifications.
- Window at `127.0.0.1:47800`: packs, publish, Minecraft server panel, worlds, console, mods, access, settings, crash reports, alerts.
- Signed self-update from GitHub releases.

### Minecraft host (`packshare-host`, Linux)
- One Go binary that runs as a user service with the Docker container and an HTTP API on port 8766.
- Syncs a pack from the Pack Share server into `data/`, swaps files safely, and records the running pack in `state.json`.
- Worlds, backups, restore, daily restart, auto-pause, auto-follow with rollback, metrics and alerts, settings, RCON console. Details in [HOST.md](HOST.md).

## What is built

- Publish, sync, unshare, and the PC app's window and notifications.
- The pack store moved from the Home Assistant add-on to a home server, with a copy of the store, the token and a check of file counts and hashes. The add-on is now a read-only replica.
- Host: packs and version swaps, worlds (save on stop and switch, upload, download, backups before switches), restore as a new world, daily scheduled backups, the console over RCON, whitelist, operators and bans, `server.properties` editor, mod exclusions, crash reports, daily restart, auto-pause, auto-follow with rollback and pinning, metrics and alerts (unexpected stop, restart loop, join and leave, low disk, host offline).
- Host file cache. Pack files are kept by SHA-256 under `cache/`. A re-sync of the same version downloads nothing. A version the host has run before, including a rollback, installs from the cache and the saved manifest, so it works while the Pack Share server is down. Unused files are pruned after each successful sync.
- The old v1 `modpack-sync` has been retired from the family PCs.

## Deferred

- **Map and chunk pre-generation.** Both need server-only mods. The plan is a host-side extras folder layered over a pack and never synced to PCs. Not started.
- **Portability.** The host is set up by a script for now. A packaged installer and self-update for the host are planned for later.
- **Monitoring the other services on the same machine.** Uptime Kuma is the recommended option, bound to the Tailscale address. Not started.

## Known gaps

- Auto-pause frees CPU but not memory. The image keeps the Java process in memory while it sleeps. Freeing the RAM would mean stopping the server, which needs a waker in front of it.
- Live tests are still missing for join and leave notices, crash alerts, and a real rollback.
- Saved manifests are never pruned, so the cache keeps the files of every version the host has run. Disk use grows with each new version. There is no cleanup for old versions yet.
- Auto-update checks run 2 minutes after start and then every 6 hours, and a failed check waits the full 6 hours. A PC that is off at check time has no check until its next start or interval, so PCs that are often off update late.

## Earlier research (kept for reference)

- **Modrinth App**: tracks every file in `app.db`. A running app's file watcher picks up changes in `mods/` within a few seconds. Writing the database directly is fragile.
- **CurseForge App**: `minecraftinstance.json` is the only record. Files added by hand appear as "local" mods, which still load.
- **Modrinth first install**: the user imports a shell `.mrpack` once with **+ → Import → From file**. Drag-and-drop and `open` do not import.
