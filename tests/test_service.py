"""Tests for the pure render functions in modpack_sync.service (no launchctl/systemctl/schtasks calls)."""

from __future__ import annotations

import plistlib
import unittest

from modpack_sync import service

WIN_PY = r"C:\Program Files\Python313\python.exe"
WIN_PYW = r"C:\Program Files\Python313\pythonw.exe"
WIN_REPO = r"C:\Users\Kid Name\dev\modpack-sync"
MAC_PY = "/Library/Frameworks/Python.framework/Versions/3.13/bin/python3"
MAC_REPO = "/Users/parent/dev/modpack sync"
LOG = "/Users/parent/Library/Application Support/modpack-sync/launchd.log"


class PythonwSwapTests(unittest.TestCase):
    def test_swaps_python_exe_for_pythonw_in_same_dir(self) -> None:
        self.assertEqual(service.pythonw_for(WIN_PY), WIN_PYW)

    def test_case_insensitive(self) -> None:
        self.assertEqual(service.pythonw_for(r"C:\Py\PYTHON.EXE"), r"C:\Py\pythonw.exe")

    def test_venv_scripts_dir(self) -> None:
        self.assertEqual(
            service.pythonw_for(r"C:\dev\venv\Scripts\python.exe"), r"C:\dev\venv\Scripts\pythonw.exe"
        )

    def test_other_names_unchanged(self) -> None:
        self.assertEqual(service.pythonw_for("/usr/bin/python3"), "/usr/bin/python3")
        self.assertEqual(service.pythonw_for(r"C:\Py\py.exe"), r"C:\Py\py.exe")


class LaunchdTests(unittest.TestCase):
    def test_plist_is_valid_and_runs_module(self) -> None:
        text = service.render_launchd_plist(MAC_PY, MAC_REPO, LOG)
        d = plistlib.loads(text.encode("utf-8"))

        self.assertEqual(d["Label"], "com.modpack-sync")
        self.assertEqual(d["ProgramArguments"], [MAC_PY, "-m", "modpack_sync", "run"])
        self.assertEqual(d["WorkingDirectory"], MAC_REPO)
        self.assertEqual(d["EnvironmentVariables"]["PYTHONPATH"], MAC_REPO)
        self.assertTrue(d["RunAtLoad"])
        self.assertEqual(d["StandardOutPath"], LOG)
        self.assertEqual(d["StandardErrorPath"], LOG)

    def test_special_characters_are_escaped(self) -> None:
        text = service.render_launchd_plist(MAC_PY, "/tmp/a & <b>", LOG)
        d = plistlib.loads(text.encode("utf-8"))
        self.assertEqual(d["WorkingDirectory"], "/tmp/a & <b>")


class SystemdTests(unittest.TestCase):
    def test_unit_runs_module_from_repo(self) -> None:
        unit = service.render_systemd_unit("/usr/bin/python3", "/home/kid/modpack-sync")
        self.assertIn("WorkingDirectory=/home/kid/modpack-sync\n", unit)
        self.assertIn('Environment="PYTHONPATH=/home/kid/modpack-sync"\n', unit)
        self.assertIn('ExecStart="/usr/bin/python3" -m modpack_sync run\n', unit)
        self.assertIn("WantedBy=default.target", unit)

    def test_paths_with_spaces_are_quoted(self) -> None:
        unit = service.render_systemd_unit("/opt/my python/bin/python3", "/home/kid/modpack sync")
        exec_line = next(line for line in unit.splitlines() if line.startswith("ExecStart="))
        self.assertEqual(exec_line, 'ExecStart="/opt/my python/bin/python3" -m modpack_sync run')
        self.assertIn('Environment="PYTHONPATH=/home/kid/modpack sync"', unit)

    def test_percent_and_quotes_escaped_for_systemd(self) -> None:
        unit = service.render_systemd_unit('/x/py"%i', "/home/a%b")
        self.assertIn('ExecStart="/x/py\\"%%i" -m modpack_sync run', unit)
        self.assertIn("WorkingDirectory=/home/a%%b", unit)


class SchtasksTests(unittest.TestCase):
    def setUp(self) -> None:
        self.args = service.render_schtasks_args(WIN_PYW, WIN_REPO)

    def test_flags(self) -> None:
        self.assertEqual(self.args[:2], ["schtasks", "/Create"])
        self.assertEqual(self.args[self.args.index("/TN") + 1], "modpack-sync")
        self.assertEqual(self.args[self.args.index("/SC") + 1], "ONLOGON")
        self.assertEqual(self.args[self.args.index("/RL") + 1], "LIMITED")
        self.assertIn("/F", self.args)

    def test_task_command_uses_pythonw_and_quotes_paths_with_spaces(self) -> None:
        tr = self.args[self.args.index("/TR") + 1]
        # Windows splits the command line like this; the first token must be the quoted pythonw path.
        self.assertTrue(tr.startswith('"' + WIN_PYW + '" '), tr)
        self.assertNotIn("python.exe", tr)
        self.assertIn("-c", tr)
        self.assertIn("modpack_sync.__main__", tr)
        self.assertIn("main(['run'])", tr)

    def test_task_command_points_at_repo(self) -> None:
        tr = self.args[self.args.index("/TR") + 1]
        # The stub chdirs to and imports from the repo; the repo path appears as a Python string literal.
        self.assertIn(repr(WIN_REPO), tr)


if __name__ == "__main__":
    unittest.main()
