# Pack Share

Share Minecraft modpacks between family PCs, and run one of them as a server.

- The pack builder clicks **Publish** on whichever PC they built the pack on (Modrinth App or CurseForge App).
- The published pack is stored on the always-on home server. Home Assistant can keep a read-only backup copy.
- Every other PC automatically updates its copy of the pack in the same app (Modrinth → Modrinth, CurseForge → CurseForge).
- A home server can run any published pack as a Minecraft server, with worlds, backups, alerts and settings managed from the PC app. See [docs/HOST.md](docs/HOST.md).
- The design and its decisions are in [docs/PLAN.md](docs/PLAN.md).

This project replaces the earlier `modpack-sync` (v1), which was retired in December 2026. Its services, scheduled tasks and Syncthing folders have been removed from the family PCs.

## Server

The Pack Share server is one Go binary. It stores files by SHA-256 in its data
folder and serves the version manifests. It runs on an always-on home server, next
to the Minecraft host.

- Source: `cmd/packshare-server`, `internal/server`, `internal/manifest`. Standard library only.
- Test: `make test` (or `go test ./...`).
- CI: GitHub Actions runs gofmt, `go vet` and `go test` on pushes to `main` and on pull requests (`.github/workflows/ci.yml`).
- Flags: `--data` (data folder), `--listen` (default `:8765`), `--notify-target`, `--replica-of` and `--replica-every`. The `PACKSHARE_*` env vars fill in the same settings.
- Publish token: set `PACKSHARE_PUBLISH_TOKEN`, or let the server generate one into `<data>/publish-token`. Writes need `Authorization: Bearer <token>`. Reads are open on the LAN.
- Unsharing: `DELETE /api/packs/{id}` (token) takes a pack off the list. Its files move to
  `unshared/` and nothing is deleted. PCs that still have a copy keep it, drop the pack ID from
  its marker, and show "no longer shared" once. Publishing to the old ID later starts a new
  version 1. `GET /api/unshared` lists the packs unshared in the last 30 days.
  In the app, use **Unshare** on a shared pack or on your own published copy, then confirm.
- Home Assistant events: `notify_target` and the `packshare_*` events only work when the server runs inside Home Assistant (the add-on). On a home server they are not sent. The PCs show their own notifications either way.

### Install on a home server

1. Build the server for the home server's CPU. For an amd64 machine:
   ```
   GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o packshare-server ./cmd/packshare-server
   ```
2. Copy `packshare-server` to the home server as `~/packshare-server-bin`, and make a data folder with `mkdir -p ~/packshare-server-data`.
3. Make a user service so it starts at boot:

   ```ini
   # ~/.config/systemd/user/packshare.service
   [Unit]
   Description=Pack Share server
   After=network-online.target
   Wants=network-online.target

   [Service]
   ExecStart=%h/packshare-server-bin --data %h/packshare-server-data --listen :8765
   Restart=on-failure
   RestartSec=10

   [Install]
   WantedBy=default.target
   ```

   ```
   sudo loginctl enable-linger USER
   systemctl --user daemon-reload && systemctl --user enable --now packshare.service
   ```

4. Allow TCP port 8765 in the firewall from the LAN subnet (`LAN_SUBNET`) and from the Tailscale interface.
5. The publish token is in `~/packshare-server-data/publish-token`. Publishing PCs need it (see below).
6. The Minecraft host points at the server with `--server http://127.0.0.1:8765` (see [docs/HOST.md](docs/HOST.md)).

### Move an existing store from Home Assistant

1. Stop the add-on: `ha apps stop local_packshare`.
2. Copy the store over ssh. The copy includes `publish-token`, so the PCs keep their token:
   ```
   mkdir -p ~/packshare-server-data
   ssh HA_ALIAS 'tar -C /share/packshare -cf - .' | tar -C ~/packshare-server-data -xf -
   ```
3. Compare file counts and hashes on both sides. They must match:
   ```
   find . -type f | wc -l
   find . -type f -exec sha256sum {} + | sort -k2
   ```
4. Start the new server (`systemctl --user start packshare.service`) and check `curl http://127.0.0.1:8765/api/packs`.
5. Point the host at it, and run `packshare install --server ...` on each PC (see below).
6. Turn the add-on into a replica (see the next section) and start it.

## Optional backup on Home Assistant

The Home Assistant add-on can run as a read-only replica of the main server. It
mirrors packs, versions, files, unshares and the PC and host lists every 5 minutes,
and refuses every write with a 503 message. `GET /api/replica` shows the primary,
the last sync and the last error.

