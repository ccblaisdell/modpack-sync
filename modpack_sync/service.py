"""Auto-start at login: LaunchAgent (macOS), systemd user unit (Linux), scheduled task (Windows).

The render_* functions are pure so they can be unit-tested on any OS.
"""

from __future__ import annotations

import logging
import ntpath
import os
import plistlib
import subprocess
import sys
from pathlib import Path

from modpack_sync import paths

logger = logging.getLogger(__name__)

LABEL = "com.modpack-sync"
TASK_NAME = "modpack-sync"
SYSTEMD_NAME = "modpack-sync.service"
CREATE_NO_WINDOW = 0x08000000

REPO_ROOT = Path(__file__).resolve().parent.parent


def pythonw_for(python: str) -> str:
    """Windows: C:\\...\\python.exe -> C:\\...\\pythonw.exe (no console window). Other names unchanged."""
    directory, name = ntpath.split(python)
    if name.lower() == "python.exe":
        return ntpath.join(directory, "pythonw.exe")
    return python


def render_launchd_plist(python: str, repo_root: str | Path, log_path: str | Path) -> str:
    plist = {
        "Label": LABEL,
        "ProgramArguments": [str(python), "-m", "modpack_sync", "run"],
        "WorkingDirectory": str(repo_root),
        "EnvironmentVariables": {"PYTHONPATH": str(repo_root)},
        "RunAtLoad": True,
        "KeepAlive": True,
        "StandardOutPath": str(log_path),
        "StandardErrorPath": str(log_path),
    }
    return plistlib.dumps(plist, fmt=plistlib.FMT_XML, sort_keys=True).decode("utf-8")


def _systemd_quote(value: str) -> str:
    """Quote one systemd word: double quotes and backslashes escaped, '%' doubled (specifiers)."""
    escaped = value.replace("\\", "\\\\").replace('"', '\\"').replace("%", "%%")
    return f'"{escaped}"'


def render_systemd_unit(python: str, repo_root: str | Path) -> str:
    repo = str(repo_root)
    return "\n".join(
        [
            "[Unit]",
            "Description=modpack-sync: share modpacks between PCs",
            "After=network-online.target",
            "",
            "[Service]",
            "Type=simple",
            f"WorkingDirectory={repo.replace('%', '%%')}",
            f"Environment={_systemd_quote('PYTHONPATH=' + repo)}",
            f"ExecStart={_systemd_quote(str(python))} -m modpack_sync run",
            "Restart=on-failure",
            "RestartSec=30",
            "",
            "[Install]",
            "WantedBy=default.target",
            "",
        ]
    )


def _tr_command(pythonw: str, repo_root: str | Path) -> str:
    """Command line for the scheduled task.

    schtasks has no 'start in' option, so the -c stub does what `-m modpack_sync run` would do
    from the repo root: chdir there, put it on sys.path, then run the same entry point.
    """
    repo = repr(str(repo_root))
    code = (
        f"import os,sys; os.chdir({repo}); sys.path.insert(0,{repo}); "
        "from modpack_sync.__main__ import main; sys.exit(main(['run']))"
    )
    return subprocess.list2cmdline([pythonw, "-c", code])


def render_schtasks_args(pythonw: str, repo_root: str | Path) -> list[str]:
    """argv for `schtasks /Create`. subprocess quotes each element, so /TR gets the command line intact."""
    return [
        "schtasks",
        "/Create",
        "/TN",
        TASK_NAME,
        "/SC",
        "ONLOGON",
        "/RL",
        "LIMITED",
        "/F",
        "/TR",
        _tr_command(pythonw, repo_root),
    ]


def _run(args: list[str], check: bool = True) -> subprocess.CompletedProcess:
    kwargs = {}
    if sys.platform == "win32":
        kwargs["creationflags"] = CREATE_NO_WINDOW
    logger.debug("running %s", args)
    return subprocess.run(args, check=check, capture_output=True, text=True, **kwargs)


def install_service() -> str:
    """Write and start the auto-start entry. Returns a description of what was set up."""
    python = sys.executable
    repo = REPO_ROOT
    if sys.platform == "darwin":
        log_path = paths.data_dir() / "launchd.log"
        plist_path = Path.home() / "Library" / "LaunchAgents" / f"{LABEL}.plist"
        plist_path.parent.mkdir(parents=True, exist_ok=True)
        plist_path.write_text(render_launchd_plist(python, repo, log_path), encoding="utf-8")
        uid = os.getuid()
        _run(["launchctl", "bootout", f"gui/{uid}/{LABEL}"], check=False)  # not loaded yet is fine
        _run(["launchctl", "bootstrap", f"gui/{uid}", str(plist_path)])
        return f"LaunchAgent {plist_path}"
    if sys.platform == "win32":
        pythonw = pythonw_for(python)
        if not Path(pythonw).exists():
            raise RuntimeError(f"{pythonw} not found; install Python with pythonw.exe or run from a venv that has it")
        _run(render_schtasks_args(pythonw, repo))
        _run(["schtasks", "/Run", "/TN", TASK_NAME])
        return f"scheduled task {TASK_NAME}"
    unit_path = Path.home() / ".config" / "systemd" / "user" / SYSTEMD_NAME
    unit_path.parent.mkdir(parents=True, exist_ok=True)
    unit_path.write_text(render_systemd_unit(python, repo), encoding="utf-8")
    _run(["systemctl", "--user", "daemon-reload"])
    _run(["systemctl", "--user", "enable", "--now", SYSTEMD_NAME])
    return f"systemd user unit {unit_path}"


def uninstall_service() -> str:
    """Stop and remove the auto-start entry. Returns a description of what was removed."""
    if sys.platform == "darwin":
        uid = os.getuid()
        _run(["launchctl", "bootout", f"gui/{uid}/{LABEL}"], check=False)
        plist_path = Path.home() / "Library" / "LaunchAgents" / f"{LABEL}.plist"
        plist_path.unlink(missing_ok=True)
        return f"LaunchAgent {plist_path}"
    if sys.platform == "win32":
        _run(["schtasks", "/End", "/TN", TASK_NAME], check=False)
        _run(["schtasks", "/Delete", "/TN", TASK_NAME, "/F"], check=False)
        return f"scheduled task {TASK_NAME}"
    _run(["systemctl", "--user", "disable", "--now", SYSTEMD_NAME], check=False)
    unit_path = Path.home() / ".config" / "systemd" / "user" / SYSTEMD_NAME
    unit_path.unlink(missing_ok=True)
    _run(["systemctl", "--user", "daemon-reload"], check=False)
    return f"systemd user unit {unit_path}"
