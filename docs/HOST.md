# Minecraft host (`packshare-host`)

The host runs one Pack Share pack as a Minecraft server, in a Docker container (itzg/minecraft-server, Java 21 for current versions). This page covers setup, the files on the host, the API, and day-to-day operation. The design is in [PLAN.md](PLAN.md).

Examples use placeholders: `HOST` is the host's name or Tailscale address, `ROOT` is the host's data folder (`~/packshare-host`), and `PACK` is a pack ID.

## Requirements

- Linux with Docker and the Compose plugin. Tested on Ubuntu Server with an Intel CPU, 16 GB RAM and 8 threads.
- Tailscale on the host and on the PCs that control it.
- The Pack Share server runs on the same home server, reached at `http://127.0.0.1:8765` from the host.
- Java 21 is supplied by the container. The server is started with `EULA=TRUE`, so the host operator accepts the Minecraft EULA.

## Layout on the host

```
ROOT/
  packshare-host            the binary (linux/amd64, from `make host`)
  host-token                token PC apps send for control (chmod 600)
  publish-token            token for reporting to the Pack Share server (chmod 600)
  rcon.password             RCON password, created on first start (chmod 600)
  compose.yaml              written by the host; do not edit by hand
  state.json                the pack, version, world and settings in use
  schedule.json             daily restart time
  follow.json               packs pinned to their version
  data/                     the server's files (mods, config, world, server.properties ...)
  excludes/PACK.json        client-only mods left out of the server
  worlds/PACK/NAME/         saved worlds per pack
  backups/                  archives made before swaps and on schedule
  manifests/                copies of every synced manifest (for the mod list, and for installs without the server)
  cache/                    pack files by SHA-256 (see Day-to-day operation)
  incoming/                 temporary space for uploads and restores
```

## Build and install

On the build machine:

```
make host    # writes dist/packshare-host-linux-amd64
```

Copy it to the host and set up the two token files. Generate the host token once, and copy the publish token from the Pack Share server's data folder (`publish-token` in it):

```
scp dist/packshare-host-linux-amd64 HOST:packshare-host-bin
ssh HOST 'chmod +x packshare-host-bin; mkdir -p packshare-host; umask 077
  openssl rand -hex 24 > packshare-host/host-token
  printf "%s\n" "PUBLISH_TOKEN" > packshare-host/publish-token'
```

Run it as a user service so it starts at boot. With lingering on, it also runs when nobody is logged in:

```ini
# ~/.config/systemd/user/packshare-host.service
[Unit]
Description=Pack Share Minecraft host
After=network-online.target docker.service
Wants=network-online.target

[Service]
ExecStart=%h/packshare-host-bin serve --root %h/packshare-host --addr :8766 --url http://HOST:8766 --name "Minecraft host" --host-id HOST_ID --server http://127.0.0.1:8765
Restart=on-failure
RestartSec=10

[Install]
WantedBy=default.target
```

```
sudo loginctl enable-linger USER
systemctl --user daemon-reload && systemctl --user enable --now packshare-host.service
```

`--host-id` is the name the host reports under on the Pack Share server. Use a short lowercase name with hyphens.

The API listens on all interfaces on port 8766 by default (`--addr :8766`). RCON is published on localhost only. To keep the API off the LAN, either allow port 8766 only on the Tailscale interface in the host's firewall, or pass the Tailscale address to the service: `--addr TAILSCALE_ADDRESS:8766`.

Then start a pack from a PC (Minecraft server panel → Run on the server), or from the host:

```
packshare-host-bin sync --root ROOT --server http://127.0.0.1:8765 --pack PACK
```

## Tokens

| Token | Where it lives | Used for |
| --- | --- | --- |
| Publish token | Home server, and `ROOT/publish-token` on the host | The host reports its status to the Pack Share server. Also lets PCs publish packs. |
| Host token | `ROOT/host-token` on the host, and `host_token` in each control PC's `config.json` | Every write to the host API: start, stop, sync, worlds, console, access, settings, schedule, follow. |

The host token is the only thing that lets a PC change the server, so keep it out of shared folders. To rotate it, write a new `host-token`, restart the host service, and update `host_token` on each PC. A PC with the old value gets "missing or wrong token" until it is updated.

Each control PC also pins the host's address in its `config.json` under `host_urls` (host ID to URL). The PC saves the address the Pack Share server gives the first time it sees the host, and then sends the host token only to that address. If the host moves, the PC reports "moved from ... to ..." and refuses to connect. If the move is expected, edit that host's entry in `host_urls` on the PC, then restart Pack Share there. The app reads `config.json` only at startup, which also applies to `host_token`.

On Windows, a `config.json` without a byte-order mark is preferred. The app now accepts one with a BOM, but writing without it avoids the question. PowerShell's `Set-Content -Encoding UTF8` adds a BOM on Windows PowerShell 5.

## Updating the host

```
make host
scp dist/packshare-host-linux-amd64 HOST:packshare-host-bin.new
ssh HOST 'chmod +x packshare-host-bin.new && mv packshare-host-bin.new packshare-host-bin && systemctl --user restart packshare-host'
```

Restarting the host service does not restart the Minecraft container. A sync does, and so does a change that alters the container (for example settings that go into `compose.yaml`).

## API

All routes are on port 8766. "Open" means no token is needed on the LAN. "Token" means `Authorization: Bearer <host token>`.

