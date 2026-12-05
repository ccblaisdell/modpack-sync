"""Tests for modpack_sync.procs. subprocess.run is mocked; no real processes are listed."""

import subprocess
import sys
import unittest
from pathlib import Path
from unittest import mock

from modpack_sync import procs


def _completed(stdout: str = "", returncode: int = 0, stderr: str = "") -> subprocess.CompletedProcess:
    return subprocess.CompletedProcess(args=[], returncode=returncode, stdout=stdout, stderr=stderr)


class RunningCommandLinesTests(unittest.TestCase):
    def test_posix_uses_ps_and_returns_nonblank_lines(self) -> None:
        out = "/usr/bin/java -jar x.jar\n\n/bin/zsh\n"
        with mock.patch.object(sys, "platform", "darwin"), mock.patch.object(
            subprocess, "run", return_value=_completed(out)
        ) as run:
            lines = procs.running_command_lines()
        self.assertEqual(lines, ["/usr/bin/java -jar x.jar", "/bin/zsh"])
        self.assertEqual(run.call_args.args[0], ["ps", "-axww", "-o", "command="])

    def test_windows_uses_powershell(self) -> None:
        with mock.patch.object(sys, "platform", "win32"), mock.patch.object(
            subprocess, "run", return_value=_completed("C:\\javaw.exe\n")
        ) as run:
            lines = procs.running_command_lines()
        self.assertEqual(lines, ["C:\\javaw.exe"])
        cmd = run.call_args.args[0]
        self.assertEqual(cmd[0], "powershell")
        self.assertIn("Win32_Process", cmd[-1])

    def test_returns_empty_when_subprocess_raises(self) -> None:
        for exc in (
            OSError("no ps"),
            subprocess.CalledProcessError(1, "ps"),
            subprocess.TimeoutExpired("ps", 1),
        ):
            with self.subTest(exc=type(exc).__name__), mock.patch.object(
                subprocess, "run", side_effect=exc
            ):
                with self.assertLogs("modpack_sync.procs", level="WARNING"):
                    self.assertEqual(procs.running_command_lines(), [])

    def test_returns_empty_on_nonzero_exit(self) -> None:
        with mock.patch.object(subprocess, "run", return_value=_completed("junk", 1, "boom")):
            with self.assertLogs("modpack_sync.procs", level="WARNING"):
                self.assertEqual(procs.running_command_lines(), [])


class IsPathInUseTests(unittest.TestCase):
    POSIX_CMDS = [
        "/usr/bin/zsh",
        "/Library/Java/JavaVirtualMachines/temurin/bin/java -Xmx4G -jar /Users/sam/Library/Application Support/PrismLauncher/instances/msync-fresh-smooth/minecraft/server.jar",
        "/usr/bin/python3 -m http.server",
    ]

    def test_posix_match(self) -> None:
        path = Path("/Users/sam/Library/Application Support/PrismLauncher/instances/msync-fresh-smooth")
        self.assertTrue(procs.is_path_in_use(path, self.POSIX_CMDS))

    def test_posix_no_match(self) -> None:
        path = Path("/Users/sam/Library/Application Support/PrismLauncher/instances/other")
        self.assertFalse(procs.is_path_in_use(path, self.POSIX_CMDS))

    def test_posix_is_case_sensitive(self) -> None:
        path = Path("/users/sam/library/application support/prismlauncher/instances/msync-fresh-smooth")
        with mock.patch.object(sys, "platform", "darwin"):
            self.assertFalse(procs.is_path_in_use(path, self.POSIX_CMDS))

    def test_posix_respects_path_boundary(self) -> None:
        cmds = ["java -jar /a/instances/msync-pack-2/minecraft/x.jar"]
        self.assertFalse(procs.is_path_in_use(Path("/a/instances/msync-pack"), cmds))
        self.assertTrue(procs.is_path_in_use(Path("/a/instances/msync-pack-2"), cmds))

    def test_match_at_end_of_line(self) -> None:
        self.assertTrue(procs.is_path_in_use(Path("/a/inst"), ["--gameDir /a/inst"]))

    def test_windows_style_path_case_insensitive(self) -> None:
        path = Path("C:/Users/Sam/AppData/Roaming/PrismLauncher/instances/msync-fresh-smooth")
        cmds = [
            "C:\\Program Files\\Java\\javaw.exe -Djava.library.path=x "
            "-Dminecraft.home=C:\\Users\\sam\\AppData\\Roaming\\PrismLauncher\\INSTANCES\\MSYNC-FRESH-SMOOTH\\.minecraft",
        ]
        with mock.patch.object(sys, "platform", "win32"):
            self.assertTrue(procs.is_path_in_use(path, cmds))

    def test_backslashes_in_cmdline_are_normalised_on_posix(self) -> None:
        # Case stays significant off Windows, but separators are still normalised to "/".
        path = Path("C:/Users/Sam/ModpackSync")
        with mock.patch.object(sys, "platform", "darwin"):
            self.assertTrue(procs.is_path_in_use(path, ["C:\\Users\\Sam\\ModpackSync\\x.exe"]))
            self.assertFalse(procs.is_path_in_use(path, ["C:\\users\\sam\\modpacksync\\x.exe"]))

    def test_windows_no_match(self) -> None:
        path = Path("C:/Users/Sam/AppData/Roaming/PrismLauncher/instances/msync-other")
        cmds = ["C:\\javaw.exe -Dx=C:\\Users\\sam\\AppData\\Roaming\\PrismLauncher\\instances\\msync-fresh-smooth"]
        with mock.patch.object(sys, "platform", "win32"):
            self.assertFalse(procs.is_path_in_use(path, cmds))

    def test_windows_backslash_path_matches_forward_slash_cmdline(self) -> None:
        path = Path("C:/Users/Sam/ModpackSync/packs")
        with mock.patch.object(sys, "platform", "win32"):
            self.assertTrue(procs.is_path_in_use(path, ["C:/Users/Sam/ModpackSync/packs/a.exe"]))

    def test_empty_cmdlines(self) -> None:
        self.assertFalse(procs.is_path_in_use(Path("/a/b"), []))

    def test_uses_running_command_lines_when_not_given(self) -> None:
        with mock.patch.object(procs, "running_command_lines", return_value=["java /a/b/c"]) as rcl:
            self.assertTrue(procs.is_path_in_use(Path("/a/b")))
        rcl.assert_called_once_with()

    def test_failed_listing_means_not_in_use(self) -> None:
        with mock.patch.object(subprocess, "run", side_effect=OSError("no ps")):
            with self.assertLogs("modpack_sync.procs", level="WARNING"):
                self.assertFalse(procs.is_path_in_use(Path("/a/b")))


if __name__ == "__main__":
    unittest.main()
