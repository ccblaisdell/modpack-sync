# Pack Share

Share Minecraft modpacks between family PCs, and run one of them as a server.

- The pack builder clicks **Publish** on whichever PC they built the pack on (Modrinth App or CurseForge App).
- The published pack is stored on the always-on Home Assistant Raspberry Pi.
- Every other PC automatically updates its copy of the pack in the same app (Modrinth → Modrinth, CurseForge → CurseForge).
- A home server can run any published pack as a Minecraft server, with worlds, backups, alerts and settings managed from the PC app. See [docs/HOST.md](docs/HOST.md).
- The design and its decisions are in [docs/PLAN.md](docs/PLAN.md).

This project replaces the earlier `modpack-sync` (v1), which was retired in December 2026. Its services, scheduled tasks and Syncthing folders have been removed from the family PCs.

## Server (Home Assistant add-on)

The Pack Share server is one Go binary in a local Home Assistant add-on. It stores
files by SHA-256 under `/share/packshare/` and serves the version manifests.

- Source: `cmd/packshare-server`, `internal/server`, `internal/manifest`. Standard library only.
- Add-on folder: `addon/packshare/`. Run `make addon-bundle` first. It cross-compiles
  the server into `addon/packshare/bin/` (gitignored), so the folder can be copied to the Pi's `/addons`.
- Test: `make test` (or `go test ./...`). Cross-compile check: `GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build ./cmd/packshare-server`.
- CI: GitHub Actions runs gofmt, `go vet` and `go test` on pushes to `main` and on pull requests (`.github/workflows/ci.yml`).
- Standalone run: `go run ./cmd/packshare-server --data ./data --listen :8765`. Flags are
  `--data`, `--listen` and `--notify-target`. The `PACKSHARE_*` env vars and the
  add-on options (`/data/options.json`) fill in the same settings.
- Publish token: set `publish_token` in the add-on options, or let the server generate one
  into `<data>/publish-token`. Writes need `Authorization: Bearer <token>`. Reads are open on the LAN.
- Unsharing: `DELETE /api/packs/{id}` (token) takes a pack off the list. Its files move to
  `unshared/` and nothing is deleted. PCs that still have a copy keep it, drop the pack ID from
  its marker, and show "no longer shared" once. Publishing to the old ID later starts a new
  version 1. `GET /api/unshared` lists the packs unshared in the last 30 days.
  In the app, use **Unshare** on a shared pack or on your own published copy, then confirm.

## Install the server on Home Assistant

1. On the PC you build from, run `make addon-bundle` (`make dist` does it too). It cross-compiles the server into `addon/packshare/bin/`.
2. Copy the `addon/packshare` folder to the Home Assistant host's local apps folder. Newer Home Assistant calls add-ons "apps", and the folder is `/local_apps/packshare` as seen from the SSH app; older versions use `/addons/packshare`.
3. Over SSH, run `ha store reload`, then `ha apps install local_packshare` and `ha apps start local_packshare`. In the UI, go to **Settings → Apps (Add-ons) → store → ⋮ → Check for updates → Local apps → Pack Share → Install → Start**.
4. To update after changing the code, copy the folder again and run `ha store reload && ha apps update local_packshare` (or `ha apps rebuild local_packshare` if the version number didn't change).
5. The publish token is in `/share/packshare/publish-token` on the host. Publishing PCs need it (see below).

## Install on a PC

Build the app with `make dist`. It writes the builds to `dist/`:

- Windows: `dist/packshare.exe` and `dist/packshare-app.exe` (keep both together)
- macOS: `dist/packshare-darwin-arm64` (Apple silicon) or `dist/packshare-darwin-amd64` (Intel)
- Linux: `dist/packshare-linux-amd64`

Then, in a terminal, run the program once with `install`:

```
packshare install --server http://homeassistant.local:8765
```

Use the name of the file you downloaded (for example `packshare.exe install ...` on Windows). `install` copies the program to a per-user folder, starts it at login, and adds a **Pack Share** shortcut that opens its window. It needs no administrator rights.

PCs that publish packs also pass the publish token, which is kept on the Home Assistant host:

```
packshare install --server http://homeassistant.local:8765 --publish-token <token>
```

Both flags are saved in `config.json`. If you leave them out on a later run, the saved values stay.

PCs that control the Minecraft host (Start, worlds, console, settings) also need `host_token` in `config.json`. The host token is separate from the publish token, and it is kept on the host machine (see [docs/HOST.md](docs/HOST.md)). Without it, host actions in the app fail with "this PC has no host token".

The PC also pins each host's address in `config.json` under `host_urls` (host ID to URL). The first time it sees a host, it saves the address the Pack Share server gives. After that, it sends the host token only to that address, and refuses to contact the host if the server reports a different one (the error says "moved from ... to ..."). If a host really moves, change its entry in `host_urls`, then restart Pack Share (it reads `config.json` only at startup):

```json
{
  "host_token": "HOST_TOKEN",
  "host_urls": { "my-host": "http://100.64.0.1:8766" }
}
```

### Updates

The app checks for a new version 2 minutes after it starts, and then every 6 hours. A failed check waits the full 6 hours before the next one. To turn the checks off, set `"auto_update": false` in `config.json`. The PC list reports each PC's app version.

### Reaching the server away from home (fallback_servers)

`server` is always tried first. If it does not answer within 3 seconds, the app tries each address in `fallback_servers` in order and uses the first one that answers. While it is on a fallback, the app checks `server` again every 5 minutes and switches back once it is reachable. If the server in use stops answering, the app picks again straight away. The Pack Share window says "Connected through backup route" while a fallback is in use.

A common setup is the home address as the primary, and the server's Tailscale address as the fallback. Here, `100.64.0.1` stands in for the server's Tailscale address:

```
packshare install --server http://homeassistant.local:8765 --fallback-server http://100.64.0.1:8765
```

The flag can be repeated, or take a comma-separated list: `--fallback-server URL1,URL2`. Leaving it out keeps the saved list. Passing `--fallback-server ""` clears it. The same setting in `config.json`:

```json
{
  "server": "http://homeassistant.local:8765",
  "fallback_servers": ["http://100.64.0.1:8765"]
}
```

To remove it, run `packshare uninstall`. That stops the app and removes the autostart and shortcuts. Add `--purge` to remove the program folder and `config.json` too.

On macOS an unsigned download can be blocked the first time. If so, run `xattr -d com.apple.quarantine <file>` on it, then `install` again.
