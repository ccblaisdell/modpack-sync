"""Fetch files that have no public download from another PC on the home network.

A pack's peer entries (see DESIGN.md) are files such as hand-added mods. Their bytes are never
synced. Instead, at Play, the PC fetches them over HTTP from the PC that built the pack, or
from any PC that already has the file. Each PC:

* keeps a shared random token in the sync folder (``.modpack-sync-token``); only PCs that can
  read the sync folder can fetch files;
* publishes its addresses in ``peers/<host>.json`` every poll (Syncthing syncs them);
* runs a small HTTP server (``PeerServer``) that serves only files it has indexed by sha1,
  and only to a request carrying an accepted token. Every served file is re-verified.

Standard library only. Meant for the LAN and Tailscale; nothing is served on the internet.
"""

from __future__ import annotations

import hashlib
import hmac
import http.client
import http.server
import ipaddress
import json
import logging
import os
import re
import secrets
import socket
import socketserver
import threading
import time
import uuid
from collections.abc import Callable
from pathlib import Path
from typing import TYPE_CHECKING

from modpack_sync import paths, prism

if TYPE_CHECKING:
    from modpack_sync.config import Config
    from modpack_sync.store import Store

log = logging.getLogger(__name__)

TOKEN_FILE = ".modpack-sync-token"
TOKEN_HEADER = "X-Modpack-Sync-Token"
PEERS_DIR = "peers"
_PROBE_ADDR = "192.0.2.1"  # TEST-NET-1: a UDP connect() only picks a route, it sends nothing
_TOKEN_RE = re.compile(r"[0-9a-f]{64}")
_SHA1_RE = re.compile(r"[0-9a-fA-F]{40}")
_FILE_PATH_RE = re.compile(r"/file/([0-9a-fA-F]{40})")
_CHUNK = 1 << 20


# -- token -------------------------------------------------------------------


def _read_token(path: Path) -> str | None:
    try:
        text = path.read_text(encoding="utf-8").strip()
    except (OSError, UnicodeDecodeError):
        return None
    return text if _TOKEN_RE.fullmatch(text) else None


def ensure_token(sync_dir: Path) -> str:
    """Return the shared token, creating the token file if it is missing.

    Never overwrites an existing file. Raises OSError if the file exists but is not a valid
    token yet (for example, Syncthing is still writing it); the caller retries next poll.
    """
    sync_dir = Path(sync_dir)
    path = sync_dir / TOKEN_FILE
    token = _read_token(path)
    if token is not None:
        return token
    if path.exists():
        raise OSError(f"{path} exists but holds no valid token yet")
    sync_dir.mkdir(parents=True, exist_ok=True)
    token = secrets.token_hex(32)
    tmp = sync_dir / f"{TOKEN_FILE}.tmp-{os.getpid()}-{uuid.uuid4().hex}"
    try:
        with open(tmp, "x", encoding="utf-8") as f:
            f.write(token + "\n")
            f.flush()
            os.fsync(f.fileno())
        if path.exists():  # another PC created it meanwhile: keep theirs
            return _read_token(path) or token
        os.replace(tmp, path)
    finally:
        try:
            tmp.unlink()
        except FileNotFoundError:
            pass
    return token


def accepted_tokens(sync_dir: Path) -> set[str]:
    """Every valid token in the sync folder: the token file and Syncthing conflict copies."""
    tokens: set[str] = set()
    try:
        entries = list(Path(sync_dir).iterdir())
    except OSError:
        return tokens
    for p in entries:
        if p.name.startswith(TOKEN_FILE) and p.is_file():
            token = _read_token(p)
            if token is not None:
                tokens.add(token)
    return tokens


def _client_token(sync_dir: Path) -> str | None:
    """The token this PC presents: the token file's, else the first accepted one."""
    own = _read_token(Path(sync_dir) / TOKEN_FILE)
    if own is not None:
        return own
    tokens = sorted(accepted_tokens(sync_dir))
    return tokens[0] if tokens else None


# -- address book -----------------------------------------------------------


