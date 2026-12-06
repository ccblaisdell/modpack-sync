"""Map each file of a LocalPack to a download URL, an embedded copy, or a peer fetch (see DESIGN.md)."""

from __future__ import annotations

import json
import logging
import sys
import urllib.error
import urllib.request
from array import array
from collections.abc import Callable
from pathlib import Path

from modpack_sync.model import FileEntry, LocalFile, LocalPack

log = logging.getLogger(__name__)


class ResolveError(Exception):
    """Network or API failure while resolving; the caller retries on the next poll."""


# Small files without a URL (configs, scripts) are embedded in the definition, within limits.
# Jars/zips without a URL are never embedded: they become peer entries (see DESIGN.md).
MAX_EMBED_FILE = 256 * 1024
MAX_EMBED_TOTAL = 2 * 1024 * 1024
USER_AGENT = "modpack-sync/0.1"
MODRINTH_VERSION_FILES_URL = "https://api.modrinth.com/v2/version_files"
_BATCH_SIZE = 500
_TIMEOUT_SECONDS = 30
_LOOKUP_SUFFIXES = (".jar", ".zip")
CURSEFORGE_FINGERPRINTS_URL = "https://api.curseforge.com/v1/fingerprints/432"  # 432 = Minecraft
_CF_BATCH_SIZE = 1000
_CF_SEED = 1
_CF_SHA1_ALGO = 1  # CurseForge hash "algo" for sha1
# CurseForge fingerprints ignore these bytes (tab, LF, CR, space) before hashing.
_CF_IGNORED_BYTES = b"\t\n\r "
_MASK32 = 0xFFFFFFFF
_MURMUR_M = 0x5BD1E995
_MURMUR_R = 24

Lookup = Callable[[list[str]], dict[str, str]]
CfLookup = Callable[[list[tuple[str, int]]], dict[str, str]]


def _murmur2_32(data: bytes, seed: int) -> int:
    """MurmurHash2, 32-bit (Austin Appleby's reference algorithm, pure Python)."""
    m, r = _MURMUR_M, _MURMUR_R
    length = len(data)
    h = (seed ^ length) & _MASK32
    nblocks = length // 4
    # Little-endian 32-bit blocks. array("I") is 4 bytes on every platform we run on, and
    # byteswap() keeps this right on big-endian hosts. Much faster than slicing bytes.
    blocks = array("I")
    blocks.frombytes(data[: nblocks * 4])
    if sys.byteorder == "big":
        blocks.byteswap()
    for k in blocks:
        k = (k * m) & _MASK32
        k ^= k >> r
        k = (k * m) & _MASK32
        h = (h * m) & _MASK32
        h ^= k
    tail = data[nblocks * 4 :]
    if len(tail) >= 3:
        h ^= tail[2] << 16
    if len(tail) >= 2:
        h ^= tail[1] << 8
    if len(tail) >= 1:
        h ^= tail[0]
        h = (h * m) & _MASK32
    h ^= h >> 13
    h = (h * m) & _MASK32
    h ^= h >> 15
    return h


def curseforge_fingerprint(data: bytes) -> int:
    """CurseForge's file fingerprint: MurmurHash2 (seed 1) of the bytes minus whitespace."""
    return _murmur2_32(bytes(data).translate(None, _CF_IGNORED_BYTES), _CF_SEED)


def curseforge_fingerprint_file(path: Path | str) -> int:
    return curseforge_fingerprint(Path(path).read_bytes())


def curseforge_lookup(files: list[tuple[str, int]], api_key: str) -> dict[str, str]:
    """Return {sha1: downloadUrl} for files CurseForge knows by fingerprint.

    `files` are (sha1, fingerprint) pairs. A result is included only when CurseForge gives
    a non-null downloadUrl and the matched file's sha1 equals the requested one.
    Batched (at most 1000 fingerprints per request). Raises ResolveError on any HTTP,
    network or response-format failure.
    """
    # Keyed by lowercase sha1 so comparisons are case-insensitive; keeps the caller's spelling.
    wanted = {sha1.lower(): sha1 for sha1, _ in files}
    pairs = list({sha1.lower(): (sha1, fp) for sha1, fp in files}.values())
    result: dict[str, str] = {}
    for start in range(0, len(pairs), _CF_BATCH_SIZE):
        batch = pairs[start : start + _CF_BATCH_SIZE]
        data = _post_fingerprints([fp for _, fp in batch], api_key)
        result.update(_pick_cf_urls(wanted, data))
    return result


