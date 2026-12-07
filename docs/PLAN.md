# v2 plan

## Goal

The pack builder clicks **Publish** in a small app on whichever PC they built the pack on. Every other PC's copy of that pack, in the **same launcher** (Modrinth App → Modrinth App, CurseForge App → CurseForge App), updates automatically. Each PC shows a desktop notification with the builder's note when a new version is installed.

## Constraints

- No Prism Launcher. The family uses the Modrinth App and the CurseForge App.
- The only always-on machine is the Home Assistant Raspberry Pi (aarch64, 216 GB free on NVMe). Gaming PCs may be off.
- Publishing is a deliberate, manual act. Work in progress never leaks out.
- PCs: Windows ×2, macOS ×1, Bazzite Linux ×1.

## Components

### 1. Pack Share server — local Home Assistant add-on on the Pi
- One Go binary in an add-on container. Data in `/share/packshare/`.
- Content-addressed storage: every published file is stored once, by SHA-256. A new version only uploads files the Pi doesn't already have. All jars live on the Pi, so CurseForge distribution flags and API keys don't matter.
- HTTP API on the LAN:
  - `GET  /api/packs`: list packs with their latest version
  - `GET  /api/packs/{id}/versions/{n}`: version manifest
  - `GET  /api/blobs/{sha256}`: file download
  - `POST /api/blobs/{sha256}`: upload (publish token required)
  - `POST /api/packs/{id}/versions`: publish a manifest (publish token required)
- On publish, it fires a `packshare_published` Home Assistant event. Notifications are shown on the PCs, not on phones, so the HA notify call is off by default (`notify_target` empty).
- Reads are open on the LAN. Writes need a publish token that lives only on the PCs that publish. No PC gets root SSH to Home Assistant.

### 2. Pack Share app — one Go binary per OS on every PC
- **Background updater**: starts at login, polls the server every minute or so, and applies new versions to the local copy of each pack, but only when Minecraft and that launcher aren't using the pack. It shows a native desktop notification: "Skyblock Adventure v7 installed: added Create". If an update is waiting because the game is open, it says so.
- **Window**: a local web page served by the binary and opened from a desktop shortcut. It lists the local packs from both launchers, each with a Publish button and a "what changed" note, shows what's published, and shows each pack's sync status.
- **Launcher adapters** (Modrinth App, CurseForge App): list instances, read their contents, and apply a version. How we write into each launcher depends on the M0 experiment.

### Version manifest (draft)
```json
{
  "pack_id": "k3x9q2",
  "version": 7,
  "name": "Skyblock Adventure",
  "launcher": "modrinth" | "curseforge",
  "minecraft": "1.20.1",
  "loader": {"type": "fabric", "version": "0.16.9"},
  "note": "added Create",
  "published_by": "pc-name",
  "published_at": "2026-12-06T20:00:00Z",
  "files": [
    {"path": "mods/create-1.20.1-0.5.1.jar", "sha256": "…", "size": 123,
     "source": {"modrinth": {"project": "…", "version": "…"}} }
  ]
}
```
Synced paths: `mods/`, `config/`, `defaultconfigs/`, `kubejs/`, `resourcepacks/`, `shaderpacks/`, `scripts/`. Never synced: `saves/`, `logs/`, `crash-reports/`, `screenshots/`, and `options.txt` (it's copied only on first install). Each pack instance gets a marker file `.packshare.json` holding its pack id and installed version.

## What we learned (M0 research, Mac)

- **Modrinth App** (0.21.6) tracks every file in `app.db` (SQLite): `instances`, `instance_files(relative_path, sha1, missing…)`, `instance_content_entries`, `instance_content_sets(game_version, loader…)`, `instance_links`. The schema is new and complex, so writing to it directly is fragile across app updates. The `missing` column hints that the app re-scans the disk. That needs testing.
- **CurseForge App**: `Instances/<name>/minecraftinstance.json` is the only record (`installedAddons[]`, `baseModLoader`, `gameVersion`). CurseForge support says files added by hand show up as "local" mods. They still load; they just have no metadata.

## M0 experiment results (Mac, 2026-12-06; files/DB only, UI not yet eyeballed)

- **Modrinth App**: no rescan on open and none while idle. While the app is running, its **file watcher** rescans within about 2 s of any change in `mods/`. A full rescan picks up earlier offline edits too. New jars get `instance_files` rows (correct sha1) but no `content_entries`, so they're "local" content with no project link. Removed jars keep their row with `missing=1`. Nothing was re-downloaded. `open -a "Modrinth App" x.mrpack` did NOT import (the app exited immediately, no dialog).
  → Likely approach: write files while the app is running and the game isn't, or poke `mods/` after the app starts to trigger the watcher. Never write the DB.
- **CurseForge App**: opening the app did not rescan. `minecraftinstance.json` was byte-identical, the added jar was not registered, and the removed jar's entry stayed. A copied instance folder with a new name/guid/installPath was auto-imported into its registry (`GameInstances/MinecraftGameInstance.json`).
  → Likely approach: write the files AND `installedAddons`. The publisher's own `installedAddons` entries are copied verbatim into the manifest (`launcher_meta`) and re-pathed on the subscriber, so no CurseForge API key is needed. First-time install = write a new instance folder.
- **UI check by user**: Modrinth's content list showed the added mods and hid the removed one, and the game reached the title screen. CurseForge's list stayed stale (old mod shown, new one missing), but the game loaded the new mod, and Play did not restore the removed one. `zz-copy-test` appeared in CurseForge.
- **Modrinth first-time install**: drag-and-drop and `open` don't import, but **+ → Import → From file** does (it shows an "untrusted" warning for any non-Modrinth-hosted pack, which is expected). Plan: Pack Share writes a *shell* .mrpack (name, minecraft, loader, `files: []`) with `overrides/.packshare.json` = {pack_id, version: 0, managed: {}}. The user imports it once, the instance appears with the marker, and the next sync fills in everything.
- **Windows**: colby has both apps (default paths; Modrinth app.db ~670 MB). rory has only CurseForge (Modrinth uninstalled). Both have tar.exe and PowerShell 5.1.

## Milestones

- **M0 — launcher write experiment** (blocking). Use throwaway instances on the Mac. With the app closed, add, remove and replace jars on disk, then reopen the app and check the DB or JSON and the UI. Also test what happens when the loader or Minecraft version changes. Outcome: "files only" vs "files + metadata" vs "re-import" per launcher.
- **M1 — server add-on + `packshare publish` CLI**, end to end, with the HA notification.
- **M2 — updater** for both launchers, plus first-time install of a pack a PC doesn't have yet.
- **M3 — window UI, autostart, installers** for Windows, macOS and Linux.
- **M4 — roll out** to the 4 PCs.
