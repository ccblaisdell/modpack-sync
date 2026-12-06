"""Tests for modpack_sync.config. Everything runs under a temp dir; home is patched."""

import os
import socket
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from modpack_sync import paths
from modpack_sync.config import Config, load_config, write_default_config


class ConfigTestCase(unittest.TestCase):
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

        home_patch = mock.patch.object(Path, "home", return_value=self.home)
        home_patch.start()
        self.addCleanup(home_patch.stop)

        data_patch = mock.patch.object(paths, "data_dir", return_value=self.data)
        data_patch.start()
        self.addCleanup(data_patch.stop)

        host_patch = mock.patch.object(socket, "gethostname", return_value="Den-PC")
        host_patch.start()
        self.addCleanup(host_patch.stop)

    def write(self, name: str, text: str) -> Path:
        path = self.root / name
        path.write_text(text, encoding="utf-8")
        return path


class LoadConfigTests(ConfigTestCase):
    def test_missing_file_gives_defaults(self) -> None:
        cfg = load_config(self.root / "nope.toml")
        self.assertIsInstance(cfg, Config)
        self.assertEqual(cfg.sync_dir, self.home / "ModpackSync")
        self.assertEqual(cfg.host, "den-pc")
        self.assertEqual(cfg.poll_seconds, 60)
        self.assertFalse(cfg.install_own_packs)
        self.assertIsNone(cfg.modrinth_dirs)
        self.assertIsNone(cfg.curseforge_instances_dirs)
        self.assertIsNone(cfg.prism_dirs)
        self.assertEqual(cfg.data_dir, self.data)

    def test_default_path_is_data_dir_config(self) -> None:
        self.data.mkdir()
        (self.data / "config.toml").write_text("poll_seconds = 30\n", encoding="utf-8")
        self.assertEqual(load_config().poll_seconds, 30)

    def test_full_file_is_parsed(self) -> None:
        path = self.write(
            "config.toml",
            'sync_dir = "~/Sync"\n'
            'host = "sam"\n'
            "poll_seconds = 15\n"
            "install_own_packs = true\n"
            'modrinth_dir = "~/mr"\n'
            'curseforge_instances_dir = ["/a/cf", "~/cf2"]\n'
            'prism_dir = "/p/prism"\n',
        )
        cfg = load_config(path)
        self.assertEqual(cfg.sync_dir, self.home / "Sync")
        self.assertEqual(cfg.host, "sam")
        self.assertEqual(cfg.poll_seconds, 15)
        self.assertTrue(cfg.install_own_packs)
        self.assertEqual(cfg.modrinth_dirs, [self.home / "mr"])
        self.assertEqual(cfg.curseforge_instances_dirs, [Path("/a/cf"), self.home / "cf2"])
        self.assertEqual(cfg.prism_dirs, [Path("/p/prism")])

    def test_byte_order_mark_is_accepted(self) -> None:
        # Windows PowerShell 5.1 / Notepad write UTF-8 with a BOM.
        cfg = load_config(self.write("bom.toml", "﻿host = 'colby'\npoll_seconds = 30\n"))
        self.assertEqual(cfg.host, "colby")
        self.assertEqual(cfg.poll_seconds, 30)

    def test_empty_file_gives_defaults(self) -> None:
        cfg = load_config(self.write("empty.toml", ""))
        self.assertEqual(cfg.poll_seconds, 60)
        self.assertEqual(cfg.host, "den-pc")

    def test_stub_and_disk_keys_default_and_parse(self) -> None:
        cfg = load_config(self.root / "nope.toml")
        self.assertEqual(cfg.install_max_age_days, 30)
        self.assertEqual(cfg.min_free_gb, 15)
        cfg = load_config(self.write("keys.toml", "install_max_age_days = 0\nmin_free_gb = 40\n"))
        self.assertEqual(cfg.install_max_age_days, 0)  # 0 = no age limit
        self.assertEqual(cfg.min_free_gb, 40)

    def test_negative_or_non_whole_stub_and_disk_keys_raise(self) -> None:
        cases = {
            "age_negative": "install_max_age_days = -1\n",
            "age_float": "install_max_age_days = 2.5\n",
            "age_string": 'install_max_age_days = "30"\n',
            "age_bool": "install_max_age_days = true\n",
            "gb_negative": "min_free_gb = -5\n",
            "gb_float": "min_free_gb = 1.5\n",
            "gb_bool": "min_free_gb = false\n",
        }
        for name, text in cases.items():
            with self.subTest(name), self.assertRaises(ValueError):
                load_config(self.write(f"{name}.toml", text))

    def test_invalid_values_raise(self) -> None:
        cases = {
            "poll": 'poll_seconds = "fast"\n',
            "zero": "poll_seconds = 0\n",
            "bool_as_int": "poll_seconds = true\n",
            "own": 'install_own_packs = "yes"\n',
            "dir": "modrinth_dir = 5\n",
            "dir_list": 'prism_dir = ["ok", 3]\n',
            "toml": "poll_seconds = \n",
            "host": 'host = ""\n',
        }
        for name, text in cases.items():
            with self.subTest(name), self.assertRaises(ValueError):
                load_config(self.write(f"{name}.toml", text))


class WriteDefaultConfigTests(ConfigTestCase):
    def test_writes_template_that_loads_with_defaults(self) -> None:
        path = self.root / "sub" / "config.toml"
        result = write_default_config(path)
        self.assertEqual(result, path)
        self.assertTrue(path.is_file())
        self.assertIn("# poll_seconds = 60", path.read_text(encoding="utf-8"))
        cfg = load_config(path)
        self.assertEqual(cfg.poll_seconds, 60)
        self.assertIsNone(cfg.modrinth_dirs)

    def test_never_overwrites_existing_file(self) -> None:
        path = self.write("config.toml", "poll_seconds = 5\n")
        returned = write_default_config(path)
        self.assertEqual(returned, path)
        self.assertEqual(path.read_text(encoding="utf-8"), "poll_seconds = 5\n")

    def test_default_path_uses_data_dir(self) -> None:
        result = write_default_config()
        self.assertEqual(result, self.data / "config.toml")
        self.assertTrue(result.is_file())


if __name__ == "__main__":
    unittest.main()
