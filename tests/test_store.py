import hashlib
import json
import os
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

    def write_blob(self, data: bytes) -> str:
        src = self.root / "src.bin"
        src.write_bytes(data)
        sha = sha1_of(data)
        self.store.put_blob(sha, src)
        return sha

    def write_rev(self, pack_id, stem, content):
        d = self.store.packs_dir / pack_id
        d.mkdir(parents=True, exist_ok=True)
        (d / f"{stem}.json").write_text(content, encoding="utf-8")


class PublishAndLatestTests(StoreTestCase):
    def test_empty_store(self):
        self.assertIsNone(self.store.latest("nope"))
        self.assertEqual(self.store.latest_all(), {})

    def test_publish_round_trip_via_latest(self):
        sha = self.write_blob(b"config bytes")
        defn = definition(files=[
            FileEntry("mods/sodium.jar", "a" * 40, 123, "https://cdn.invalid/sodium.jar"),
            FileEntry("config/sodium.json", sha, 12, None),
        ])
        path = self.store.publish(defn)
        self.assertEqual(path, self.store.packs_dir / "fresh-smooth" / "20261205T230000Z-sam.json")
        got = self.store.latest("fresh-smooth")
        self.assertIsNotNone(got)
        self.assertEqual(got.to_json(), defn.to_json())
        self.assertEqual(got.content_hash, defn.content_hash)

    def test_publish_refuses_to_overwrite(self):
        sha = self.write_blob(b"x")
        defn = definition(files=[FileEntry("config/a", sha, 1, None)])
        self.store.publish(defn)
        with self.assertRaises(FileExistsError):
            self.store.publish(defn)

    def test_publish_requires_blobs_present(self):
        defn = definition(files=[FileEntry("config/a", "c" * 40, 1, None)])
        with self.assertRaises(ValueError):
            self.store.publish(defn)
        self.assertFalse((self.store.packs_dir / "fresh-smooth").exists())

    def test_publish_url_entries_need_no_blob(self):
        defn = definition(files=[FileEntry("mods/a.jar", "a" * 40, 1, "https://x.invalid/a.jar")])
        self.store.publish(defn)
        self.assertEqual(self.store.latest("fresh-smooth").files[0].url, "https://x.invalid/a.jar")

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


class BlobTests(StoreTestCase):
    def test_put_blob_stores_content_at_expected_path(self):
        data = b"hello blob"
        sha = self.write_blob(data)
        self.assertTrue(self.store.has_blob(sha))
        self.assertEqual(self.store.blob_path(sha), self.store.blobs_dir / sha[:2] / sha)
        self.assertEqual(self.store.blob_path(sha).read_bytes(), data)

    def test_has_blob_false_when_absent(self):
        self.assertFalse(self.store.has_blob("d" * 40))

    def test_put_blob_hash_mismatch_raises_and_leaves_nothing(self):
        src = self.root / "src.bin"
        src.write_bytes(b"actual bytes")
        wrong = sha1_of(b"other bytes")
        with self.assertRaises(ValueError):
            self.store.put_blob(wrong, src)
        self.assertFalse(self.store.has_blob(wrong))
        leftovers = [p for p in self.store.blobs_dir.rglob("*") if p.is_file()] if self.store.blobs_dir.exists() else []
        self.assertEqual(leftovers, [])

    def test_put_blob_is_noop_when_exists(self):
        sha = self.write_blob(b"first")
        other = self.root / "other.bin"
        other.write_bytes(b"different content")
        self.store.put_blob(sha, other)  # existing blob: no-op, no error
        self.assertEqual(self.store.blob_path(sha).read_bytes(), b"first")

    def test_publish_after_put_blob_round_trip(self):
        data = b"sodium config"
        sha = self.write_blob(data)
        defn = definition(files=[FileEntry("config/sodium.json", sha, len(data), None)])
        self.store.publish(defn)
        self.assertEqual(self.store.latest("fresh-smooth").files[0].sha1, sha)
        self.assertTrue(os.path.exists(self.store.blob_path(sha)))


if __name__ == "__main__":
    unittest.main()