def _post_fingerprints(fingerprints: list[int], api_key: str) -> dict:
    body = json.dumps({"fingerprints": fingerprints}).encode("utf-8")
    req = urllib.request.Request(
        CURSEFORGE_FINGERPRINTS_URL,
        data=body,
        method="POST",
        headers={
            "x-api-key": api_key,
            "Content-Type": "application/json",
            "Accept": "application/json",
            "User-Agent": USER_AGENT,
        },
    )
    try:
        with urllib.request.urlopen(req, timeout=_TIMEOUT_SECONDS) as resp:
            payload = resp.read()
        data = json.loads(payload)
    except urllib.error.HTTPError as e:
        raise ResolveError(f"CurseForge fingerprint lookup failed: HTTP {e.code}") from e
    except (OSError, ValueError) as e:  # URLError, timeouts, bad JSON / encoding
        raise ResolveError(f"CurseForge fingerprint lookup failed: {e}") from e
    if not isinstance(data, dict):
        raise ResolveError("CurseForge fingerprint lookup returned an unexpected response")
    return data


def _pick_cf_urls(wanted: dict[str, str], data: dict) -> dict[str, str]:
    body = data.get("data")
    matches = body.get("exactMatches") if isinstance(body, dict) else None
    found: dict[str, str] = {}
    for match in matches or []:
        file = match.get("file") if isinstance(match, dict) else None
        if not isinstance(file, dict):
            continue
        url = file.get("downloadUrl")
        if not isinstance(url, str) or not url:
            continue
        for h in file.get("hashes") or []:
            if not isinstance(h, dict) or h.get("algo") != _CF_SHA1_ALGO:
                continue
            value = h.get("value")
            if isinstance(value, str) and value.lower() in wanted:
                found[wanted[value.lower()]] = url
    return found


def modrinth_lookup_sha1(sha1s: list[str]) -> dict[str, str]:
    """Return {sha1: download url} for every sha1 Modrinth knows; unknown hashes are absent.

    Requests are batched (at most 500 hashes each). Raises ResolveError on any HTTP,
    network or response-format failure.
    """
    unique = list(dict.fromkeys(sha1s))
    result: dict[str, str] = {}
    for start in range(0, len(unique), _BATCH_SIZE):
        batch = unique[start : start + _BATCH_SIZE]
        data = _post_version_files(batch)
        result.update(_pick_urls(batch, data))
    return result


def _post_version_files(batch: list[str]) -> dict:
    body = json.dumps({"hashes": batch, "algorithm": "sha1"}).encode("utf-8")
    req = urllib.request.Request(
        MODRINTH_VERSION_FILES_URL,
        data=body,
        method="POST",
        headers={"Content-Type": "application/json", "User-Agent": USER_AGENT},
    )
    try:
        with urllib.request.urlopen(req, timeout=_TIMEOUT_SECONDS) as resp:
            payload = resp.read()
        data = json.loads(payload)
    except urllib.error.HTTPError as e:
        raise ResolveError(f"Modrinth version_files lookup failed: HTTP {e.code}") from e
    except (OSError, ValueError) as e:  # URLError, timeouts, bad JSON / encoding
        raise ResolveError(f"Modrinth version_files lookup failed: {e}") from e
    if not isinstance(data, dict):
        raise ResolveError("Modrinth version_files lookup returned an unexpected response")
    return data