| Route | Access | Purpose |
| --- | --- | --- |
| `GET /api/status` | open | Pack, version, world, container state |
| `POST /api/sync {pack_id, version}` | token | Run a pack (0 means latest). Restarts the server. |
| `POST /api/start`, `/api/stop`, `/api/restart` | token | Container control. Stop saves the running world. |
| `GET /api/worlds`, `PUT /api/worlds/{name}[?overwrite=1]`, `POST /api/worlds/{name}/activate`, `GET /api/worlds/{name}/download` | open / token | List, upload a zip, switch, download |
| `GET /api/worlds/new-options` | open | Choices for the New world form: world types, game rules, current difficulty and game mode |
| `POST /api/worlds {NewWorldSpec}` | token | Save the running world and start a new one, in the background. `bonus_chest: true` places the spawn bonus chest after the world starts. 409 if the name is taken, 422 if no pack is running |
| `DELETE /api/worlds/{name}` | token | Back up a saved world (before-swap archive), then delete it. 404 if there is no such saved world, 409 if it is the running world, 422 if no pack is running. Nothing is deleted if the backup fails |
| `GET /api/backups`, `POST /api/backups/now`, `POST /api/backups/{name}/restore` | open / token | Backups; restore makes a new saved world |
| `GET /api/players`, `POST /api/command {command}`, `GET /api/console?lines=&q=` | open / token / token | Online players, console commands over RCON, log lines (optionally filtered) |
| `GET /api/access`, `POST /api/access {action, name}` | open / token | Whitelist, operators, bans |
| `GET /api/properties`, `PUT /api/properties {values}` | open / token | Editable `server.properties` settings; applied on next start |
| `GET /api/mods`, `POST /api/mods/exclude {path, excluded}` | open / token | Client-only mods, applied on the next sync |
| `GET /api/schedule`, `PUT /api/schedule {enabled, at}` | open / token | Daily restart |
| `GET /api/follow`, `PUT /api/follow {follow}` | open / token | Follow new versions, or pin |
| `GET /api/metrics`, `GET /api/events?since=` | open | Gauges and alerts |
| `GET /api/crash-reports`, `GET /api/crash-reports/{name}` | token | Server crash reports |

Only one operation runs at a time. A second write returns 409 with the running operation's name.

## Day-to-day operation

- **Switching packs** saves the running world under the old pack, backs it up, then loads the new pack's most recent world, or starts a new world if it has none.
- **Switching worlds** saves the running world and backs it up first.
- **Deleting** a saved world backs it up first, as a before-swap backup, so it can be restored later. The running world cannot be deleted; switch to another world first. If the backup fails, the world is kept.
- **Bonus chest** (New world, `bonus_chest`): vanilla servers have no setting for it, so the host places the chest itself. After the server starts, it saves the world, reads the spawn from `level.dat`, loads that chunk, places the chest, and releases the chunk. A failure leaves the world created and is reported as an error.
- **Restore** makes a new saved world from a backup. It does not change the running world; switch to it when you want to.
- **Stopping** gives the server up to 2 minutes to save the world (`stop_grace_period: 2m` in `compose.yaml`). Docker kills the server only after that.
- **Backups** run daily. Backup file names include the pack ID: `<stamp>__<pack>__<kind>__<world>.tar.gz`. Older names without a pack ID still work.
- **Scheduled backups** are kept per pack. The running pack keeps its newest 14. Each other pack keeps its newest 3.
- **Before-switch backups** are kept per pack. Each pack keeps its newest 5. Older ones are deleted after 30 days.
- "Back up now" is in the Worlds panel.
- **Downloads** of the running world save it first, so the zip is current. The server flushes and pauses world writes for the copy when RCON answers.
- **Pack files are cached** under `ROOT/cache/`, by SHA-256. A re-sync of the same version downloads nothing. A version the host has run before, including a rollback, installs from the cache and its saved manifest, so it works while the Pack Share server is down. Unused files are pruned after each successful sync. Saved manifests are never pruned, so the cache keeps every version the host has run.
- **Metrics**: TPS is read with RCON for NeoForge and Forge packs. Fabric and Quilt have no built-in TPS command, so the gauge shows a dash.
- **Daily restart** is off until you turn it on. At the set time it waits up to 2 hours for players to leave, then restarts.
- **Auto-pause** sleeps the server 10 minutes after the last player leaves. A status ping or a join wakes it in a few seconds. Sleeping frees CPU, but not memory, because the Java process stays resident.
- **Auto-follow** applies a newer published version when the server is empty, or at the daily restart time if players are still online. It waits 10 minutes for the server to report healthy. If it does not, the host restores the previous version and marks the bad one as failed. Pin a pack from the host card to stop following.
- **Client-only mods** are unticked in the Mods panel, then applied. Applying restarts the server. Nothing is detected automatically yet.
- **Alerts** are announced by the PC app once each: unexpected stop, restart loop, players joining or leaving, low disk (under 5 GB free), updates and rollbacks, and a host that stops reporting.

## Troubleshooting

- **"this PC has no host token"**: add `host_token` to the PC's `config.json`, then restart the app.
- **"missing or wrong token" (401)**: the host token differs. Check both sides.
- **"RCON is not set up yet"**: the server has not started once since `rcon.password` was created. Run a sync or restart.
- **"the server is asleep"** when using the console: a player's connection or a status ping wakes it. Try again in a few seconds.
- **Sync fails after the download**: the host restores the previous version when the server does not come up healthy. Check `docker logs packshare-mc` and the host's log (`journalctl --user -u packshare-host`).
- **No gauges or events**: the first sample arrives about 30 seconds after the host starts.
- **Stop or Restart hangs**: a paused server ignores the stop signal until it is woken, so the host wakes it first. A stop can take up to 2 minutes while the world saves, because the container waits `stop_grace_period` before Docker kills it.
- **"X moved from ... to ..."** in the app: the host's registry address differs from the `host_urls` pin on this PC. If the move is expected, update `host_urls` in the PC's `config.json` and restart Pack Share. Otherwise, check the host's address first, since the host token goes only to the pinned address.
