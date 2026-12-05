"""Detect running processes, so we never touch an instance that is being played."""

from __future__ import annotations

import logging
import subprocess
import sys
from pathlib import Path

logger = logging.getLogger(__name__)

_TIMEOUT_SECONDS = 20
_PS_ARGS = ["ps", "-axww", "-o", "command="]
_POWERSHELL_ARGS = [
    "powershell",
    "-NoProfile",
    "-Command",
    "Get-CimInstance Win32_Process | ForEach-Object { $_.CommandLine }",
]
_NAME_CHARS = frozenset("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-")


def running_command_lines() -> list[str]:
    """Command lines of all running processes. Returns [] if they cannot be listed."""
    kwargs: dict = {}
    if sys.platform == "win32":
        cmd = _POWERSHELL_ARGS
        kwargs["creationflags"] = getattr(subprocess, "CREATE_NO_WINDOW", 0)
    else:
        cmd = _PS_ARGS
    try:
        proc = subprocess.run(
            cmd,
            capture_output=True,
            text=True,
            encoding="utf-8",
            errors="replace",
            timeout=_TIMEOUT_SECONDS,
            check=False,
            **kwargs,
        )
    except (OSError, subprocess.SubprocessError) as e:
        logger.warning("could not list running processes: %s", e)
        return []
    if proc.returncode != 0:
        logger.warning(
            "listing running processes failed (exit %s): %s",
            proc.returncode,
            (proc.stderr or "").strip(),
        )
        return []
    return [line for line in (proc.stdout or "").splitlines() if line.strip()]


def _normalise(text: str, case_insensitive: bool) -> str:
    text = text.replace("\\", "/")
    return text.lower() if case_insensitive else text


def is_path_in_use(path: Path, cmdlines: list[str] | None = None) -> bool:
    """True if any running command line mentions `path`.

    Separators are normalised to "/". On Windows (sys.platform == "win32") the
    comparison is case-insensitive. A match must end at a path boundary, so
    ".../msync-pack" does not match ".../msync-pack-2/...".
    """
    if cmdlines is None:
        cmdlines = running_command_lines()
    case_insensitive = sys.platform == "win32"
    needle = _normalise(str(path), case_insensitive)
    if not needle:
        return False
    for line in cmdlines:
        hay = _normalise(line, case_insensitive)
        start = 0
        while True:
            idx = hay.find(needle, start)
            if idx < 0:
                break
            end = idx + len(needle)
            if end == len(hay) or hay[end] not in _NAME_CHARS:
                return True
            start = idx + 1
    return False
