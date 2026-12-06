# modpack-sync design

A background program that runs on every home PC (macOS, Windows 10/11, Bazzite Linux).
It notices modpacks built in the **Modrinth App** or **CurseForge App** and publishes a
small **definition** of each into a shared folder, which Syncthing keeps in sync between
PCs. On every other PC, each recently edited pack appears in **Prism Launcher** as a
lightweight placeholder. A pack's files are only downloaded when someone clicks **Play**.

**No mod or game files are ever synced.** Only definitions are synced: download URLs, plus
small config files embedded as text.

Python 3.11+, **standard library only** (no pip installs). Tests use `unittest`
(`python3 -m unittest discover -s tests -t .`). Package: `modpack_sync/`.

## Flow

```
Modrinth App / CurseForge App instance                       (PC that built the pack)
   └─ sources.*     scan → LocalPack (files + hashes, mc version, loader)
        └─ resolve  URL for each mod; embed small configs; the rest are peer entries
             └─ store   packs/<pack_id>/<revision>.json   ⇅ Syncthing (definitions only)
Prism Launcher                                                (every other PC)
   └─ stubs     placeholder instance: instance.cfg + mmc-pack.json + pre-launch command
   └─ Play  →   pre-launch `fetch <pack_id>` → download files, verify sha1 → game starts
                (peer entries are copied from a PC on the network, see "Peer fetch")
```

## Shared sync folder (`sync_dir`, synced by Syncthing)

```
<sync_dir>/
  packs/<pack_id>/<revision>.json     one PackDefinition, written once, never modified
  peers/<host>.json                   each PC's address record, rewritten every poll
  .modpack-sync-token                 shared secret for peer fetches (see "Peer fetch")
```

* Files are immutable, so two PCs publishing at once can't conflict.
* `revision` = `YYYYMMDDTHHMMSSZ-<host>` (UTC). Lexical order = time order. Newest wins.
* Writes go to a temp name in the same directory, then `os.replace` (atomic).

## PackDefinition JSON (format 4, see `modpack_sync/model.py`)

```json
{
  "format": 4,
  "pack_id": "sam-1f3a9c2e",
  "name": "Fresh & Smooth",
  "revision": "20261205T230000Z-sam",
  "origin": {"host": "sam", "launcher": "modrinth"},
  "minecraft": "1.21.1",
  "loader": {"type": "neoforge", "version": "21.1.267"},
  "content_hash": "<sha256 of the scanned instance>",
  "source_modified": 1764975600.0,
  "skipped": [],
  "files": [
    {"path": "mods/sodium.jar", "sha1": "...", "size": 123, "url": "https://cdn.modrinth.com/..."},
    {"path": "config/sodium.json", "sha1": "...", "size": 45, "url": null, "data": "<gzip+base64>"},
    {"path": "mods/hand-added.jar", "sha1": "...", "size": 77, "url": null, "peer": true}
  ]
}
```

Each file has exactly one of `url` (downloaded at Play), `data` (embedded bytes), or
`"peer": true` (copied at Play from another PC, by sha1; see "Peer fetch"). `peer` is written
only when true. `skipped` is always empty in format 4 and kept for shape. Format 3 and older
are ignored. `source_modified` is the newest file
time in the source instance, meaning when the pack was last edited or played where it was
built. Paths always use `/`. `loader.type` is one of `vanilla`, `forge`, `neoforge`,
`fabric`, `quilt`.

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
`sources/common.py` is the authoritative list.

## Pack identity

`pack_id = "<host>-<first 8 hex of sha1(launcher + NUL + instance key)>"`. The instance key is
the launcher's own ID for the instance: Modrinth App `instances.id`, or CurseForge
`minecraftinstance.json` `guid`. The fallback is the instance folder name. So:

* two different packs that share a name ("New instance", "test") never merge;
* renaming a pack keeps its id;
* a pack copied to another PC is a separate pack there.

Prism shows each pack as **"name · host"**. Placeholders whose pack no longer exists are
removed, but only if they were never downloaded (no state file, no `saves/`).
Format 3 introduced this scheme. Format 1–2 definitions (name-based ids) are ignored. Format 4
added peer entries and ignores format 3.

## Publishing (per source instance, every poll)

1. Skip if any file changed in the last 30 s (still being edited). A pack being played is
   published too. Skip if the pack's newest revision was published less than 10 minutes ago
   (`MIN_REPUBLISH_SECONDS`), unless the pack has no definition yet. A new pack publishes
   at once. After each publish, keep only the newest 5 revisions (`Store.prune`).
2. Scan → `LocalPack`. Compute `content_hash`. Do nothing if it equals the newest
   published revision's hash, unless the instance's newest file is a day or more newer
   than that revision's `source_modified`. A republish then keeps the age filter accurate.
3. Resolve each file:
   * **Download URL.** CurseForge-App files use `installedFile.downloadUrl` from
     `minecraftinstance.json` when present and `allowModDistribution` is not false. Every
     other `.jar`/`.zip` is looked up on Modrinth by sha1 (`POST
     https://api.modrinth.com/v2/version_files`, batched ≤ 500).
   * **CurseForge fallback** (only when `curseforge_api_key` is set). Jars/zips Modrinth
     doesn't know are fingerprinted (MurmurHash2, seed 1, over the bytes with whitespace
     removed) and sent to `POST https://api.curseforge.com/v1/fingerprints/432`, batched
     ≤ 1000. A match is used only if it has a non-null `downloadUrl` and its sha1 equals
     the file's sha1.
   * **Embedded.** Other files of ≤ 256 KiB (configs, scripts) are embedded,
     smallest first, up to 2 MiB per pack.
   * **Peer entry**: jars/zips with no public URL (mods added by hand, CurseForge mods whose
     authors block third-party downloads), and anything else too big to embed. Only the
     path, sha1 and size are published. The bytes are fetched at Play from a PC on the
     network (see "Peer fetch"). Mod files are never synced.
