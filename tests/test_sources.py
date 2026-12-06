"""Tests for modpack_sync.sources (common, modrinth_app, curseforge_app). No network."""

from __future__ import annotations

import hashlib
import json
import os
import sqlite3
import tempfile
import unittest
from pathlib import Path

from modpack_sync.model import KnownFile, Loader, make_pack_id
from modpack_sync.sources import common, curseforge_app, modrinth_app


class FakeHashes:
    """Stand-in for modpack_sync.hashcache.HashCache: plain sha1 of the file."""

    def sha1(self, path: Path) -> str:
        return hashlib.sha1(Path(path).read_bytes()).hexdigest()


def write(path: Path, data: bytes | str = b"x") -> Path:
    path.parent.mkdir(parents=True, exist_ok=True)
    if isinstance(data, str):
        path.write_text(data, encoding="utf-8")
    else:
        path.write_bytes(data)
    return path


class TempDirCase(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.root = Path(self._tmp.name)

    def tearDown(self) -> None:
        self._tmp.cleanup()


class CommonTests(TempDirCase):
    def test_exclusions(self) -> None:
        g = self.root / "game"
        # kept
        write(g / "mods/sodium.jar")
        write(g / "mods/Sub/extra.zip")
        write(g / "config/sodium.json")
        write(g / "config/logs/keep.cfg")  # nested "logs" is not excluded
        write(g / "config/options.txt")  # options.txt only excluded at top level
        write(g / "resourcepacks/pack.zip")
        # excluded: directories (first component, case-insensitive)
        write(g / "saves/world/level.dat")
        write(g / "Saves/other/level.dat")
        write(g / "logs/latest.txt")
        write(g / "crash-reports/c.txt")
        write(g / "screenshots/s.png")
        write(g / "cache/x.bin")
        write(g / "local/y.txt")
        write(g / ".mixin.out/z.txt")
        write(g / ".bobby/192.168.1.2_123/chunk.bin")
        write(g / "essential/microsoft_accounts.json")
        write(g / "journeymap/data/mp/map.png")
        # excluded: cache dirs at any depth, private/junk files anywhere
        write(g / "pfm/cache/a.bin")
        write(g / "config/fancymenu/.cache/b.bin")
        write(g / "mods/.connector/c.jar")
        write(g / "config/x.toml.bak")
        write(g / ".sl_password")
        # excluded: top-level files (case-insensitive)
        write(g / "options.txt")
        write(g / "OPTIONS.TXT")
        write(g / "servers.dat")
        write(g / "minecraftinstance.json")
        write(g / "profile.json")
        write(g / "instance.cfg")
        write(g / "mmc-pack.json")
        # excluded: anywhere
        write(g / "mods/debug.log")
        write(g / "config/deep/app.LOG")
        write(g / ".DS_Store")
        write(g / "mods/.DS_Store")
        write(g / "config/Thumbs.db")
        write(g / "config/desktop.ini")

        got = [rel for rel, _ in common.iter_game_files(g)]
        self.assertEqual(
            got,
            [
                "config/logs/keep.cfg",
                "config/options.txt",
                "config/sodium.json",
                "mods/Sub/extra.zip",
                "mods/sodium.jar",
                "resourcepacks/pack.zip",
            ],
        )

    @unittest.skipUnless(hasattr(os, "symlink"), "symlinks unsupported")
    def test_symlinks_skipped(self) -> None:
        g = self.root / "game"
        real = write(self.root / "outside.jar")
        write(g / "mods/real.jar")
        try:
            os.symlink(real, g / "mods/link.jar")
            os.symlink(self.root, g / "linkdir", target_is_directory=True)
        except (OSError, NotImplementedError):
            self.skipTest("cannot create symlinks here")
        self.assertEqual([rel for rel, _ in common.iter_game_files(g)], ["mods/real.jar"])

    def test_newest_mtime(self) -> None:
        g = self.root / "game"
        self.assertEqual(common.newest_mtime(g), 0.0)
        g.mkdir()
        a = write(g / "mods/a.jar")
        b = write(g / "config/b.json")
        write(g / "saves/s.dat")  # excluded: must not influence the result
        os.utime(a, (1_000_000, 1_000_000))
        os.utime(b, (2_000_000, 2_000_000))
        os.utime(g / "saves/s.dat", (9_000_000, 9_000_000))
        self.assertEqual(common.newest_mtime(g), 2_000_000.0)

    def test_scan_known_file_urls(self) -> None:
        g = self.root / "game"
        good = write(g / "mods/good.jar", b"good bytes")
        mismatch = write(g / "mods/mismatch.jar", b"other bytes")
        unknown_hash = write(g / "mods/nohash.jar", b"nohash bytes")
        write(g / "mods/unlisted.jar", b"unlisted")
        good_sha1 = hashlib.sha1(b"good bytes").hexdigest()

        inst = common.SourceInstance(
            name="Test & Pack",
            host="sam",
            instance_key="test-key",
            launcher="curseforge",
            game_dir=g,
            minecraft="1.20.1",
            loader=Loader("forge", "47.2.0"),
            known_files={
                "good.jar": KnownFile("https://example.invalid/good.jar", good_sha1),
                "mismatch.jar": KnownFile("https://example.invalid/mismatch.jar", "0" * 40),
                "nohash.jar": KnownFile("https://example.invalid/nohash.jar", None),
            },
        )
        pack = common.scan(inst, FakeHashes())

        self.assertEqual(pack.pack_id, make_pack_id("sam", "curseforge", "test-key"))
        self.assertEqual(pack.name, "Test & Pack")
        self.assertEqual(pack.minecraft, "1.20.1")
        self.assertEqual(pack.loader, Loader("forge", "47.2.0"))
        self.assertEqual(pack.launcher, "curseforge")
        by_path = {f.path: f for f in pack.files}
        self.assertEqual(set(by_path), {"mods/good.jar", "mods/mismatch.jar", "mods/nohash.jar", "mods/unlisted.jar"})
        self.assertEqual(by_path["mods/good.jar"].url, "https://example.invalid/good.jar")
        self.assertEqual(by_path["mods/good.jar"].sha1, good_sha1)
        self.assertEqual(by_path["mods/good.jar"].size, len(b"good bytes"))
        self.assertIsNone(by_path["mods/mismatch.jar"].url)
        self.assertEqual(by_path["mods/nohash.jar"].url, "https://example.invalid/nohash.jar")
        self.assertIsNone(by_path["mods/unlisted.jar"].url)
        self.assertEqual(by_path["mods/good.jar"].abs_path, good)
        self.assertEqual(by_path["mods/mismatch.jar"].abs_path, mismatch)
        self.assertEqual(by_path["mods/nohash.jar"].abs_path, unknown_hash)


MODRINTH_SCHEMA = """
CREATE TABLE instances (
    id TEXT NOT NULL PRIMARY KEY,
    path TEXT NOT NULL UNIQUE,
    applied_content_set_id TEXT NULL,
    install_stage TEXT NOT NULL,
    name TEXT NOT NULL
);
CREATE TABLE instance_content_sets (
    id TEXT NOT NULL PRIMARY KEY,
    instance_id TEXT NOT NULL,
    name TEXT NOT NULL,
    source_kind TEXT NOT NULL,
    status TEXT NOT NULL,
    game_version TEXT NOT NULL,
    protocol_version INTEGER NULL,
    loader TEXT NOT NULL,
    loader_version TEXT NULL
);
"""


class ModrinthTests(TempDirCase):
    def setUp(self) -> None:
        super().setUp()
        self.mr = self.root / "ModrinthApp"
        self.profiles = self.mr / "profiles"
        self.profiles.mkdir(parents=True)

    def make_db(self, rows: list[tuple]) -> Path:
        """rows: (instance_id, path, name, install_stage, content_set_or_None) where the
        content set is (game_version, loader, loader_version) or None."""
        db = self.mr / "app.db"
        conn = sqlite3.connect(db)
        conn.executescript(MODRINTH_SCHEMA)
        for inst_id, path, name, stage, cs in rows:
            cs_id = None
            if cs is not None:
                cs_id = f"cs-{inst_id}"
                conn.execute(
                    "INSERT INTO instance_content_sets (id, instance_id, name, source_kind, status,"
                    " game_version, protocol_version, loader, loader_version)"
                    " VALUES (?, ?, ?, 'modrinth', 'ok', ?, NULL, ?, ?)",
                    (cs_id, inst_id, name, cs[0], cs[1], cs[2]),
                )
            conn.execute(
                "INSERT INTO instances (id, path, applied_content_set_id, install_stage, name)"
                " VALUES (?, ?, ?, ?, ?)",
                (inst_id, path, cs_id, stage, name),
            )
        conn.commit()
        conn.close()
        return db

    def test_db_discovery_and_filters(self) -> None:
        for d in ("Fresh & Smooth", "Vanilla Perfected", "Upper", "Bad Loader", "Not Yet", "No Set"):
            (self.profiles / d).mkdir()
        self.make_db(
            [
                ("1", "Fresh & Smooth", "Fresh & Smooth", "installed", ("1.20.1", "forge", "47.4.8")),
                ("2", "Vanilla Perfected", "Vanilla Perfected", "installed", ("1.21.1", "vanilla", None)),
                ("3", "Upper", "Upper Case Loader", "installed", ("1.21.1", "NEOFORGE", "21.1.267")),
                ("4", "Bad Loader", "Bad Loader", "installed", ("1.20.1", "optifine", "1")),
                ("5", "Not Yet", "Not Yet", "installing", ("1.20.1", "fabric", "0.15.7")),
                ("6", "No Set", "No Set", "installed", None),
                ("7", "No Dir", "No Dir", "installed", ("1.20.1", "fabric", "0.15.7")),  # no folder on disk
            ]
        )
        # WAL mode, like the real app.db; the read-only open must still work.
        conn = sqlite3.connect(self.mr / "app.db")
        conn.execute("PRAGMA journal_mode=WAL")
        conn.close()

        insts = {i.name: i for i in modrinth_app.discover(self.mr)}
        self.assertEqual(set(insts), {"Fresh & Smooth", "Vanilla Perfected", "Upper Case Loader"})

        fs = insts["Fresh & Smooth"]
        self.assertEqual(fs.launcher, "modrinth")
        self.assertEqual(fs.game_dir, self.profiles / "Fresh & Smooth")
        self.assertEqual(fs.minecraft, "1.20.1")
        self.assertEqual(fs.loader, Loader("forge", "47.4.8"))
        self.assertEqual(fs.instance_key, "1")
        self.assertEqual(fs.known_files, {})
        fs.host = "sam"
        self.assertEqual(fs.pack_id, make_pack_id("sam", "modrinth", "1"))

        self.assertEqual(insts["Vanilla Perfected"].loader, Loader("vanilla", None))
        self.assertEqual(insts["Upper Case Loader"].loader, Loader("neoforge", "21.1.267"))

    def test_db_still_readable_while_writer_holds_it(self) -> None:
        (self.profiles / "Held").mkdir()
        self.make_db([("1", "Held", "Held", "installed", ("1.20.1", "fabric", "0.15.7"))])
        writer = sqlite3.connect(self.mr / "app.db")
        try:
            writer.execute("BEGIN IMMEDIATE")  # app holds a write transaction
            names = [i.name for i in modrinth_app.discover(self.mr)]
        finally:
            writer.rollback()
            writer.close()
        self.assertEqual(names, ["Held"])

    def test_profile_json_fallback_without_db(self) -> None:
        good = self.profiles / "Legacy Pack"
        good.mkdir()
        write(
            good / "profile.json",
            json.dumps(
                {
                    "metadata": {
                        "name": "Legacy Pack",
                        "game_version": "1.19.2",
                        "loader": "fabric",
                        "loader_version": {"id": "0.14.0", "stable": True},
                    }
                }
            ),
        )
        broken = self.profiles / "Broken"
        broken.mkdir()
        write(broken / "profile.json", "{not json")
        no_meta = self.profiles / "No Meta"
        no_meta.mkdir()
        write(no_meta / "profile.json", json.dumps({"name": "x"}))
        bad_loader = self.profiles / "Odd"
        bad_loader.mkdir()
        write(bad_loader / "profile.json", json.dumps({"metadata": {"game_version": "1.20.1", "loader": "liteloader"}}))
        (self.profiles / "NoJson").mkdir()

        insts = modrinth_app.discover(self.mr)
        self.assertEqual(len(insts), 1)
        inst = insts[0]
        self.assertEqual(inst.name, "Legacy Pack")
        self.assertEqual(inst.game_dir, good)
        self.assertEqual(inst.minecraft, "1.19.2")
        self.assertEqual(inst.loader, Loader("fabric", "0.14.0"))
        self.assertEqual(inst.instance_key, "Legacy Pack")  # no DB: the folder name

    def test_profile_json_fallback_when_tables_missing(self) -> None:
        (self.profiles / "Other").mkdir()
        write(
            self.profiles / "Other" / "profile.json",
            json.dumps({"metadata": {"name": "Other", "game_version": "1.20.1", "loader": "vanilla"}}),
        )
        conn = sqlite3.connect(self.mr / "app.db")
        conn.execute("CREATE TABLE unrelated (x INTEGER)")
        conn.commit()
        conn.close()
        insts = modrinth_app.discover(self.mr)
        self.assertEqual([(i.name, i.loader) for i in insts], [("Other", Loader("vanilla", None))])

    def test_missing_modrinth_dir_is_empty(self) -> None:
        self.assertEqual(modrinth_app.discover(self.root / "nope"), [])


class CurseForgeTests(TempDirCase):
    def setUp(self) -> None:
        super().setUp()
        self.inst_dir = self.root / "Instances"

    def test_parse_base_mod_loader(self) -> None:
        cases = {
            "neoforge-21.1.267": Loader("neoforge", "21.1.267"),
            "forge-47.2.0": Loader("forge", "47.2.0"),
            "fabric-0.15.7-1.20.1": Loader("fabric", "0.15.7"),
            "quilt-0.26.0-1.20.1": Loader("quilt", "0.26.0"),
            None: Loader("vanilla", None),
            "": Loader("vanilla", None),
        }
        for name, expected in cases.items():
            with self.subTest(name=name):
                self.assertEqual(curseforge_app.parse_base_mod_loader(name), expected)
        with self.assertRaises(ValueError):
            curseforge_app.parse_base_mod_loader("liteloader-1.0")

    def test_discover_and_known_files(self) -> None:
        g = self.inst_dir / "Fresh & Smooth"
        sodium = write(g / "mods/sodium.jar", b"sodium bytes")
        write(g / "mods/other.jar", b"other bytes")
        write(g / "mods/nohash.jar", b"nohash")
        write(g / "config/x.json", b"{}")
        write(g / "saves/w/level.dat", b"world")
        write(
            g / "minecraftinstance.json",
            b"\xef\xbb\xbf"  # UTF-8 BOM: CurseForge sometimes writes one
            + json.dumps(
                {
                    "name": "Fresh & Smooth",
                    "gameVersion": "1.20.1",
                    "baseModLoader": {"name": "forge-47.2.0", "minecraftVersion": "1.20.1", "type": 1},
                    "installedAddons": [
                        {
                            "fileNameOnDisk": "sodium.jar",
                            "allowModDistribution": True,
                            "installedFile": {
                                "id": 1,
                                "fileName": "sodium-cf.jar",
                                "fileNameOnDisk": "sodium.jar",
                                "downloadUrl": "https://edge.example.invalid/sodium.jar",
                                "fileLength": 12,
                                "hashes": [{"type": 2, "value": "md5"}, {"type": 1, "value": "AABB"}],
                            },
                        },
                        {
                            "fileNameOnDisk": "other.jar",
                            "allowModDistribution": False,
                            "installedFile": {
                                "fileNameOnDisk": "other.jar",
                                "downloadUrl": "https://edge.example.invalid/other.jar",
                                "hashes": [{"type": 1, "value": "cc"}],
                            },
                        },
                        {
                            "fileNameOnDisk": "nohash.jar",
                            "installedFile": {
                                "fileNameOnDisk": "nohash.jar",
                                "downloadUrl": "https://edge.example.invalid/nohash.jar",
                                "hashes": [],
                            },
                        },
                        {
                            "fileNameOnDisk": "nourl.jar",
                            "installedFile": {"fileNameOnDisk": "nourl.jar", "downloadUrl": None},
                        },
                    ],
                }
            ).encode("utf-8"),
        )
        # Other instances: vanilla, and a broken one that must not hide the others.
        write(
            self.inst_dir / "Vanilla One" / "minecraftinstance.json",
            json.dumps({"name": "Vanilla One", "gameVersion": "1.21.1", "baseModLoader": None}),
        )
        write(self.inst_dir / "Broken" / "minecraftinstance.json", '{"name": "Broken", "gameVer')
        write(self.inst_dir / "NoJson" / "readme.txt", "not an instance")
        write(self.inst_dir / "stray.txt", "a file, not a dir")

        insts = {i.name: i for i in curseforge_app.discover(self.inst_dir)}
        self.assertEqual(set(insts), {"Fresh & Smooth", "Vanilla One"})

        fs = insts["Fresh & Smooth"]
        self.assertEqual(fs.launcher, "curseforge")
        self.assertEqual(fs.game_dir, g)
        self.assertEqual(fs.minecraft, "1.20.1")
        self.assertEqual(fs.loader, Loader("forge", "47.2.0"))
        self.assertEqual(fs.instance_key, "Fresh & Smooth")  # no guid: the folder name
        # other.jar (allowModDistribution false) and nourl.jar (no URL) are dropped;
        # nohash.jar keeps its URL with sha1 None.
        self.assertEqual(
            fs.known_files,
            {
                "sodium.jar": KnownFile("https://edge.example.invalid/sodium.jar", "aabb"),
                "nohash.jar": KnownFile("https://edge.example.invalid/nohash.jar", None),
            },
        )

        vo = insts["Vanilla One"]
        self.assertEqual(vo.loader, Loader("vanilla", None))
        self.assertEqual(vo.known_files, {})

        # Known-file URL end to end: attached only when sha1 matches or is unknown.
        sodium_sha1 = hashlib.sha1(b"sodium bytes").hexdigest()
        fs.known_files = {
            "sodium.jar": KnownFile("https://edge.example.invalid/sodium.jar", sodium_sha1),
            "other.jar": KnownFile("https://edge.example.invalid/other.jar", "0" * 40),
            "nohash.jar": KnownFile("https://edge.example.invalid/nohash.jar", None),
        }
        pack = common.scan(fs, FakeHashes())
        urls = {f.path: f.url for f in pack.files}
        self.assertEqual(urls["mods/sodium.jar"], "https://edge.example.invalid/sodium.jar")
        self.assertIsNone(urls["mods/other.jar"])
        self.assertEqual(urls["mods/nohash.jar"], "https://edge.example.invalid/nohash.jar")
        self.assertIsNone(urls["config/x.json"])
        self.assertNotIn("saves/w/level.dat", urls)
        self.assertEqual(sodium, pack.files[[f.path for f in pack.files].index("mods/sodium.jar")].abs_path)

    def test_broken_instance_does_not_hide_others(self) -> None:
        write(
            self.inst_dir / "A" / "minecraftinstance.json",
            json.dumps({"name": "A", "gameVersion": "1.20.1"}),
        )
        write(
            self.inst_dir / "B" / "minecraftinstance.json",
            json.dumps({"name": "B", "gameVersion": "1.20.1", "baseModLoader": {"name": "liteloader-1"}}),
        )
        write(self.inst_dir / "C" / "minecraftinstance.json", json.dumps({"name": "C"}))  # no MC version
        write(self.inst_dir / "D" / "minecraftinstance.json", json.dumps(["not", "an", "object"]))
        write(
            self.inst_dir / "E" / "minecraftinstance.json",
            json.dumps({"name": "E", "gameVersion": "1.20.1", "baseModLoader": {"name": "quilt-0.26.0-1.20.1"}}),
        )
        names = [i.name for i in curseforge_app.discover(self.inst_dir)]
        self.assertEqual(names, ["A", "E"])

    def test_guid_is_the_instance_key_and_survives_renames(self) -> None:
        write(
            self.inst_dir / "Folder A" / "minecraftinstance.json",
            json.dumps({"name": "Same Name", "gameVersion": "1.20.1", "guid": "guid-1"}),
        )
        write(
            self.inst_dir / "Folder B" / "minecraftinstance.json",
            json.dumps({"name": "Same Name", "gameVersion": "1.20.1", "guid": "guid-2"}),
        )
        insts = {i.game_dir.name: i for i in curseforge_app.discover(self.inst_dir)}
        self.assertEqual(insts["Folder A"].instance_key, "guid-1")
        self.assertEqual(insts["Folder B"].instance_key, "guid-2")

        # Same guid under a new display name: the key is unchanged.
        write(
            self.inst_dir / "Folder A" / "minecraftinstance.json",
            json.dumps({"name": "Renamed", "gameVersion": "1.20.1", "guid": "guid-1"}),
        )
        renamed = {i.game_dir.name: i for i in curseforge_app.discover(self.inst_dir)}
        self.assertEqual(renamed["Folder A"].instance_key, "guid-1")

    def test_missing_instances_dir_is_empty(self) -> None:
        self.assertEqual(curseforge_app.discover(self.root / "nope"), [])


if __name__ == "__main__":
    unittest.main()
