import hashlib
import json
import unittest

from modpack_sync.model import (
    FORMAT,
    FileEntry,
    Loader,
    PackDefinition,
    SourceInstance,
    make_pack_id,
    slugify,
)
from pathlib import Path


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

    def test_json_has_format_4_and_fields_per_entry_kind(self):
        d = definition().to_json()
        self.assertEqual(d["format"], FORMAT)
        self.assertEqual(FORMAT, 4)
        files = {f["path"]: f for f in d["files"]}
        self.assertNotIn("data", files["mods/sodium.jar"])
        self.assertNotIn("peer", files["mods/sodium.jar"])
        self.assertIsNone(files["config/options.txt"]["url"])
        self.assertIn("data", files["config/options.txt"])

    def test_peer_entry_round_trips_and_serializes_only_when_set(self):
        defn = definition(files=[
            FileEntry("mods/hand.jar", "c" * 40, 77, peer=True),
            FileEntry("mods/sodium.jar", "a" * 40, 123, "https://cdn.invalid/sodium.jar"),
        ])
        d = defn.to_json()
        files = {f["path"]: f for f in d["files"]}
        self.assertIs(files["mods/hand.jar"]["peer"], True)
        self.assertIsNone(files["mods/hand.jar"]["url"])
        self.assertNotIn("peer", files["mods/sodium.jar"])
        back = PackDefinition.from_json(json.loads(defn.dumps()))
        by_path = {f.path: f for f in back.files}
        self.assertTrue(by_path["mods/hand.jar"].peer)
        self.assertEqual((by_path["mods/hand.jar"].url, by_path["mods/hand.jar"].data), (None, None))
        self.assertFalse(by_path["mods/sodium.jar"].peer)
        self.assertEqual(back.to_json(), d)

    def test_source_modified_and_skipped_default_when_absent(self):
        d = definition().to_json()
        del d["source_modified"]
        del d["skipped"]
        back = PackDefinition.from_json(d)
        self.assertIsNone(back.source_modified)
        self.assertEqual(back.skipped, [])

    def test_other_format_is_rejected(self):
        for old in (1, 2, 3, 5):
            with self.subTest(format=old):
                d = definition().to_json()
                d["format"] = old
                with self.assertRaises(ValueError):
                    PackDefinition.from_json(d)

    def test_format_2_definitions_are_no_longer_accepted(self):
        # Format 2 used name-based pack ids; from_json rejects it so Store ignores it.
        d = definition().to_json()
        d["format"] = 2
        with self.assertRaises(ValueError):
            PackDefinition.from_json(d)

    def test_content_hash_ignores_urls_and_embedding(self):
        raw = b"same"
        a = definition(files=[FileEntry.embed("config/x", sha1(raw), raw)])
        b = definition(files=[FileEntry("config/x", sha1(raw), len(raw), "https://x.invalid/x")])
        self.assertEqual(a.content_hash, b.content_hash)


class MakePackIdTests(unittest.TestCase):
    def test_format_is_host_slug_and_eight_hex_digits(self):
        pid = make_pack_id("Alex PC", "modrinth", "abc-123")
        self.assertRegex(pid, r"^alex-pc-[0-9a-f]{8}$")

    def test_is_stable(self):
        self.assertEqual(make_pack_id("sam", "modrinth", "k1"), make_pack_id("sam", "modrinth", "k1"))

    def test_differs_by_launcher_key_and_host(self):
        base = make_pack_id("sam", "modrinth", "k1")
        self.assertNotEqual(base, make_pack_id("sam", "curseforge", "k1"))
        self.assertNotEqual(base, make_pack_id("sam", "modrinth", "k2"))
        self.assertNotEqual(base, make_pack_id("alex", "modrinth", "k1"))

    def test_launcher_and_key_are_not_ambiguous(self):
        # The NUL separator keeps ("ab", "c") apart from ("a", "bc").
        self.assertNotEqual(make_pack_id("sam", "ab", "c"), make_pack_id("sam", "a", "bc"))

    def test_unaffected_by_renaming(self):
        before = SourceInstance(name="Old Name", launcher="modrinth", game_dir=Path("/x/a"),
                                minecraft="1.21.1", loader=Loader("fabric", "0.15.7"),
                                instance_key="k1", host="sam")
        after = SourceInstance(name="New Name", launcher="modrinth", game_dir=Path("/x/a"),
                               minecraft="1.21.1", loader=Loader("fabric", "0.15.7"),
                               instance_key="k1", host="sam")
        self.assertEqual(before.pack_id, after.pack_id)

    def test_same_name_different_keys_get_different_ids(self):
        def inst(key):
            return SourceInstance(name="Same Name", launcher="modrinth", game_dir=Path("/x") / key,
                                  minecraft="1.21.1", loader=Loader("fabric", "0.15.7"),
                                  instance_key=key, host="sam")
        self.assertNotEqual(inst("k1").pack_id, inst("k2").pack_id)

    def test_source_instance_pack_id_uses_key_and_falls_back_to_dir_name(self):
        with_key = SourceInstance(name="X", launcher="modrinth", game_dir=Path("/x/dir-name"),
                                  minecraft="1.21.1", loader=Loader("vanilla"),
                                  instance_key="k1", host="sam")
        self.assertEqual(with_key.pack_id, make_pack_id("sam", "modrinth", "k1"))
        no_key = SourceInstance(name="X", launcher="modrinth", game_dir=Path("/x/dir-name"),
                                minecraft="1.21.1", loader=Loader("vanilla"), host="sam")
        self.assertEqual(no_key.pack_id, make_pack_id("sam", "modrinth", "dir-name"))

    def test_slugify_still_used_for_host(self):
        self.assertEqual(make_pack_id("", "modrinth", "k").split("-")[0], slugify("") )


if __name__ == "__main__":
    unittest.main()
