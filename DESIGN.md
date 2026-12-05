# modpack-sync design

A background program that runs on every home PC (macOS, Windows 10/11, Bazzite Linux).
It notices modpacks built in the **Modrinth App** or **CurseForge App**, publishes a small
*definition* of each into a shared folder (kept in sync between PCs by Syncthing), and
installs every definition into **Prism Launcher** on every PC. Nobody exports or imports anything.

Python 3.11+, **standard library only** (no pip installs). Tests use `unittest`
(`python3 -m unittest discover -s tests`). Package: `modpack_sync/`.

## Flow

```
Modrinth App / CurseForge App instance
   └─ sources.*           scan → LocalPack (files + hashes, mc version, loader)
        └─ resolve        map each file to a download URL, or mark it as a blob
             └─ store     write packs/<pack_id>/<revision>.json + blobs/ into the sync dir
                              ⇅ Syncthing (any PC can publish; files are never edited)
             store        read the newest revision of every pack
        └─ download       fetch URLs / copy blobs into a local cache, verify sha1
   └─ prism               write/update a Prism instance (never touching saves etc.)
```

## Shared sync folder (`sync_dir`, synced by Syncthing)

```
<sync_dir>/
  packs/<pack_id>/<revision>.json     one PackDefinition, written once, never modified
  blobs/<sha1[:2]>/<sha1>             raw file content for files with no public URL
```

* Files are immutable, so two PCs publishing at once can't conflict.
* `revision` = `YYYYMMDDTHHMMSSZ-<host>` (UTC). Lexical order = time order. Newest wins.
* Writes go to a temp name in the same directory, then `os.replace` (atomic).

## PackDefinition JSON (see `modpack_sync/model.py`)

```json
{
  "format": 1,
  "pack_id": "fresh-smooth",
  "name": "Fresh & Smooth",
  "revision": "20261205T230000Z-sam",
  "origin": {"host": "sam", "launcher": "modrinth"},
  "minecraft": "1.21.1",
  "loader": {"type": "neoforge", "version": "21.1.267"},
  "content_hash": "<sha256 of canonical content>",
  "files": [
    {"path": "mods/sodium.jar", "sha1": "...", "size": 123, "url": "https://cdn.modrinth.com/..."},
    {"path": "config/sodium.json", "sha1": "...", "size": 45, "url": null}
  ]
}
```

A file with `url: null` is a **blob**: its bytes are in `blobs/`. Paths always use `/`.
`loader.type` is one of `vanilla`, `forge`, `neoforge`, `fabric`, `quilt`.

## What gets synced from an instance folder

Everything under the instance's game directory **except** (case-insensitive, matched on the
first path component unless noted): `saves`, `logs`, `crash-reports`, `screenshots`,
`downloads`, `cache`, `.cache`, `.fabric`, `.mixin.out`, `debug`, `backups`,
`local`, `.vscode`, `.idea`, `particular_cache`, and the top-level files `options.txt`,
`optionsof.txt`, `optionsshaders.txt`, `servers.dat`, `servers.dat_old`, `usercache.json`,
`usernamecache.json`, `realms_persistence.json`, `command_history.txt`,
`minecraftinstance.json`, `profile.json`, `.curseclient`, `instance.cfg`, `mmc-pack.json`,
and anywhere: `*.log`, `.DS_Store`, `Thumbs.db`, `desktop.ini`. Also per-player/per-world
data and mod caches (big, rebuildable, sometimes private — server addresses, account data):
top-level `.bobby`, `essential`, `automodpack`, `pfm`, `modernfix`, `journeymap`, Xaero and
VoxelMap map dirs, replay dirs, `server-resource-packs`; directories named `cache`, `.cache`,
`caches`, `.connector` at any depth; and files `*.log.gz`, `*.bak`, `.sl_password` anywhere.
`sources/common.py` is the authoritative list. Single blob files over
100 MB that are not under `mods/` are skipped with a warning.

## Pack identity

`pack_id = slugify(instance display name)`: lowercase ASCII, runs of non `[a-z0-9]` → `-`,
trimmed, max 64 chars, empty → `pack`. Same name in either launcher on any PC = same pack.

## Publishing (per source instance, every poll)

1. Skip if the instance is being played (a running process's command line contains the
   instance path), or if any file changed in the last 30 s (still being edited).
2. Scan → `LocalPack`. Compute `content_hash`. If equal to the newest published revision's
   `content_hash` for that `pack_id`, do nothing.