def _pick_urls(batch: list[str], data: dict) -> dict[str, str]:
    by_hash = {str(k).lower(): v for k, v in data.items()}
    found: dict[str, str] = {}
    for sha1 in batch:
        version = by_hash.get(sha1.lower())
        if not isinstance(version, dict):
            continue
        for f in version.get("files") or []:
            file_sha1 = (f.get("hashes") or {}).get("sha1")
            if isinstance(file_sha1, str) and file_sha1.lower() == sha1.lower() and f.get("url"):
                found[sha1] = f["url"]
                break
    return found


def _is_lookup_candidate(path: str) -> bool:
    return path.lower().endswith(_LOOKUP_SUFFIXES)


def resolve(
    pack: LocalPack,
    lookup: Lookup = modrinth_lookup_sha1,
    cache: dict[str, str] | None = None,
    cf_lookup: CfLookup | None = None,
) -> tuple[list[FileEntry], list[str]]:
    """Turn a LocalPack's files into FileEntries. Returns (entries, skipped).

    * Files that already carry a url keep it.
    * Unresolved .jar/.zip files are looked up on Modrinth by sha1 (sha1s already in
      `cache` are not looked up again; hits are added to `cache`).
    * Jars/zips still unresolved after that are fingerprinted and looked up on CurseForge
      with `cf_lookup` (one call; hits go to `cache` too). Skipped when cf_lookup is None.
    * Other files are embedded in the definition if each is <= MAX_EMBED_FILE and the
      running total stays <= MAX_EMBED_TOTAL (smallest first).
    * Everything else (unresolved jars/zips, files too big to embed) becomes a peer entry:
      its bytes are fetched from a PC on the home network at Play time, never synced.

    `skipped` is always empty now; it is kept so callers keep the same shape.
    A failing `lookup` or `cf_lookup` raises its exception (ResolveError) to the caller.
    """
    if cache is None:
        cache = {}

    pending = list(
        dict.fromkeys(
            f.sha1
            for f in pack.files
            if f.url is None and _is_lookup_candidate(f.path) and f.sha1 not in cache
        )
    )
    if pending:
        hits = lookup(pending)
        for sha1 in pending:
            url = hits.get(sha1)
            if url:
                cache[sha1] = url

    if cf_lookup is not None:
        fingerprints: dict[str, int] = {}
        for f in pack.files:
            if (
                f.url is None
                and _is_lookup_candidate(f.path)
                and f.sha1 not in cache
                and f.sha1 not in fingerprints
            ):
                try:
                    fingerprints[f.sha1] = curseforge_fingerprint_file(f.abs_path)
                except OSError as e:
                    log.warning("%s: cannot read %s for a CurseForge lookup: %s", pack.pack_id, f.path, e)
        if fingerprints:
            hits = cf_lookup(list(fingerprints.items()))
            for sha1 in fingerprints:
                url = hits.get(sha1)
                if url:
                    cache[sha1] = url

    entries: list[FileEntry] = []
    embeddable = []
    for f in pack.files:
        url = f.url or (cache.get(f.sha1) if _is_lookup_candidate(f.path) else None)
        if url:
            entries.append(FileEntry(f.path, f.sha1, f.size, url))
        elif _is_lookup_candidate(f.path) or f.size > MAX_EMBED_FILE:
            entries.append(_peer_entry(f))
        else:
            embeddable.append(f)

    total = 0
    for f in sorted(embeddable, key=lambda f: (f.size, f.path)):
        if total + f.size > MAX_EMBED_TOTAL:
            entries.append(_peer_entry(f))
            continue
        raw = f.abs_path.read_bytes()
        entries.append(FileEntry.embed(f.path, f.sha1, raw))
        total += len(raw)

    peers = [e.path for e in entries if e.peer]
    if peers:
        jars = [p for p in peers if _is_lookup_candidate(p)]
        log.warning(
            "%s: %d file(s) have no public download (%d jar/zip), e.g. %s; they will be "
            "fetched from this PC at Play",
            pack.pack_id, len(peers), len(jars), ", ".join(sorted(peers)[:3]),
        )
    entries.sort(key=lambda e: e.path)
    return entries, []


def _peer_entry(f: LocalFile) -> FileEntry:
    return FileEntry(f.path, f.sha1, f.size, peer=True)
