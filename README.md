# modpack-sync v2

Blank-slate rewrite. Design in progress.

- The pack builder clicks **Publish** on whichever PC they built the pack on (Modrinth App or CurseForge App).
- The published pack is stored on the always-on Home Assistant Raspberry Pi.
- Every other PC automatically updates its copy of the pack in the same app (Modrinth → Modrinth, CurseForge → CurseForge).
- Home Assistant sends a notification when a new version is published.

## Server (Home Assistant add-on)

The Pack Share server is one Go binary in a local Home Assistant add-on. It stores
files by SHA-256 under `/share/packshare/` and serves the version manifests.

- Source: `cmd/packshare-server`, `internal/server`, `internal/manifest`. Standard library only.
- Add-on folder: `addon/packshare/`. Run `make addon-bundle` first. It copies the Go
  source into `addon/packshare/src/` (gitignored), so the folder can be copied to the Pi's `/addons`.
- Test: `make test` (or `go test ./...`). Cross-compile check: `GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build ./cmd/packshare-server`.
- Standalone run: `go run ./cmd/packshare-server --data ./data --listen :8765`. Flags are
  `--data`, `--listen` and `--notify-target`. The `PACKSHARE_*` env vars and the
  add-on options (`/data/options.json`) fill in the same settings.
- Publish token: set `publish_token` in the add-on options, or let the server generate one
  into `<data>/publish-token`. Writes need `Authorization: Bearer <token>`. Reads are open on the LAN.
