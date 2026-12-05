"""Tests for modpack_sync.paths. Home, env and sys.platform are patched; temp dirs only."""

import os
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from modpack_sync import paths
from modpack_sync.config import Config


class PathsTestCase(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.home = self.root / "home"
        self.home.mkdir()
        self.data = self.root / "data"

        env = mock.patch.dict(
            os.environ, {"HOME": str(self.home), "USERPROFILE": str(self.home)}
        )
        env.start()
        self.addCleanup(env.stop)
        for var in ("APPDATA", "LOCALAPPDATA", "XDG_DATA_HOME"):
            os.environ.pop(var, None)

        home_patch = mock.patch.object(Path, "home", return_value=self.home)
        home_patch.start()
        self.addCleanup(home_patch.stop)

    def platform(self, value: str):
        patcher = mock.patch.object(sys, "platform", value)
        patcher.start()
        self.addCleanup(patcher.stop)

    def cfg(self, **kwargs) -> Config:
        return Config(sync_dir=self.root, host="h", data_dir=self.data, **kwargs)

    def mkdirs(self, *rel: str) -> list[Path]:
        out = []
        for r in rel:
            p = self.home / r
            p.mkdir(parents=True, exist_ok=True)
            out.append(p)
        return out


class DataDirTests(PathsTestCase):
    def test_darwin(self) -> None:
        self.platform("darwin")
        d = paths.data_dir()
        self.assertEqual(d, self.home / "Library" / "Application Support" / "modpack-sync")
        self.assertTrue(d.is_dir())

    def test_windows_uses_localappdata(self) -> None:
        self.platform("win32")
        local = self.root / "Local"
        with mock.patch.dict(os.environ, {"LOCALAPPDATA": str(local)}):
            self.assertEqual(paths.data_dir(), local / "modpack-sync")

    def test_windows_fallback_without_localappdata(self) -> None:
        self.platform("win32")
        self.assertEqual(
            paths.data_dir(), self.home / "AppData" / "Local" / "modpack-sync"
        )

    def test_linux_default(self) -> None:
        self.platform("linux")
        self.assertEqual(paths.data_dir(), self.home / ".local" / "share" / "modpack-sync")

    def test_linux_honours_absolute_xdg_data_home(self) -> None:
        self.platform("linux")
        xdg = self.root / "xdg"
        with mock.patch.dict(os.environ, {"XDG_DATA_HOME": str(xdg)}):
            self.assertEqual(paths.data_dir(), xdg / "modpack-sync")

    def test_linux_ignores_relative_xdg_data_home(self) -> None:
        self.platform("linux")
        with mock.patch.dict(os.environ, {"XDG_DATA_HOME": "relative/dir"}):
            self.assertEqual(paths.data_dir(), self.home / ".local" / "share" / "modpack-sync")

    def test_cache_dir_is_under_data_dir(self) -> None:
        self.assertEqual(paths.cache_dir(), paths.data_dir() / "cache")


class ModrinthTests(PathsTestCase):
    def test_darwin_auto_detect(self) -> None:
        self.platform("darwin")
        self.assertEqual(paths.modrinth_dirs(self.cfg()), [])
        (mr,) = self.mkdirs("Library/Application Support/ModrinthApp")
        self.assertEqual(paths.modrinth_dirs(self.cfg()), [mr])

    def test_linux_native_and_flatpak(self) -> None:
        self.platform("linux")
        native, flatpak = self.mkdirs(
            ".local/share/ModrinthApp",
            ".var/app/com.modrinth.ModrinthApp/data/ModrinthApp",
        )
        self.assertEqual(paths.modrinth_dirs(self.cfg()), [native, flatpak])

    def test_windows_uses_appdata(self) -> None:
        self.platform("win32")
        appdata = self.root / "Roaming"
        (mr,) = [appdata / "ModrinthApp"]
        mr.mkdir(parents=True)
        with mock.patch.dict(os.environ, {"APPDATA": str(appdata)}):
            self.assertEqual(paths.modrinth_dirs(self.cfg()), [mr])

    def test_config_override_filters_missing(self) -> None:
        self.platform("linux")
        (exists,) = [self.root / "exists"]
        exists.mkdir()
        cfg = self.cfg(modrinth_dirs=[exists, self.root / "missing"])
        self.assertEqual(paths.modrinth_dirs(cfg), [exists])


class CurseForgeTests(PathsTestCase):
    def test_linux_flatpak_uses_documents(self) -> None:
        self.platform("linux")
        (inst,) = self.mkdirs("Documents/curseforge/minecraft/Instances")
        self.assertEqual(paths.curseforge_instances_dirs(self.cfg()), [inst])

    def test_darwin(self) -> None:
        self.platform("darwin")
        (inst,) = self.mkdirs("Documents/curseforge/minecraft/Instances")
        self.assertEqual(paths.curseforge_instances_dirs(self.cfg()), [inst])

    def test_windows_uses_userprofile(self) -> None:
        self.platform("win32")
        profile = self.root / "profile"
        inst = profile / "curseforge" / "minecraft" / "Instances"
        inst.mkdir(parents=True)
        with mock.patch.dict(os.environ, {"USERPROFILE": str(profile)}):
            self.assertEqual(paths.curseforge_instances_dirs(self.cfg()), [inst])

    def test_config_override(self) -> None:
        self.platform("linux")
        (inst,) = [self.root / "cf"]
        inst.mkdir()
        self.assertEqual(
            paths.curseforge_instances_dirs(self.cfg(curseforge_instances_dirs=[inst])),
            [inst],
        )


class PrismDirsTests(PathsTestCase):
    def test_darwin(self) -> None:
        self.platform("darwin")
        self.assertEqual(paths.prism_dirs(self.cfg()), [])
        (prism,) = self.mkdirs("Library/Application Support/PrismLauncher")
        self.assertEqual(paths.prism_dirs(self.cfg()), [prism])

    def test_linux_native_and_flatpak(self) -> None:
        self.platform("linux")
        native, flatpak = self.mkdirs(
            ".local/share/PrismLauncher",
            ".var/app/org.prismlauncher.PrismLauncher/data/PrismLauncher",
        )
        self.assertEqual(paths.prism_dirs(self.cfg()), [native, flatpak])

    def test_config_override(self) -> None:
        self.platform("linux")
        (p,) = [self.root / "prism"]
        p.mkdir()
        missing = self.root / "new" / "PrismLauncher"
        # Configured dirs are created when missing (fresh Prism install, never opened).
        self.assertEqual(paths.prism_dirs(self.cfg(prism_dirs=[p, missing])), [p, missing])
        self.assertTrue(missing.is_dir())

    def test_autodetect_does_not_create(self) -> None:
        self.platform("linux")
        self.assertEqual(paths.prism_dirs(self.cfg()), [])
        self.assertFalse((self.home / ".local/share/PrismLauncher").exists())


class PrismInstancesDirTests(PathsTestCase):
    def setUp(self) -> None:
        super().setUp()
        self.prism = self.root / "prism"
        self.prism.mkdir()

    def write_cfg(self, text: str) -> None:
        (self.prism / "prismlauncher.cfg").write_text(text, encoding="utf-8")

    def test_default_when_no_cfg(self) -> None:
        self.assertEqual(paths.prism_instances_dir(self.prism), self.prism / "instances")

    def test_general_section_relative(self) -> None:
        self.write_cfg("[General]\nConfigVersion=1.2\nInstanceDir=MyInstances\n")
        self.assertEqual(paths.prism_instances_dir(self.prism), self.prism / "MyInstances")

    def test_top_level_key_before_any_section(self) -> None:
        self.write_cfg("InstanceDir = custom\n[General]\nConfigVersion=1.2\n")
        self.assertEqual(paths.prism_instances_dir(self.prism), self.prism / "custom")

    def test_absolute_path(self) -> None:
        target = self.root / "elsewhere"
        self.write_cfg(f"[General]\nInstanceDir={target}\n")
        self.assertEqual(paths.prism_instances_dir(self.prism), target)

    def test_key_in_other_section_is_ignored(self) -> None:
        self.write_cfg("[Other]\nInstanceDir=wrong\n[General]\nConfigVersion=1.2\n")
        self.assertEqual(paths.prism_instances_dir(self.prism), self.prism / "instances")

    def test_empty_value_uses_default(self) -> None:
        self.write_cfg("[General]\nInstanceDir=\n")
        self.assertEqual(paths.prism_instances_dir(self.prism), self.prism / "instances")


if __name__ == "__main__":
    unittest.main()
