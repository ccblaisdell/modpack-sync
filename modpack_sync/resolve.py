"""Map each file of a LocalPack to a download URL, or mark it as a blob (see DESIGN.md)."""

from __future__ import annotations

import json
import logging
import urllib.error
import urllib.request
from collections.abc import Callable

from modpack_sync.model import FileEntry, LocalPack

log = logging.getLogger(__name__)


class ResolveError(Exception):
    """Network or API failure while resolving; the caller retries on the next poll."""


MAX_BLOB_NON_MOD = 100 * 1024 * 1024
USER_AGENT = "modpack-sync/0.1"
MODRINTH_VERSION_FILES_URL = "https://api.modrinth.com/v2/version_files"
_BATCH_SIZE = 500
_TIMEOUT_SECONDS = 30
_LOOKUP_SUFFIXES = (".jar", ".zip")

Lookup = Callable[[list[str]], dict[str, str]]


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


def _is_mod(path: str) -> bool:
    return path.lower().startswith("mods/")


def resolve(
    pack: LocalPack,
    lookup: Lookup = modrinth_lookup_sha1,
    cache: dict[str, str] | None = None,
) -> list[FileEntry]:
    """Turn a LocalPack's files into FileEntries (url set, or None for blobs).

    Files that already carry a url keep it. Unresolved .jar/.zip files are looked up by
    sha1 (sha1s already in `cache` are not looked up again; hits are added to `cache`).
    Everything else becomes a blob. Blobs over MAX_BLOB_NON_MOD outside mods/ are dropped.
    A failing `lookup` raises its exception (ResolveError) to the caller.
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

    entries: list[FileEntry] = []
    for f in pack.files:
        if f.url:
            entries.append(FileEntry(f.path, f.sha1, f.size, f.url))
            continue
        url = cache.get(f.sha1) if _is_lookup_candidate(f.path) else None
        if url:
            entries.append(FileEntry(f.path, f.sha1, f.size, url))
            continue
        if not _is_mod(f.path) and f.size > MAX_BLOB_NON_MOD:
            log.warning(
                "skipping %s: %d bytes is over the %d byte blob limit outside mods/",
                f.path,
                f.size,
                MAX_BLOB_NON_MOD,
            )
            continue
        entries.append(FileEntry(f.path, f.sha1, f.size, None))
    return entries