1. On the PC you build from, run `make addon-bundle` (`make dist` does it too). It cross-compiles the server into `addon/packshare/bin/`.
2. Copy the `addon/packshare` folder to the Home Assistant host's local apps folder. Newer Home Assistant calls add-ons "apps", and the folder is `/local_apps/packshare` as seen from the SSH app; older versions use `/addons/packshare`.
3. Over SSH, run `ha store reload`, then `ha apps install local_packshare` and `ha apps start local_packshare`. In the UI, go to **Settings → Apps (Add-ons) → store → ⋮ → Check for updates → Local apps → Pack Share → Install → Start**.
4. Set the add-on option `replica_of` to the main server's URL, for example `http://SERVER_LAN_ADDRESS:8765`. Leave it empty and the add-on acts as a main server instead.
5. To update after changing the code, copy the folder again and run `ha store reload && ha apps update local_packshare` (or `ha apps rebuild local_packshare` if the version number didn't change).

Set the options in the Home Assistant UI (the app's **Configuration** tab). This Home Assistant CLI version has no `ha apps options` command. From the SSH app, the Supervisor API also works. Setting options replaces all of them, so include the existing ones:

```
curl -X POST -H "Authorization: Bearer $SUPERVISOR_TOKEN" -H "Content-Type: application/json" \
  -d '{"options":{"publish_token":"EXISTING_TOKEN","notify_target":"","replica_of":"http://SERVER_LAN_ADDRESS:8765"}}' \
  http://supervisor/addons/local_packshare/options
```

## Install on a PC

Build the app with `make dist`. It writes the builds to `dist/`:

- Windows: `dist/packshare.exe` and `dist/packshare-app.exe` (keep both together)
- macOS: `dist/packshare-darwin-arm64` (Apple silicon) or `dist/packshare-darwin-amd64` (Intel)
- Linux: `dist/packshare-linux-amd64`

Then, in a terminal, run the program once with `install`:

```
packshare install --server http://SERVER_LAN_ADDRESS:8765 --fallback-server http://SERVER_TAILSCALE_ADDRESS:8765,http://REPLICA_ADDRESS:8765
```

Use the name of the file you downloaded (for example `packshare.exe install ...` on Windows). `install` copies the program to a per-user folder, starts it at login, and adds a **Pack Share** shortcut that opens its window. It needs no administrator rights.

PCs that publish packs also pass the publish token, which is kept on the server:

```
packshare install --server http://SERVER_LAN_ADDRESS:8765 --publish-token <token>
```

Both flags are saved in `config.json`. If you leave them out on a later run, the saved values stay.

PCs that control the Minecraft host (Start, worlds, console, settings) also need `host_token` in `config.json`. The host token is separate from the publish token, and it is kept on the host machine (see [docs/HOST.md](docs/HOST.md)). Without it, host actions in the app fail with "this PC has no host token".

The PC also pins each host's address in `config.json` under `host_urls` (host ID to URL). The first time it sees a host, it saves the address the Pack Share server gives. After that, it sends the host token only to that address, and refuses to contact the host if the server reports a different one (the error says "moved from ... to ..."). If a host really moves, change its entry in `host_urls`, then restart Pack Share (it reads `config.json` only at startup):

```json
{
  "host_token": "HOST_TOKEN",
  "host_urls": { "my-host": "http://HOST_TAILSCALE_ADDRESS:8766" }
}
```

### Updates

The app checks for a new version 2 minutes after it starts, and then every 6 hours. A failed check waits the full 6 hours before the next one. To turn the checks off, set `"auto_update": false` in `config.json`. The PC list reports each PC's app version.

### Minecraft hosts in the Multiplayer list (add_host_servers)

Each time it syncs, the app adds every Minecraft host that has reported recently to the Multiplayer server list (`servers.dat`) of every instance that is not running, in both Modrinth and CurseForge. The entry's address is the host's machine on port 25565, and its name is the host's name. The host then shows on the Multiplayer screen even when LAN discovery misses it. The app only adds or updates entries and never removes them. An entry whose name matches but whose address differs gets the new address, and the game's other settings and icons are kept. A `servers.dat` that cannot be read is left alone, and the app logs the problem. To turn this off, set `"add_host_servers": false` in `config.json`.

### Reaching the server away from home (fallback_servers)

`server` is always tried first. If it does not answer within 3 seconds, the app tries each address in `fallback_servers` in order and uses the first one that answers. While it is on a fallback, the app checks `server` again every 5 minutes and switches back once it is reachable. If the server in use stops answering, the app picks again straight away. The Pack Share window says "Connected through backup route" while a fallback is in use.

The usual setup is the server's LAN address first, then its Tailscale address, then the Home Assistant replica:

```json
{
  "server": "http://SERVER_LAN_ADDRESS:8765",
  "fallback_servers": [
    "http://SERVER_TAILSCALE_ADDRESS:8765",
    "http://REPLICA_ADDRESS:8765"
  ]
}
```

The flag can be repeated, or take a comma-separated list: `--fallback-server URL1,URL2`. Leaving it out keeps the saved list. Passing `--fallback-server ""` clears it.

While the app is on the replica, it can still sync, but publishing fails with the replica's message until the main server is back.

To remove it, run `packshare uninstall`. That stops the app and removes the autostart and shortcuts. Add `--purge` to remove the program folder and `config.json` too.

On macOS an unsigned download can be blocked the first time. If so, run `xattr -d com.apple.quarantine <file>` on it, then `install` again.
