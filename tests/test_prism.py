import hashlib
import tempfile
import unittest
from pathlib import Path

from modpack_sync import prism
from modpack_sync.model import FileEntry, Loader, PackDefinition

NEOFORGE = Loader("neoforge", "21.1.267")


def sha1(data: bytes) -> str:
    return hashlib.sha1(data).hexdigest()


def snapshot(root: Path) -> dict:
    """Every path under root mapped to its bytes (or '<dir>')."""
    out = {}
    if not root.exists():
        return out
    for p in sorted(root.rglob("*")):
        rel = p.relative_to(root).as_posix()
        out[rel] = "<dir>" if p.is_dir() else p.read_bytes()
    return out


class PrismTestCase(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        root = Path(self._tmp.name)
        self.instances = root / "instances"
        self.blobs = root / "blobs"
        self.blobs.mkdir()
        self.fetch_calls = []
        self.fail_with = None
        self.inst = prism.instance_dir(self.instances, "fresh-smooth")
        self.game = self.inst / "minecraft"

    def make_defn(self, files, *, loader=NEOFORGE, name="Fresh & Smooth",
                  revision="20261205T230000Z-sam", minecraft="1.21.1"):
        entries = []
        for path, data in files.items():
            s = sha1(data)
            (self.blobs / s).write_bytes(data)
            entries.append(FileEntry(path, s, len(data), f"https://cdn.example.invalid/{s}"))
        return PackDefinition(
            pack_id="fresh-smooth", name=name, revision=revision,
            origin_host="sam", origin_launcher="modrinth", minecraft=minecraft,
            loader=loader, files=entries,
        )

    def fetch(self, entry):
        self.fetch_calls.append(entry.path)
        if self.fail_with is not None:
            raise self.fail_with
        return self.blobs / entry.sha1

    def install(self, defn):
        prism.install(defn, self.instances, self.fetch)


class FreshInstallTests(PrismTestCase):
    def test_fresh_install(self):
        defn = self.make_defn({"mods/a.jar": b"A", "config/c.json": b"{}"})
        self.install(defn)

        cfg = (self.inst / "instance.cfg").read_text(encoding="utf-8")
        self.assertEqual(
            cfg,
            "[General]\nConfigVersion=1.2\nInstanceType=OneSix\niconKey=default\n"
            "name=Fresh & Smooth\n",
        )

        pack = (self.inst / "mmc-pack.json").read_text(encoding="utf-8")
        self.assertIn('"net.neoforged"', pack)
        self.assertIn('"21.1.267"', pack)
        self.assertIn('"important": true', pack)

        self.assertEqual((self.game / "mods/a.jar").read_bytes(), b"A")
        self.assertEqual((self.game / "config/c.json").read_bytes(), b"{}")

        state = prism._read_state(self.game)
        self.assertEqual(state["pack_id"], "fresh-smooth")
        self.assertEqual(state["revision"], "20261205T230000Z-sam")
        self.assertEqual(state["files"], {"mods/a.jar": sha1(b"A"), "config/c.json": sha1(b"{}")})
        self.assertEqual(prism.installed_revision(self.instances, "fresh-smooth"),
                         "20261205T230000Z-sam")

    def test_mmc_pack_components_per_loader(self):
        def uids(loader, mc="1.21.1"):
            defn = self.make_defn({}, loader=loader, minecraft=mc)
            return [(c["uid"], c.get("version")) for c in prism.mmc_pack(defn)["components"]]

        self.assertEqual(uids(Loader("vanilla")), [("net.minecraft", "1.21.1")])
        self.assertEqual(uids(Loader("forge", "47.2.0")),
                         [("net.minecraft", "1.21.1"), ("net.minecraftforge", "47.2.0")])
        self.assertEqual(uids(NEOFORGE),
                         [("net.minecraft", "1.21.1"), ("net.neoforged", "21.1.267")])
        self.assertEqual(uids(Loader("fabric", "0.15.7")),
                         [("net.minecraft", "1.21.1"),
                          ("net.fabricmc.intermediary", "1.21.1"),
                          ("net.fabricmc.fabric-loader", "0.15.7")])
        self.assertEqual(uids(Loader("quilt", "0.26.0")),
                         [("net.minecraft", "1.21.1"),
                          ("net.fabricmc.intermediary", "1.21.1"),
                          ("org.quiltmc.quilt-loader", "0.26.0")])
        self.assertEqual(prism.mmc_pack(self.make_defn({}))["formatVersion"], 1)

    def test_installed_revision_none_before_install(self):
        self.assertIsNone(prism.installed_revision(self.instances, "fresh-smooth"))


class UpdateTests(PrismTestCase):
    def test_update_adds_changes_and_removes(self):
        v1 = self.make_defn({
            "mods/a.jar": b"A1",
            "mods/b.jar": b"B",
            "config/c.json": b"C",
            "config/sub/x.cfg": b"X",
        }, revision="r1")
        self.install(v1)

        v2 = self.make_defn({
            "mods/a.jar": b"A2",
            "config/c.json": b"C",
            "mods/d.jar": b"D",
        }, revision="r2")
        self.install(v2)

        self.assertEqual((self.game / "mods/a.jar").read_bytes(), b"A2")
        self.assertEqual((self.game / "config/c.json").read_bytes(), b"C")
        self.assertEqual((self.game / "mods/d.jar").read_bytes(), b"D")
        self.assertFalse((self.game / "mods/b.jar").exists())
        self.assertFalse((self.game / "config/sub/x.cfg").exists())
        self.assertFalse((self.game / "config/sub").exists())  # emptied dir pruned
        self.assertTrue((self.game / "config").is_dir())  # game dir subtree kept
        state = prism._read_state(self.game)
        self.assertEqual(state["revision"], "r2")
        self.assertEqual(set(state["files"]), {"mods/a.jar", "config/c.json", "mods/d.jar"})
        self.assertEqual(prism.installed_revision(self.instances, "fresh-smooth"), "r2")

    def test_user_modified_removed_file_is_kept(self):
        v1 = self.make_defn({"mods/old.jar": b"OLD", "mods/keep.jar": b"K"}, revision="r1")
        self.install(v1)
        (self.game / "mods/old.jar").write_bytes(b"USER EDITED")

        v2 = self.make_defn({"mods/keep.jar": b"K"}, revision="r2")
        self.install(v2)

        self.assertEqual((self.game / "mods/old.jar").read_bytes(), b"USER EDITED")
        self.assertNotIn("mods/old.jar", prism._read_state(self.game)["files"])

    def test_user_added_files_and_saves_untouched(self):
        self.game.mkdir(parents=True)
        user_files = {
            "saves/World/level.dat": b"level",
            "options.txt": b"fov:90",
            "servers.dat": b"servers",
            "screenshots/s1.png": b"png",
            "mods/mine.jar": b"user mod",
        }
        for rel, data in user_files.items():
            p = self.game / rel
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_bytes(data)
        before = {k: v for k, v in snapshot(self.game).items() if k in user_files}

        self.install(self.make_defn({"mods/a.jar": b"A"}, revision="r1"))
        self.install(self.make_defn({"mods/b.jar": b"B"}, revision="r2"))

        after = {k: v for k, v in snapshot(self.game).items() if k in user_files}
        self.assertEqual(before, after)
        self.assertEqual(len(after), len(user_files))
        state = prism._read_state(self.game)
        self.assertEqual(set(state["files"]), {"mods/b.jar"})

    def test_existing_user_file_with_same_name_is_not_overwritten(self):
        self.game.mkdir(parents=True)
        (self.game / "mods").mkdir()
        (self.game / "mods/a.jar").write_bytes(b"MINE")
        self.install(self.make_defn({"mods/a.jar": b"PACK"}))
        self.assertEqual((self.game / "mods/a.jar").read_bytes(), b"MINE")
        self.assertNotIn("mods/a.jar", prism._read_state(self.game)["files"])

    def test_fetch_failure_leaves_instance_unchanged(self):
        self.install(self.make_defn({"mods/a.jar": b"A1", "mods/b.jar": b"B"}, revision="r1"))
        before = snapshot(self.instances)

        self.fail_with = RuntimeError("network down")
        with self.assertRaises(RuntimeError):
            self.install(self.make_defn({"mods/a.jar": b"A2", "mods/c.jar": b"C"}, revision="r2"))
        self.assertEqual(snapshot(self.instances), before)

    def test_fetch_failure_on_fresh_install_creates_nothing(self):
        self.fail_with = RuntimeError("network down")
        with self.assertRaises(RuntimeError):
            self.install(self.make_defn({"mods/a.jar": b"A"}))
        self.assertFalse(self.inst.exists())


class SafetyTests(PrismTestCase):
    def test_unsafe_paths_rejected_without_changes(self):
        bad_paths = ["../evil", "mods/../../evil", "/abs/evil", "C:/evil",
                     "mods\\x.jar", "mods//x.jar", "./mods/x.jar"]
        for bad in bad_paths:
            with self.subTest(path=bad):
                defn = self.make_defn({"mods/ok.jar": b"ok", bad: b"evil"})
                with self.assertRaises(ValueError):
                    self.install(defn)
                self.assertEqual(snapshot(self.instances), {})
                self.assertEqual(self.fetch_calls, [])

    def test_protected_paths_rejected(self):
        for bad in ["options.txt", "saves/World/level.dat", "servers.dat", "screenshots/x.png"]:
            with self.subTest(path=bad):
                with self.assertRaises(ValueError):
                    self.install(self.make_defn({bad: b"x"}))
                self.assertEqual(snapshot(self.instances), {})

    def test_existing_dot_minecraft_is_reused(self):
        dot = self.inst / ".minecraft"
        dot.mkdir(parents=True)
        self.install(self.make_defn({"mods/a.jar": b"A"}))
        self.assertEqual((dot / "mods/a.jar").read_bytes(), b"A")
        self.assertTrue((dot / prism.STATE_FILE).is_file())
        self.assertFalse((self.inst / "minecraft").exists())
        self.assertEqual(prism.installed_revision(self.instances, "fresh-smooth"),
                         "20261205T230000Z-sam")

    def test_instance_cfg_name_updated_other_lines_kept(self):
        self.inst.mkdir(parents=True)
        (self.inst / "instance.cfg").write_text(
            "[General]\nConfigVersion=1.2\nname=Old Name\nMaxMemAlloc=8192\niconKey=default\n",
            encoding="utf-8",
        )
        self.install(self.make_defn({"mods/a.jar": b"A"}, name="New Name"))
        cfg = (self.inst / "instance.cfg").read_text(encoding="utf-8")
        self.assertEqual(
            cfg,
            "[General]\nConfigVersion=1.2\nname=New Name\nMaxMemAlloc=8192\niconKey=default\n",
        )


if __name__ == "__main__":
    unittest.main()