def _atomic_write(dest: Path, data: bytes) -> None:
    dest.parent.mkdir(parents=True, exist_ok=True)
    tmp = dest.parent / f".tmp-{os.getpid()}-{uuid.uuid4().hex}"
    try:
        with open(tmp, "xb") as f:
            f.write(data)
            f.flush()
            os.fsync(f.fileno())
        os.replace(tmp, dest)
    except BaseException:
        try:
            tmp.unlink()
        except FileNotFoundError:
            pass
        raise


def local_addresses() -> list[str]:
    """This PC's non-loopback IPv4 addresses, primary outbound address first."""
    found: list[str] = []

    def add(text: str) -> None:
        try:
            addr = ipaddress.IPv4Address(text)
        except ValueError:
            return
        if addr.is_loopback or addr.is_unspecified or addr.is_multicast:
            return
        if str(addr) not in found:
            found.append(str(addr))

    try:  # connect() on a UDP socket only chooses the outgoing interface; no packet is sent
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as s:
            s.connect((_PROBE_ADDR, 9))
            add(s.getsockname()[0])
    except OSError:
        pass
    try:
        for info in socket.getaddrinfo(socket.gethostname(), None, socket.AF_INET, socket.SOCK_STREAM):
            add(info[4][0])
    except OSError:
        pass
    return found


def _record_name(host: str) -> str:
    safe = re.sub(r"[^A-Za-z0-9._-]", "_", host).lstrip(".")
    return f"{safe or 'pc'}.json"


def write_self(sync_dir: Path, host: str, port: int, *, now: Callable[[], float] = time.time) -> Path:
    """Publish this PC's name, port and addresses to ``peers/<host>.json``."""
    record = {"host": host, "port": int(port), "addresses": local_addresses(), "updated": now()}
    dest = Path(sync_dir) / PEERS_DIR / _record_name(host)
    _atomic_write(dest, json.dumps(record, indent=1, sort_keys=True).encode("utf-8"))
    return dest


def _valid_record(rec: object) -> bool:
    if not isinstance(rec, dict):
        return False
    host, port, addresses = rec.get("host"), rec.get("port"), rec.get("addresses")
    return (
        isinstance(host, str) and bool(host)
        and isinstance(port, int) and not isinstance(port, bool) and 0 < port <= 65535
        and isinstance(addresses, list) and all(isinstance(a, str) for a in addresses)
    )