4. Write the definition.

## Prism placeholders (every poll; downloads nothing)

* Skip packs whose `pack_id` also exists in a local Modrinth/CurseForge instance on this
  PC (the builder already has it), unless `install_own_packs = true`.
* Create a placeholder only for packs with `source_modified` within
  `install_max_age_days` (default 30; 0 = all). Placeholders that already exist are always
  refreshed and are never removed.
* Instance dir: `<prism instances>/msync-<pack_id>/` with `instance.cfg` (name,
  `OverrideCommands=true`, `PreLaunchCommand=…`; other user settings are kept),
  `mmc-pack.json` (components below), and the group "Shared packs" in `instgroups.json`.
* mmc-pack components:
  * minecraft: `{"uid": "net.minecraft", "version": MC, "important": true}`
  * forge: `net.minecraftforge`; neoforge: `net.neoforged`
  * fabric: `net.fabricmc.intermediary` (version = MC) + `net.fabricmc.fabric-loader`
  * quilt: `net.fabricmc.intermediary` (version = MC) + `org.quiltmc.quilt-loader`
  * file: `{"formatVersion": 1, "components": [...]}`

## Fetch at Play (Prism pre-launch command)

* Native Prism runs `<python> <app>/fetch.py <pack_id>` (`pythonw.exe` on Windows, so no
  console window). Flatpak Prism can't see the sync folder or run host programs, so it
  runs `sh <instance>/.msync-fetch.sh`. That script writes `.msync-request` in the
  instance dir and waits. The host service checks every 2 s, writes `.msync-accepted`,
  fetches, and writes `.msync-result` (exit code + message). No sandbox permissions
  are changed.
* Already at the newest revision → exit 0 immediately. Definition missing but files
  present → play what's installed.
* Download everything first (cache dir, verify sha1). Peer entries come from another PC
  (below). If some can't be had, Play stops with "N file(s) for <pack> are only on <host>:
  turn <host> on and press Play again". Only then change the instance, using
  the same safety rules as before: game dir `minecraft/`, state file
  `minecraft/.modpack-sync.json` = `{"pack_id", "revision", "files": {path: sha1}}`. Remove
  files the previous revision managed but the new one doesn't, only if they're unmodified.
  Never touch files we never managed (saves, options.txt, servers.dat, screenshots,
  user-added mods). Delete the cache entries afterwards.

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

## Peer fetch (module `peer`)

Files with no public download (peer entries) are never synced. Instead, at Play, the PC
fetches them over HTTP from the PC that built the pack (`origin.host`), or else from any
other home PC that has the file. That PC must be on and running modpack-sync.

* **Token.** `<sync_dir>/.modpack-sync-token` holds `secrets.token_hex(32)`, created by the
  first PC that runs. Every PC accepts every token in that file and its Syncthing conflict
  copies. Each request must send it in the `X-Modpack-Sync-Token` header. Only PCs that can
  read the shared folder can fetch.
* **Address book.** Each poll, each PC writes `peers/<host>.json` = `{"host", "port",
  "addresses": [IPv4 strings], "updated"}`. The addresses are the PC's non-loopback IPv4
  addresses, primary first. Nothing is sent to find them.
* **Server.** Each PC runs a small server on TCP `peer_port` (default **47621**) bound to all
  interfaces, in a background thread. It answers only `GET /file/<sha1>`. It serves a file
  only if its index maps that sha1 to a path and the file still hashes to that sha1 when
  served. The index holds: peer entries of the newest definition of each pack built on this
  PC, and every file in the state file of each Prism instance this PC manages. Everything
  else gets 404, and a missing or wrong token gets 403. There is no directory listing and no
  path input from the client. Each request logs one line, without the token.
* **Client.** Tries the origin PC first, then the other PCs in name order (never this PC),
  and each of their addresses in turn, with a 5 s timeout. The bytes are verified against
  the sha1 before they are used.
* **Firewall.** The Windows setup script adds an inbound rule for `pythonw.exe` on TCP
  47621. On macOS and Linux, allow incoming connections for Python or the port if a
  firewall prompts or blocks it.
* **Scope.** LAN and Tailscale only. The server is never exposed to the internet, and the
  token and fetched files are never written to the sync folder.
* If the port is already taken, the PC logs a warning and keeps working, but it does not
  serve files to others.

## Config (`<data dir>/config.toml`, all optional)

```toml
sync_dir = "~/ModpackSync"
host = "sam"              # default: hostname, lowercased
poll_seconds = 60
install_own_packs = false
modrinth_dir = "..."        # overrides; may be a list for Linux (native + flatpak)
curseforge_instances_dir = "..."
prism_dir = "..."
curseforge_api_key = "..."  # build PCs only; or env MODPACK_SYNC_CURSEFORGE_KEY
peer_port = 47621           # TCP port for copying peer files between PCs
```

## Service install

`python3 -m modpack_sync install-service` sets up auto-start at login:
macOS LaunchAgent, Windows Task Scheduler task (`pythonw.exe`, at logon), Linux systemd
user unit. Logs go to `<data dir>/modpack-sync.log` (rotating).

## Not in v1

Deleting a pack does not delete it elsewhere. Worlds are never shared.