3. Resolve URLs: CurseForge-App files use `installedFile.downloadUrl` from
   `minecraftinstance.json` when present and `allowModDistribution` is not false. Every
   still-unresolved `.jar`/`.zip` is looked up on Modrinth by sha1 (`POST
   https://api.modrinth.com/v2/version_files`, batched ≤ 500). The rest become blobs.
4. Write blobs (skip existing), then the definition.

## Installing (per pack, newest revision, every poll)

* Skip packs whose `pack_id` also exists in a local Modrinth/CurseForge instance on this PC
  (the builder already has it) unless `install_own_packs = true`.
* Prism instance dir: `<prism instances>/msync-<pack_id>/`, game dir `minecraft/`.
  `instance.cfg`, `mmc-pack.json` (components below), and
  `minecraft/.modpack-sync.json` = `{"pack_id", "revision", "files": {path: sha1}}`.
* Skip if that instance is running. Download everything first (cache dir, verify sha1);
  only then change the instance. Remove files that the previous revision managed but the
  new one doesn't (only if their sha1 still matches what we installed). Never touch files
  we never managed (saves, options.txt, servers.dat, screenshots, user-added mods).
* mmc-pack components:
  * minecraft: `{"uid": "net.minecraft", "version": MC, "important": true}`
  * forge: `net.minecraftforge`; neoforge: `net.neoforged`
  * fabric: `net.fabricmc.intermediary` (version = MC) + `net.fabricmc.fabric-loader`
  * quilt: `net.fabricmc.intermediary` (version = MC) + `org.quiltmc.quilt-loader`
  * file: `{"formatVersion": 1, "components": [...]}`

## Local machine paths (module `paths`)

| | macOS | Windows | Linux |
|---|---|---|---|
| Modrinth App | `~/Library/Application Support/ModrinthApp` | `%APPDATA%\ModrinthApp` | `~/.local/share/ModrinthApp`, flatpak `~/.var/app/com.modrinth.ModrinthApp/data/ModrinthApp` |
| CurseForge instances | `~/Documents/curseforge/minecraft/Instances` | `%USERPROFILE%\curseforge\minecraft\Instances` | `~/Documents/curseforge/minecraft/Instances` (Flatpak) |
| Prism | `~/Library/Application Support/PrismLauncher` | `%APPDATA%\PrismLauncher` | `~/.local/share/PrismLauncher`, flatpak `~/.var/app/org.prismlauncher.PrismLauncher/data/PrismLauncher` |
| our data | `~/Library/Application Support/modpack-sync` | `%LOCALAPPDATA%\modpack-sync` | `$XDG_DATA_HOME` or `~/.local/share/modpack-sync` |

Prism's instance dir is `InstanceDir=` in `prismlauncher.cfg` (relative to the Prism dir),
default `instances`. Default `sync_dir` = `~/ModpackSync`.

### Modrinth App data

`app.db` (SQLite, open read-only with `file:...?mode=ro` URI): table `instances`
(`id, path, name, install_stage, applied_content_set_id`) joined to
`instance_content_sets` (`id, game_version, loader, loader_version`). The game dir is
`<ModrinthApp>/profiles/<instances.path>`. Only `install_stage = 'installed'`.
Fallback when the DB/tables are missing: `profiles/<dir>/profile.json` with
`metadata.game_version`, `metadata.loader`, `metadata.loader_version.id`.

### CurseForge App data

Each `Instances/<dir>/minecraftinstance.json`: `name`, `gameVersion`,
`baseModLoader.name` (`neoforge-21.1.267`, `forge-47.2.0`, `fabric-0.15.7-1.20.1`,
`quilt-...`; null/absent → vanilla), `installedAddons[]` each with `fileNameOnDisk`,
`allowModDistribution`, `installedFile.{downloadUrl, hashes[{type:1 = sha1, value}], fileLength}`.
The instance dir is the game dir.

## Config (`<data dir>/config.toml`, all optional)

```toml
sync_dir = "~/ModpackSync"
host = "sam"              # default: hostname, lowercased
poll_seconds = 60
install_own_packs = false
modrinth_dir = "..."        # overrides; may be a list for Linux (native + flatpak)
curseforge_instances_dir = "..."
prism_dir = "..."
```

## Service install

`python3 -m modpack_sync install-service` sets up auto-start at login:
macOS LaunchAgent, Windows Task Scheduler task (`pythonw.exe`, at logon), Linux systemd
user unit. Logs go to `<data dir>/modpack-sync.log` (rotating).

## Not in v1

Deleting a pack does not delete it elsewhere. Worlds are never shared.
