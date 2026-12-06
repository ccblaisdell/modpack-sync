import hashlib
import json
import unittest

from modpack_sync.model import FORMAT, FileEntry, Loader, PackDefinition


def sha1(data: bytes) -> str:
    return hashlib.sha1(data).hexdigest()


def definition(**overrides) -> PackDefinition:
    raw = b"options: 1\n"
    fields = dict(
        pack_id="fresh-smooth",
        name="Fresh & Smooth",
        revision="20261205T230000Z-sam",
        origin_host="sam",
        origin_launcher="modrinth",
        minecraft="1.21.1",
        loader=Loader("neoforge", "21.1.267"),
        files=[
            FileEntry("mods/sodium.jar", "a" * 40, 123, "https://cdn.invalid/sodium.jar"),
            FileEntry.embed("config/options.txt", sha1(raw), raw),
        ],
    )
    fields.update(overrides)
    return PackDefinition(**fields)


class FileEntryTests(unittest.TestCase):
    def test_embed_builds_inline_entry_that_decodes_to_the_original_bytes(self):
        raw = b"key=value\n" * 50
        entry = FileEntry.embed("config/a.txt", sha1(raw), raw)
        self.assertTrue(entry.is_inline)
        self.assertIsNone(entry.url)
        self.assertEqual(entry.size, len(raw))
        self.assertIsInstance(entry.data, str)
        self.assertEqual(entry.inline_bytes(), raw)

    def test_embed_is_deterministic(self):
        raw = b"same bytes"
        self.assertEqual(
            FileEntry.embed("a", sha1(raw), raw).data,
            FileEntry.embed("a", sha1(raw), raw).data,
        )

    def test_url_entry_is_not_inline(self):
        entry = FileEntry("mods/a.jar", "a" * 40, 1, "https://x.invalid/a.jar")
        self.assertFalse(entry.is_inline)
        with self.assertRaises(ValueError):
            entry.inline_bytes()


class PackDefinitionJsonTests(unittest.TestCase):
    def test_round_trip_keeps_data_source_modified_and_skipped(self):
        defn = definition(source_modified=1_800_000_000.25, skipped=["resourcepacks/x.zip", "mods/y.jar"])
        back = PackDefinition.from_json(json.loads(defn.dumps()))
        self.assertEqual(back.to_json(), defn.to_json())
        self.assertEqual(back.source_modified, 1_800_000_000.25)
        self.assertEqual(back.skipped, ["mods/y.jar", "resourcepacks/x.zip"])
        by_path = {f.path: f for f in back.files}
        self.assertEqual(by_path["config/options.txt"].inline_bytes(), b"options: 1\n")
        self.assertEqual(by_path["mods/sodium.jar"].url, "https://cdn.invalid/sodium.jar")
        self.assertIsNone(by_path["mods/sodium.jar"].data)

    def test_json_has_format_2_and_fields_per_entry_kind(self):
        d = definition().to_json()
        self.assertEqual(d["format"], FORMAT)
        self.assertEqual(FORMAT, 2)
        files = {f["path"]: f for f in d["files"]}
        self.assertNotIn("data", files["mods/sodium.jar"])
        self.assertIsNone(files["config/options.txt"]["url"])
        self.assertIn("data", files["config/options.txt"])

    def test_source_modified_and_skipped_default_when_absent(self):
        d = definition().to_json()
        del d["source_modified"]
        del d["skipped"]
        back = PackDefinition.from_json(d)
        self.assertIsNone(back.source_modified)
        self.assertEqual(back.skipped, [])

    def test_other_format_is_rejected(self):
        d = definition().to_json()
        d["format"] = 1
        with self.assertRaises(ValueError):
            PackDefinition.from_json(d)

    def test_content_hash_ignores_urls_and_embedding(self):
        raw = b"same"
        a = definition(files=[FileEntry.embed("config/x", sha1(raw), raw)])
        b = definition(files=[FileEntry("config/x", sha1(raw), len(raw), "https://x.invalid/x")])
        self.assertEqual(a.content_hash, b.content_hash)


if __name__ == "__main__":
    unittest.main()
