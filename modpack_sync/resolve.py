"""Map each file of a LocalPack to a download URL, embed it, or leave it out (see DESIGN.md)."""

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


# Small files without a URL (configs, scripts) are embedded in the definition, within limits.
# Jars/zips without a URL are never embedded: they are left out (see DESIGN.md).
MAX_EMBED_FILE = 256 * 1024
MAX_EMBED_TOTAL = 2 * 1024 * 1024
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


def resolve(
    pack: LocalPack,
    lookup: Lookup = modrinth_lookup_sha1,
    cache: dict[str, str] | None = None,
) -> tuple[list[FileEntry], list[str]]:
    """Turn a LocalPack's files into FileEntries. Returns (entries, skipped paths).

    * Files that already carry a url keep it.
    * Unresolved .jar/.zip files are looked up on Modrinth by sha1 (sha1s already in
      `cache` are not looked up again; hits are added to `cache`). Still unresolved ones
      are skipped: mod files are never synced themselves.
    * Other files are embedded in the definition if each is <= MAX_EMBED_FILE and the
      running total stays <= MAX_EMBED_TOTAL (smallest first); the rest are skipped.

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
    skipped: list[str] = []
    embeddable = []
    for f in pack.files:
        url = f.url or (cache.get(f.sha1) if _is_lookup_candidate(f.path) else None)
        if url:
            entries.append(FileEntry(f.path, f.sha1, f.size, url))
        elif _is_lookup_candidate(f.path) or f.size > MAX_EMBED_FILE:
            skipped.append(f.path)
        else:
            embeddable.append(f)

    total = 0
    for f in sorted(embeddable, key=lambda f: (f.size, f.path)):
        if total + f.size > MAX_EMBED_TOTAL:
            skipped.append(f.path)
            continue
        raw = f.abs_path.read_bytes()
        entries.append(FileEntry.embed(f.path, f.sha1, raw))
        total += len(raw)

    if skipped:
        jars = [p for p in skipped if _is_lookup_candidate(p)]
        log.warning(
            "%s: leaving out %d file(s) with no public download (%d jar/zip), e.g. %s",
            pack.pack_id, len(skipped), len(jars), ", ".join(sorted(skipped)[:3]),
        )
    entries.sort(key=lambda e: e.path)
    return entries, sorted(skipped)