def read_peers(sync_dir: Path) -> dict[str, dict]:
    """Address records of every PC that has published one, keyed by host name."""
    peers: dict[str, dict] = {}
    try:
        entries = sorted((Path(sync_dir) / PEERS_DIR).iterdir())
    except OSError:
        return peers
    for p in entries:
        name = p.name
        if name.startswith((".", "~")) or ".sync-conflict-" in name or not name.endswith(".json"):
            continue
        if not p.is_file():
            continue
        try:
            rec = json.loads(p.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            log.debug("ignoring unreadable peer record %s", p)
            continue
        if _valid_record(rec):
            peers[rec["host"]] = rec
    return peers


# -- server -----------------------------------------------------------------


class _Server(http.server.ThreadingHTTPServer):
    daemon_threads = True
    # SO_REUSEADDR lets a second process bind the same port on Windows. Refuse instead.
    allow_reuse_address = False

    def __init__(self, address: tuple[str, int], owner: PeerServer) -> None:
        self.owner = owner
        super().__init__(address, _Handler)

    def server_bind(self) -> None:
        # Skip HTTPServer's reverse-DNS lookup of the bind address; it can stall for seconds.
        socketserver.TCPServer.server_bind(self)
        self.server_name = "modpack-sync"
        self.server_port = self.server_address[1]


class _Handler(http.server.BaseHTTPRequestHandler):
    server_version = "modpack-sync"
    sys_version = ""

    def log_message(self, format: str, *args) -> None:  # one line per request, no token
        log.info("peer request from %s: %s", self.client_address[0], format % args)

    def log_error(self, format: str, *args) -> None:  # send_error would log the request twice
        pass

    def do_GET(self) -> None:
        owner: PeerServer = self.server.owner
        try:
            if not self._authorized(owner.sync_dir):
                self.send_error(403, "missing or unknown token")
                return
            match = _FILE_PATH_RE.fullmatch(self.path.split("?", 1)[0])
            if match is None:
                self.send_error(404)
                return
            sha1 = match.group(1).lower()
            path = owner.resolve(sha1)
            if path is None:
                self.send_error(404)
                return
            self._send_verified(path, sha1)
        except (BrokenPipeError, ConnectionResetError):
            pass  # the fetching PC went away mid-transfer
        except Exception:
            log.exception("peer request for %s failed", self.path)
            try:
                self.send_error(500)
            except OSError:
                pass

    def _authorized(self, sync_dir: Path) -> bool:
        presented = self.headers.get(TOKEN_HEADER, "")
        if not presented:
            return False
        presented_b = presented.encode("utf-8", "replace")
        return any(
            hmac.compare_digest(presented_b, t.encode("ascii"))
            for t in accepted_tokens(sync_dir)
        )

    def _send_verified(self, path: Path, sha1: str) -> None:
        """Serve ``path`` only if its current content still has the requested sha1."""
        try:
            f = open(path, "rb")
        except OSError:
            self.send_error(404)
            return
        with f:
            size = os.fstat(f.fileno()).st_size
            h = hashlib.sha1()
            for chunk in iter(lambda: f.read(_CHUNK), b""):
                h.update(chunk)
            if h.hexdigest() != sha1:
                log.warning("not serving %s: its content changed since it was indexed", path)
                self.send_error(404, "file changed")
                return
            f.seek(0)
            self.send_response(200)
            self.send_header("Content-Type", "application/octet-stream")
            self.send_header("Content-Length", str(size))
            self.end_headers()
            remaining = size
            while remaining > 0:
                chunk = f.read(min(_CHUNK, remaining))
                if not chunk:
                    break  # shrank since the hash pass; the fetcher's sha1 check will reject it
                self.wfile.write(chunk)
                remaining -= len(chunk)


class PeerServer:
    """Serves indexed files to PCs that present an accepted token. Run in a daemon thread.

    Construction binds the port and raises OSError if it is taken.
    """

    def __init__(self, sync_dir: Path, port: int, *, bind: str = "0.0.0.0") -> None:
        self.sync_dir = Path(sync_dir)
        self._index: dict[str, Path] = {}
        self._lock = threading.Lock()
        self._httpd = _Server((bind, port), self)
        self.port: int = self._httpd.server_address[1]
        self._thread: threading.Thread | None = None

    def set_index(self, index: dict[str, Path]) -> None:
        with self._lock:
            self._index = {k.lower(): v for k, v in index.items()}

    def resolve(self, sha1: str) -> Path | None:
        with self._lock:
            return self._index.get(sha1.lower())

    def start(self) -> None:
        if self._thread is not None:
            return
        self._thread = threading.Thread(
            target=self._httpd.serve_forever, name="modpack-sync-peer", daemon=True
        )
        self._thread.start()
        log.info("serving files to peers on port %d", self.port)

    def close(self) -> None:
        self._httpd.shutdown()
        self._httpd.server_close()
        self._thread = None


def build_serve_index(cfg: Config, store: Store) -> dict[str, Path]:
    """sha1 -> local path, for every file this PC can serve to peers.

    * Peer entries of the newest definition of each pack built on this PC.
    * Every file recorded in the state file of a Prism instance this PC manages.
    """
    from modpack_sync import sync  # imported here: sync imports this module

    index: dict[str, Path] = {}
    for inst in sync.discover_local(cfg):
        defn = store.latest(inst.pack_id)
        if defn is None:
            continue
        for entry in defn.files:
            if entry.peer:
                _index_add(index, entry.sha1, inst.game_dir, entry.path)

    for prism_dir in paths.prism_dirs(cfg):
        instances_dir = paths.prism_instances_dir(prism_dir)
        try:
            inst_dirs = sorted(instances_dir.glob(f"{prism.INSTANCE_PREFIX}*"))
        except OSError:
            continue
        for inst_dir in inst_dirs:
            if not inst_dir.is_dir():
                continue
            game = prism.game_dir(inst_dir)
            state = prism._read_state(game)
            if not state:
                continue
            for rel, sha1 in state["files"].items():
                if isinstance(sha1, str):
                    _index_add(index, sha1, game, rel)
    return index


def _index_add(index: dict[str, Path], sha1: str, root: Path, rel: object) -> None:
    if not isinstance(rel, str) or not _SHA1_RE.fullmatch(sha1):
        return
    try:
        parts = prism._safe_parts(rel)  # refuses "..", absolute, and protected paths
    except ValueError:
        return
    index[sha1.lower()] = Path(root).joinpath(*parts)


# -- client -----------------------------------------------------------------


CONNECT_TIMEOUT = 2.0  # seconds to open a connection to a peer
READ_TIMEOUT = 60.0  # seconds to wait for data during a transfer


def fetch_from_peers(
    sync_dir: Path,
    sha1: str,
    dest_tmp: Path,
    prefer_host: str,
    own_host: str,
    *,
    dead: set[tuple[str, int]] | None = None,
    connect_timeout: float = CONNECT_TIMEOUT,
    read_timeout: float = READ_TIMEOUT,
) -> bool:
    """Download the file with ``sha1`` from a peer into ``dest_tmp``. True if it verified.

    Tries ``prefer_host`` (the pack's origin) first, then the other PCs in name order, never
    ``own_host``. Each published address is tried in turn. The bytes are checked against
    ``sha1`` before True is returned; on False nothing is left at ``dest_tmp``.

    ``dead`` is a set the caller keeps for one fetch: an address:port that refused or timed
    out a connection is added to it and skipped by later calls that share the set, so a
    pack with many peer files doesn't wait on an offline PC once per file.
    """
    sha1 = sha1.lower()
    if not _SHA1_RE.fullmatch(sha1):
        return False
    token = _client_token(sync_dir)
    if token is None:
        log.warning("no peer token in %s; cannot fetch %s from peers", sync_dir, sha1)
        return False
    peers = read_peers(sync_dir)
    order = [prefer_host] if prefer_host in peers and prefer_host != own_host else []
    order += sorted(h for h in peers if h != own_host and h not in order)
    for host in order:
        rec = peers[host]
        for addr in rec["addresses"]:
            if dead is not None and (addr, rec["port"]) in dead:
                continue
            if _download(addr, rec["port"], sha1, token, Path(dest_tmp), connect_timeout, read_timeout, dead):
                log.info("fetched %s from %s (%s)", sha1, host, addr)
                return True
    return False


def _download(
    addr: str,
    port: int,
    sha1: str,
    token: str,
    dest: Path,
    connect_timeout: float,
    read_timeout: float,
    dead: set[tuple[str, int]] | None,
) -> bool:
    try:
        ipaddress.IPv4Address(addr)
    except ValueError:
        return False
    ok = False
    conn = http.client.HTTPConnection(addr, port, timeout=connect_timeout)
    try:
        try:
            conn.connect()
        except OSError as e:  # refused, timed out, unreachable: remember it for this fetch
            log.debug("%s:%d unreachable: %s", addr, port, e)
            if dead is not None:
                dead.add((addr, port))
            return False
        conn.sock.settimeout(read_timeout)
        conn.request("GET", f"/file/{sha1}", headers={TOKEN_HEADER: token, "User-Agent": "modpack-sync"})
        resp = conn.getresponse()
        if resp.status != 200:
            log.debug("%s:%d answered %d for %s", addr, port, resp.status, sha1)
            return False
        dest.parent.mkdir(parents=True, exist_ok=True)
        h = hashlib.sha1()
        with open(dest, "wb") as out:
            while True:
                chunk = resp.read(_CHUNK)
                if not chunk:
                    break
                h.update(chunk)
                out.write(chunk)
        if h.hexdigest() != sha1:
            log.warning("%s:%d sent bytes that do not match %s", addr, port, sha1)
            return False
        ok = True
        return True
    except (OSError, http.client.HTTPException) as e:
        log.debug("%s:%d unavailable for %s: %s", addr, port, sha1, e)
        return False
    finally:
        conn.close()
        if not ok:
            try:
                dest.unlink()
            except OSError:
                pass
