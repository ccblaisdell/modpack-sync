# Module interfaces

Contract between modules. Read DESIGN.md first. `modpack_sync/model.py` is done; import
its types, don't redefine them. Standard library only. Python 3.11+. Every module gets
tests in `tests/test_<module>.py` (`unittest`, no network, use `tempfile`).
Use `logging.getLogger(__name__)`; never `print` outside `__main__.py`.

## modpack_sync/config.py
```python
@dataclass
class Config:
    sync_dir: Path
    host: str
    poll_seconds: int = 60
    install_own_packs: bool = False
    modrinth_dirs: list[Path] | None = None          # None = auto-detect
    curseforge_instances_dirs: list[Path] | None = None
    prism_dirs: list[Path] | None = None
    data_dir: Path = ...                              # paths.data_dir()

def load_config(path: Path | None = None) -> Config      # default <data_dir>/config.toml; missing file = defaults; "~" expanded; str or list accepted for dir keys
def write_default_config(path: Path | None = None) -> Path   # writes a commented template if absent
```

## modpack_sync/paths.py
```python
def data_dir() -> Path                                     # see DESIGN table; created if missing
def cache_dir() -> Path                                    # data_dir()/"cache"
def modrinth_dirs(cfg: Config) -> list[Path]               # existing dirs only
def curseforge_instances_dirs(cfg: Config) -> list[Path]   # existing dirs only
def prism_dirs(cfg: Config) -> list[Path]                  # existing dirs only (native and/or flatpak)
def prism_instances_dir(prism_dir: Path) -> Path           # honours InstanceDir= in prismlauncher.cfg ([General] section or top level), relative or absolute
```
Platform via `sys.platform` ("darwin", "win32", else linux). Env vars `APPDATA`,
`LOCALAPPDATA`, `USERPROFILE`, `XDG_DATA_HOME`. Make functions testable by reading
`Path.home()` / `os.environ` at call time (tests patch them).

## modpack_sync/procs.py
```python
def running_command_lines() -> list[str]     # macOS/Linux: `ps -axww -o command=`; Windows: powershell -NoProfile -Command "Get-CimInstance Win32_Process | ForEach-Object { $_.CommandLine }" (CREATE_NO_WINDOW). On failure: log + return [].
def is_path_in_use(path: Path, cmdlines: list[str] | None = None) -> bool   # any cmdline contains the path; compare with separators normalised to "/" and, on Windows, case-insensitively
```

## modpack_sync/hashcache.py
```python
class HashCache:
    def __init__(self, path: Path)          # JSON file; missing/corrupt -> empty
    def sha1(self, file: Path) -> str       # cached by (str(abs path), size, mtime_ns)
    def save(self) -> None                  # atomic write (tmp + os.replace); only if changed
```

## modpack_sync/sources/common.py
```python
EXCLUDED_DIRS: frozenset[str]; EXCLUDED_TOP_FILES: frozenset[str]; EXCLUDED_ANYWHERE: frozenset[str]
def iter_game_files(game_dir: Path) -> Iterator[tuple[str, Path]]   # (relative '/' path, abs path), DESIGN exclusions, skips symlinks, sorted
def newest_mtime(game_dir: Path) -> float                           # max mtime over iter_game_files (0.0 if none)
def scan(inst: SourceInstance, hashes: HashCache) -> LocalPack       # LocalFile for each file; url = inst.known_files[basename].url when present and (known sha1 is None or equals the file's sha1)
```

## modpack_sync/sources/modrinth_app.py
```python
def discover(modrinth_dir: Path) -> list[SourceInstance]   # launcher="modrinth"; DB read-only via sqlite3 URI "file:<path>?mode=ro" (+ "&immutable=0"); fall back to profiles/*/profile.json; skip missing game dirs; never raises for one bad instance (log + skip)
```
Loader mapping: DB `loader` values `vanilla|forge|neoforge|fabric|quilt` (lowercase them); unknown → skip instance with warning.

## modpack_sync/sources/curseforge_app.py
```python
def discover(instances_dir: Path) -> list[SourceInstance]   # launcher="curseforge"; one per Instances/*/minecraftinstance.json (utf-8-sig)
def parse_base_mod_loader(name: str | None) -> Loader       # "neoforge-21.1.267" -> Loader("neoforge","21.1.267"); "forge-47.2.0" -> ("forge","47.2.0"); "fabric-0.15.7-1.20.1" -> ("fabric","0.15.7"); "quilt-0.26.0-1.20.1" -> ("quilt","0.26.0"); None/"" -> ("vanilla", None)
```
known_files: for each installedAddon with `installedFile.downloadUrl` truthy and
`allowModDistribution` not False → `known_files[fileNameOnDisk or installedFile.fileName] = KnownFile(url, sha1 from hashes type==1 or None)`.

## modpack_sync/resolve.py
```python
class ResolveError(Exception)                                   # network/API failure: caller retries next poll
MAX_BLOB_NON_MOD = 100 * 1024 * 1024
USER_AGENT = "modpack-sync/0.1"
def modrinth_lookup_sha1(sha1s: list[str]) -> dict[str, str]    # POST https://api.modrinth.com/v2/version_files {"hashes":[...],"algorithm":"sha1"}, batches of 500, timeout 30s; for each returned version pick the file whose hashes.sha1 matches; returns {sha1: url}; raises ResolveError on HTTP/network error
def resolve(pack: LocalPack, lookup=modrinth_lookup_sha1, cache: dict[str, str] | None = None) -> list[FileEntry]
```
`resolve`: files with `url` keep it. Files ending `.jar`/`.zip` without url → looked up
(skip sha1s already in `cache`; add hits to `cache`). Everything else → blob (`url=None`).
Blob files > MAX_BLOB_NON_MOD not under `mods/` are dropped with a warning.

