import hashlib
import json
import tempfile
import unittest
from pathlib import Path

from modpack_sync.model import FileEntry, Loader, PackDefinition
from modpack_sync.store import Store


def sha1_of(data: bytes) -> str:
    return hashlib.sha1(data).hexdigest()


def definition(pack_id="fresh-smooth", revision="20261205T230000Z-sam", files=None):
    return PackDefinition(
        pack_id=pack_id,
        name="Fresh & Smooth",
        revision=revision,
        origin_host="sam",
        origin_launcher="modrinth",
        minecraft="1.21.1",
        loader=Loader("neoforge", "21.1.267"),
        files=files if files is not None else [
            FileEntry("mods/sodium.jar", "a" * 40, 123, "https://cdn.invalid/sodium.jar"),
            FileEntry("mods/other.jar", "b" * 40, 45, "https://cdn.invalid/other.jar"),
        ],
    )


class StoreTestCase(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.root = Path(self._tmp.name)
        self.store = Store(self.root / "sync")

    def tearDown(self):
        self._tmp.cleanup()

    def write_rev(self, pack_id, stem, content):
        d = self.store.packs_dir / pack_id
        d.mkdir(parents=True, exist_ok=True)
        (d / f"{stem}.json").write_text(content, encoding="utf-8")


class PublishAndLatestTests(StoreTestCase):
    def test_empty_store(self):
        self.assertIsNone(self.store.latest("nope"))
        self.assertEqual(self.store.latest_all(), {})

    def test_publish_round_trip_via_latest(self):
        raw = b"config bytes"
        defn = definition(files=[
            FileEntry("mods/sodium.jar", "a" * 40, 123, "https://cdn.invalid/sodium.jar"),
            FileEntry.embed("config/sodium.json", sha1_of(raw), raw),
        ])
        path = self.store.publish(defn)
        self.assertEqual(path, self.store.packs_dir / "fresh-smooth" / "20261205T230000Z-sam.json")
        got = self.store.latest("fresh-smooth")
        self.assertIsNotNone(got)
        self.assertEqual(got.to_json(), defn.to_json())
        self.assertEqual(got.content_hash, defn.content_hash)
        by_path = {f.path: f for f in got.files}
        self.assertEqual(by_path["config/sodium.json"].inline_bytes(), raw)
        self.assertIsNone(by_path["mods/sodium.jar"].data)

    def test_publish_writes_only_definitions_under_packs(self):
        raw = b"x"
        self.store.publish(definition(files=[FileEntry.embed("config/a", sha1_of(raw), raw)]))
        top = sorted(p.name for p in self.store.sync_dir.iterdir())
        self.assertEqual(top, ["packs"])
        self.assertEqual([p.name for p in self.store.packs_dir.rglob("*") if p.is_file()],
                         ["20261205T230000Z-sam.json"])

    def test_publish_refuses_to_overwrite(self):
        defn = definition()
        self.store.publish(defn)
        with self.assertRaises(FileExistsError):
            self.store.publish(defn)

    def test_publish_rejects_entry_with_neither_url_nor_data(self):
        defn = definition(files=[FileEntry("config/a", "c" * 40, 1, None)])
        with self.assertRaises(ValueError):
            self.store.publish(defn)
        self.assertFalse((self.store.packs_dir / "fresh-smooth").exists())

    def test_publish_rejects_entry_with_both_url_and_data(self):
        raw = b"x"
        entry = FileEntry.embed("config/a", sha1_of(raw), raw)
        entry.url = "https://cdn.invalid/a"
        with self.assertRaises(ValueError):
            self.store.publish(definition(files=[entry]))
        self.assertFalse((self.store.packs_dir / "fresh-smooth").exists())

    def test_publish_peer_entry_needs_no_url_or_data(self):
        self.store.publish(definition(files=[FileEntry("mods/hand.jar", "d" * 40, 9, peer=True)]))
        got = self.store.latest("fresh-smooth").files[0]
        self.assertTrue(got.peer)
        self.assertIsNone(got.url)
        self.assertIsNone(got.data)

    def test_publish_rejects_peer_entry_with_url_or_data(self):
        raw = b"x"
        with_url = FileEntry("mods/a.jar", "d" * 40, 1, "https://cdn.invalid/a", peer=True)
        with_data = FileEntry.embed("config/a", sha1_of(raw), raw)
        with_data.peer = True
        for entry in (with_url, with_data):
            with self.subTest(path=entry.path), self.assertRaises(ValueError):
                self.store.publish(definition(files=[entry]))
        self.assertFalse((self.store.packs_dir / "fresh-smooth").exists())

    def test_publish_rejects_entry_with_no_kind_at_all(self):
        with self.assertRaises(ValueError):
            self.store.publish(definition(files=[FileEntry("mods/a.jar", "d" * 40, 1)]))

    def test_publish_url_entries_need_no_data(self):
        defn = definition(files=[FileEntry("mods/a.jar", "a" * 40, 1, "https://x.invalid/a.jar")])
        self.store.publish(defn)
        self.assertEqual(self.store.latest("fresh-smooth").files[0].url, "https://x.invalid/a.jar")

    def test_source_modified_and_skipped_survive_publish(self):
        defn = definition()
        defn.source_modified = 1_800_000_000.5
        defn.skipped = ["mods/unknown.jar"]
        self.store.publish(defn)
        got = self.store.latest("fresh-smooth")
        self.assertEqual(got.source_modified, 1_800_000_000.5)
        self.assertEqual(got.skipped, ["mods/unknown.jar"])

    def test_latest_picks_lexical_max_revision(self):
        self.store.publish(definition(revision="20261201T000000Z-sam"))
        self.store.publish(definition(revision="20261205T230000Z-bc250"))
        self.store.publish(definition(revision="20261203T000000Z-sam"))
        self.assertEqual(self.store.latest("fresh-smooth").revision, "20261205T230000Z-bc250")
        self.assertEqual(
            self.store.latest_all()["fresh-smooth"].revision, "20261205T230000Z-bc250"
        )

    def test_latest_all_ignores_syncthing_artifacts_and_bad_json(self):
        good = definition(revision="20261201T000000Z-sam")
        self.store.publish(good)
        d = self.store.packs_dir / "fresh-smooth"
        newest_bad = "20261209T000000Z-x"
        # Each of these would be the lexical max if it were not ignored.
        self.write_rev("fresh-smooth", ".20261210T000000Z-x", "{}")  # hidden temp
        self.write_rev("fresh-smooth", "~20261210T000000Z-x", "{}")  # editor temp
        self.write_rev("fresh-smooth", "20261210T000000Z-x.sync-conflict-20261210-000000-ABC", "{}")
        self.write_rev("fresh-smooth", "20261210T000000Z-x.sync-conflict-20261210-000000-ABC.json", "{}")
        self.write_rev("fresh-smooth", "20261211T000000Z-x", "{}")  # wrong suffix -> ignored
        self.write_rev("fresh-smooth", "20261212T000000Z-x", "{}")  # parses but not a definition
        self.write_rev("fresh-smooth", "20261206T000000Z-x", "not json at all")
        (d / "20261207T000000Z-x.json.tmp").write_text("{}", encoding="utf-8")
        self.write_rev("fresh-smooth", newest_bad, "{")  # unparseable JSON
        self.assertEqual(self.store.latest("fresh-smooth").revision, good.revision)
        self.assertEqual(self.store.latest_all()["fresh-smooth"].revision, good.revision)

    def test_latest_all_ignores_hidden_pack_dirs_and_lists_each_pack(self):
        self.store.publish(definition(pack_id="alpha", revision="20261201T000000Z-sam"))
        self.store.publish(definition(pack_id="beta", revision="20261201T000000Z-sam"))
        (self.store.packs_dir / ".tmp-dir").mkdir()
        self.write_rev(".tmp-dir", "20261201T000000Z-sam", json.dumps(definition().to_json()))
        all_ = self.store.latest_all()
        self.assertEqual(sorted(all_), ["alpha", "beta"])

    def test_latest_all_with_only_unparseable_revision_skips_pack(self):
        self.write_rev("broken", "20261201T000000Z-sam", "{}")
        self.assertEqual(self.store.latest_all(), {})

    def test_old_format_definition_is_skipped(self):
        d = definition().to_json()
        d["format"] = 1
        self.write_rev("fresh-smooth", "20261201T000000Z-sam", json.dumps(d))
        self.assertIsNone(self.store.latest("fresh-smooth"))

    def test_format_2_definition_is_skipped_by_latest(self):
        # Format 2 used name-based pack ids; Store must not serve it.
        old = definition().to_json()
        old["format"] = 2
        self.write_rev("fresh-smooth", "20261201T000000Z-sam", json.dumps(old))
        self.assertIsNone(self.store.latest("fresh-smooth"))
        self.assertEqual(self.store.latest_all(), {})

    def test_format_2_is_skipped_but_an_older_readable_revision_is_not_hidden_by_it(self):
        current = definition(revision="20261201T000000Z-sam").to_json()
        old = definition(revision="20261202T000000Z-sam").to_json()
        old["format"] = 2
        self.write_rev("fresh-smooth", "20261201T000000Z-sam", json.dumps(current))
        self.write_rev("fresh-smooth", "20261202T000000Z-sam", json.dumps(old))
        self.assertEqual(self.store.latest("fresh-smooth").revision, "20261201T000000Z-sam")


class PruneTests(StoreTestCase):
    def revs(self, pack_id):
        d = self.store.packs_dir / pack_id
        return sorted(p.name for p in d.iterdir()) if d.exists() else []

    def test_keeps_newest_five_and_reports_count(self):
        for day in range(1, 8):  # seven revisions
            self.write_rev("fresh-smooth", f"202612{day:02d}T000000Z-sam", "{}")
        self.assertEqual(self.store.prune("fresh-smooth"), 2)
        self.assertEqual(self.revs("fresh-smooth"), [f"202612{d:02d}T000000Z-sam.json" for d in range(3, 8)])

    def test_nothing_to_remove_when_few_revisions(self):
        self.write_rev("fresh-smooth", "20261201T000000Z-sam", "{}")
        self.assertEqual(self.store.prune("fresh-smooth", keep=5), 0)
        self.assertEqual(self.store.prune("no-such-pack"), 0)

    def test_ignores_syncthing_conflicts_hidden_and_non_json_files(self):
        for day in range(1, 7):
            self.write_rev("fresh-smooth", f"202612{day:02d}T000000Z-sam", "{}")
        keep_names = {
            "20261201T000000Z-sam.sync-conflict-20261210-000000-XYZ.json",
            ".20261202T000000Z-sam.json",
            "~20261203T000000Z-sam.json",
            "20261204T000000Z-sam.txt",
        }
        for name in keep_names:
            (self.store.packs_dir / "fresh-smooth" / name).write_text("{}", encoding="utf-8")

        self.assertEqual(self.store.prune("fresh-smooth", keep=5), 1)

        remaining = set(self.revs("fresh-smooth"))
        self.assertTrue(keep_names <= remaining)
        self.assertNotIn("20261201T000000Z-sam.json", remaining)

    def test_never_touches_other_packs(self):
        for day in range(1, 8):
            self.write_rev("fresh-smooth", f"202612{day:02d}T000000Z-sam", "{}")
        self.write_rev("other-pack", "20261201T000000Z-sam", "{}")

        self.store.prune("fresh-smooth", keep=1)

        self.assertEqual(self.revs("other-pack"), ["20261201T000000Z-sam.json"])
        self.assertEqual(len(self.revs("fresh-smooth")), 1)


if __name__ == "__main__":
    unittest.main()