## modpack_sync/store.py
```python
class Store:
    def __init__(self, sync_dir: Path)
    def latest(self, pack_id: str) -> PackDefinition | None
    def latest_all(self) -> dict[str, PackDefinition]     # newest revision per pack (lexical max of file stem); ignore names starting "." or "~", containing ".sync-conflict-", or not ending ".json"; unparseable file -> log + skip
    def blob_path(self, sha1: str) -> Path                # blobs/<sha1[:2]>/<sha1>
    def has_blob(self, sha1: str) -> bool
    def put_blob(self, sha1: str, src: Path) -> None      # no-op if exists; copy to tmp in same dir, verify sha1, os.replace; ValueError on mismatch
    def publish(self, defn: PackDefinition) -> Path       # all blob entries must exist (ValueError otherwise); writes packs/<pack_id>/<revision>.json atomically; refuses to overwrite
```

## modpack_sync/download.py
```python
class FetchError(Exception)
class Fetcher:
    def __init__(self, cache_dir: Path, store: Store, opener=urllib.request.urlopen)
    def fetch(self, entry: FileEntry) -> Path   # returns cache_dir/<sha1[:2]>/<sha1>; reuses if present; blob -> copy from store (FetchError if blob not synced yet); url -> download (User-Agent resolve.USER_AGENT, timeout 60, 3 attempts) to tmp, verify sha1, os.replace. FetchError on failure/mismatch.
```

## modpack_sync/prism.py
```python
STATE_FILE = ".modpack-sync.json"
def instance_dir(instances_dir: Path, pack_id: str) -> Path      # instances_dir / f"msync-{pack_id}"
def game_dir(inst_dir: Path) -> Path                             # existing ".minecraft" if present, else "minecraft"
def installed_revision(instances_dir: Path, pack_id: str) -> str | None
def mmc_pack(defn: PackDefinition) -> dict                       # per DESIGN
def install(defn: PackDefinition, instances_dir: Path, fetch: Callable[[FileEntry], Path]) -> None
```
`install`: fetch ALL entries first (any exception propagates before anything changes).
Then create/update: `instance.cfg` (only create if missing, else just update the
`name=` line; content `[General]\nConfigVersion=1.2\nInstanceType=OneSix\niconKey=default\nname=<name>\n`),
`mmc-pack.json` (always rewrite), copy each file into game dir (skip if already
identical sha1), delete files listed in the old state whose path isn't in the new
definition and whose current sha1 still equals the old state's sha1, remove now-empty
parent dirs (not the game dir), write state file last (atomic). Reject any entry path
that is absolute or contains `..` (ValueError, before changing anything).

## modpack_sync/sync.py
```python
def publish_once(cfg, store, hashes, *, discover_sources=..., now=time.time, in_use=procs.is_path_in_use, lookup=resolve.modrinth_lookup_sha1, url_cache: dict) -> list[str]   # returns published pack_ids
def install_once(cfg, store, fetcher, *, local_pack_ids: set[str], in_use=...) -> list[str]   # returns installed pack_ids
def run_forever(cfg) -> None
```
`publish_once`: for each SourceInstance from all modrinth/curseforge dirs: skip if in use
or `now() - newest_mtime(game_dir) < 30`; scan; if `content_hash` equals
`store.latest(pack_id).content_hash` skip; resolve; put blobs; publish with
`make_revision(cfg.host)`; on ResolveError log and continue. If two local instances share
a pack_id, use the one with the newest mtime.
`install_once`: for each prism dir (instances dir via paths.prism_instances_dir), for each
`store.latest_all()` pack: skip own packs (unless cfg.install_own_packs), skip if
installed revision == latest revision, skip if instance dir in use, else `prism.install`;
FetchError → log, retry next poll.
`run_forever`: logging to `<data_dir>/modpack-sync.log` (RotatingFileHandler 1 MB × 3)
+ stderr; loop publish then install every `poll_seconds`; one exception never kills the
loop; HashCache saved each loop; url cache persisted to `<data_dir>/urlcache.json`.

## modpack_sync/__main__.py and service.py
CLI (`python3 -m modpack_sync <cmd>`): `run`, `once` (publish+install one pass),
`status` (config, detected launcher dirs, local packs, synced packs + installed revisions),
`init-config`, `install-service`, `uninstall-service`.
`service.py`: `install_service() / uninstall_service()` using `sys.executable` (on
Windows swap `python.exe`→`pythonw.exe`) and the repo root as working dir / `PYTHONPATH`:
macOS `~/Library/LaunchAgents/com.modpack-sync.plist` (+ `launchctl bootstrap gui/<uid>`),
Linux `~/.config/systemd/user/modpack-sync.service` (+ `systemctl --user enable --now`),
Windows `schtasks /Create /TN modpack-sync /SC ONLOGON /RL LIMITED /F /TR "..."` then `/Run`.
Pure functions that *render* the plist/unit/command so they're unit-testable.
