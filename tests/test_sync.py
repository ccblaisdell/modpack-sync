"""Tests for sync.publish_once, sync.stubs_once and sync.fetch_pack.

Only the Store is faked for publishing; stubs and fetches use a real Store and real Prism
files in temp dirs. modpack_sync.sync.paths is patched; nothing touches the home dir or the
network.
"""

from __future__ import annotations

import hashlib
import json
import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from modpack_sync import prism, sync
from modpack_sync.config import Config
from modpack_sync.download import FetchError
from modpack_sync.model import FileEntry, KnownFile, Loader, PackDefinition, SourceInstance
from modpack_sync.resolve import ResolveError
from modpack_sync.store import Store

T_NOW = 1_800_000_000.0  # fixed "current" time for the fakes
OLD = T_NOW - 3600  # files last touched an hour ago (not "recent")
DAY = 86400


def sha1(data: bytes) -> str:
    return hashlib.sha1(data).hexdigest()


class FakeHashes:
    def sha1(self, path: Path) -> str:
        return hashlib.sha1(Path(path).read_bytes()).hexdigest()


class FakeStore:
    """In-memory stand-in for modpack_sync.store.Store (publish validation only)."""

    def __init__(self) -> None:
        self.defs: dict[str, list[PackDefinition]] = {}
        self.published: list[PackDefinition] = []
        self.pruned: list[str] = []

    def latest(self, pack_id: str) -> PackDefinition | None:
        found = self.defs.get(pack_id)
        return max(found, key=lambda d: d.revision) if found else None

    def latest_all(self) -> dict[str, PackDefinition]:
        return {pid: self.latest(pid) for pid in self.defs if self.defs[pid]}

    def publish(self, defn: PackDefinition) -> Path:
        for entry in defn.files:
            if [entry.url is not None, entry.data is not None, entry.peer].count(True) != 1:
                raise ValueError("needs exactly one of url / data / peer")
        self.defs.setdefault(defn.pack_id, []).append(defn)
        self.published.append(defn)
        return Path(f"packs/{defn.pack_id}/{defn.revision}.json")

    def prune(self, pack_id: str, keep: int = 5) -> int:
        self.pruned.append(pack_id)
        return 0


class FakeFetcher:
    """Stand-in for download.Fetcher: serves known bytes into a cache dir, like the real one."""

    def __init__(self, cache_dir: Path, contents: dict[str, bytes], fail: Exception | None = None):
        self.cache_dir = Path(cache_dir)
        self.contents = contents  # sha1 -> bytes
        self.fail = fail
        self.fetched: list[str] = []

    def cache_path(self, sha: str) -> Path:
        return self.cache_dir / sha[:2] / sha

    def fetch(self, entry: FileEntry) -> Path:
        self.fetched.append(entry.path)
        if self.fail is not None:
            raise self.fail
        dest = self.cache_path(entry.sha1)
        dest.parent.mkdir(parents=True, exist_ok=True)
        dest.write_bytes(self.contents[entry.sha1])
        return dest


def make_game_dir(root: Path, files: dict[str, bytes], mtime: float = OLD) -> Path:
    game = root
    game.mkdir(parents=True, exist_ok=True)
    for rel, data in files.items():
        p = game / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_bytes(data)
        os.utime(p, (mtime, mtime))
    return game


def make_instance(game: Path, name: str, launcher: str = "modrinth", key: str | None = None) -> SourceInstance:
    """A local instance on PC "sam". Its launcher key defaults to the folder name."""
    return SourceInstance(
        name=name,
        launcher=launcher,
        game_dir=game,
        minecraft="1.21.1",
        loader=Loader("neoforge", "21.1.267"),
        known_files={},
        instance_key=key if key is not None else game.name,
        host="sam",
    )


def make_defn(
    pack_id: str,
    revision: str = "20261205T230000Z-alex",
    *,
    name: str | None = None,
    source_modified: float | None = OLD,
    files: list[FileEntry] | None = None,
    minecraft: str = "1.21.1",
) -> PackDefinition:
    return PackDefinition(
        pack_id=pack_id,
        name=name or pack_id.title(),
        revision=revision,
        origin_host="alex",
        origin_launcher="modrinth",
        minecraft=minecraft,
        loader=Loader("neoforge", "21.1.267"),
        files=files or [],
        source_modified=source_modified,
    )


def snapshot(root: Path) -> dict:
    out: dict = {}
    if not root.exists():
        return out
    for p in sorted(root.rglob("*")):
        rel = p.relative_to(root).as_posix()
        out[rel] = "<dir>" if p.is_dir() else p.read_bytes()
    return out


class PublishTests(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        self.root = Path(self._tmp.name)
        self.cfg = Config(sync_dir=self.root / "sync", host="sam", data_dir=self.root / "data")
        self.store = FakeStore()
        self.hashes = FakeHashes()
        self.url_cache: dict[str, str] = {}

    def publish(self, instances, *, now=T_NOW, lookup=None) -> list[str]:
        def no_lookup(sha1s):
            return {}

        return sync.publish_once(
            self.cfg,
            self.store,
            self.hashes,
            discover_sources=lambda cfg: list(instances),
            now=lambda: now,
            lookup=lookup or no_lookup,
            url_cache=self.url_cache,
        )

    def test_unchanged_content_does_not_republish(self) -> None:
        game = make_game_dir(self.root / "inst" / "fresh", {"config/a.json": b"{}"})
        inst = make_instance(game, "Fresh Pack")

        first = self.publish([inst], now=T_NOW)
        second = self.publish([inst], now=T_NOW + 3600)

        self.assertEqual(first, [inst.pack_id])
        self.assertEqual(second, [])
        self.assertEqual(len(self.store.published), 1)

    def test_changed_content_publishes_new_revision(self) -> None:
        game = make_game_dir(self.root / "inst" / "fresh", {"config/a.json": b"{}"})
        inst = make_instance(game, "Fresh Pack")
        self.publish([inst], now=T_NOW)
        first_defn = self.store.latest(inst.pack_id)

        (game / "config" / "a.json").write_bytes(b'{"changed": true}')
        os.utime(game / "config" / "a.json", (OLD, OLD))
        published = self.publish([inst], now=T_NOW + 3600)

        self.assertEqual(published, [inst.pack_id])
        self.assertEqual(len(self.store.published), 2)
        latest = self.store.latest(inst.pack_id)
        self.assertNotEqual(latest.revision, first_defn.revision)
        self.assertNotEqual(latest.content_hash, first_defn.content_hash)
        self.assertEqual(latest.origin_host, "sam")
        self.assertEqual(latest.origin_launcher, "modrinth")

    def test_definition_embeds_small_files_and_marks_jars_as_peer_entries(self) -> None:
        game = make_game_dir(
            self.root / "inst" / "mix",
            {"config/a.json": b'{"a": 1}', "mods/unknown.jar": b"jar with no public url"},
            mtime=OLD,
        )
        inst = make_instance(game, "Mix Pack")
        self.publish([inst], now=T_NOW)

        defn = self.store.latest(inst.pack_id)
        by_path = {f.path: f for f in defn.files}
        self.assertEqual(by_path["config/a.json"].inline_bytes(), b'{"a": 1}')
        self.assertTrue(by_path["mods/unknown.jar"].peer)
        self.assertIsNone(by_path["mods/unknown.jar"].url)
        self.assertEqual(defn.skipped, [])
        self.assertEqual(defn.source_modified, OLD)

    def test_instance_being_played_is_published(self) -> None:
        game = make_game_dir(self.root / "inst" / "busy", {"config/a.json": b"{}"})
        inst = make_instance(game, "Busy Pack")

        published = self.publish([inst])

        self.assertEqual(published, [inst.pack_id])
        self.assertEqual(len(self.store.published), 1)

    def test_publish_prunes_old_revisions_of_that_pack(self) -> None:
        game = make_game_dir(self.root / "inst" / "fresh", {"config/a.json": b"{}"})
        inst = make_instance(game, "Fresh Pack")

        self.publish([inst], now=T_NOW)

        self.assertEqual(self.store.pruned, [inst.pack_id])

    def test_recently_modified_instance_is_skipped(self) -> None:
        game = make_game_dir(self.root / "inst" / "editing", {"config/a.json": b"{}"}, mtime=T_NOW - 5)
        inst = make_instance(game, "Editing Pack")

        published = self.publish([inst], now=T_NOW)

        self.assertEqual(published, [])
        self.assertEqual(self.store.published, [])

    def test_resolve_error_on_one_pack_does_not_stop_others(self) -> None:
        bad_game = make_game_dir(self.root / "inst" / "aaa", {"mods/bad.jar": b"bad jar"})
        good_game = make_game_dir(self.root / "inst" / "zzz", {"config/a.json": b"{}"})
        bad_sha1 = sha1(b"bad jar")

        def lookup(sha1s):
            if bad_sha1 in sha1s:
                raise ResolveError("modrinth is down")
            return {}

        good = make_instance(good_game, "ZZZ Pack")
        published = self.publish([make_instance(bad_game, "AAA Pack"), good], lookup=lookup)

        self.assertEqual(published, [good.pack_id])
        self.assertEqual([d.pack_id for d in self.store.published], [good.pack_id])

    def test_duplicate_pack_id_uses_newest_mtime(self) -> None:
        older = make_game_dir(self.root / "inst" / "old", {"config/a.json": b"old"}, mtime=OLD - 1000)
        newer = make_game_dir(self.root / "inst" / "new", {"config/a.json": b"new"}, mtime=OLD)
        # Same PC, launcher and launcher instance ID: the only way two instances collide.
        older_inst = make_instance(older, "Same Pack", "modrinth", key="same-key")
        newer_inst = make_instance(newer, "Same Pack", "modrinth", key="same-key")
        self.assertEqual(older_inst.pack_id, newer_inst.pack_id)

        published = self.publish([older_inst, newer_inst])

        self.assertEqual(published, [older_inst.pack_id])
        defn = self.store.latest(older_inst.pack_id)
        by_path = {f.path: f for f in defn.files}
        self.assertEqual(by_path["config/a.json"].inline_bytes(), b"new")
        self.assertEqual(defn.origin_launcher, "modrinth")

    def test_known_urls_are_kept_without_lookup(self) -> None:
        game = make_game_dir(self.root / "inst" / "cf", {"mods/x.jar": b"jar bytes"})
        inst = make_instance(game, "CF Pack", "curseforge")
        inst.known_files = {
            "x.jar": KnownFile(url="https://example.invalid/x.jar", sha1=sha1(b"jar bytes"))
        }
        self.publish([inst])

        defn = self.store.latest(inst.pack_id)
        entry = defn.files[0]
        self.assertEqual(entry.url, "https://example.invalid/x.jar")
        self.assertFalse(entry.is_inline)
        self.assertEqual(defn.skipped, [])

    def test_undated_definition_is_republished_even_if_content_matches(self) -> None:
        game = make_game_dir(self.root / "inst" / "legacy", {"config/a.json": b"{}"})
        inst = make_instance(game, "Legacy Pack")
        self.publish([inst], now=T_NOW)
        self.store.latest(inst.pack_id).source_modified = None

        published = self.publish([inst], now=T_NOW + 3600)

        self.assertEqual(published, [inst.pack_id])
        self.assertEqual(self.store.latest(inst.pack_id).source_modified, OLD)

    def test_republished_after_refresh_interval_even_if_content_matches(self) -> None:
        game = make_game_dir(self.root / "inst" / "long", {"config/a.json": b"{}"})
        inst = make_instance(game, "Long Pack")
        self.publish([inst], now=T_NOW)

        later = OLD + sync.REFRESH_SECONDS
        os.utime(game / "config" / "a.json", (later, later))
        published = self.publish([inst], now=later + 3600)

        self.assertEqual(published, [inst.pack_id])
        self.assertEqual(self.store.latest(inst.pack_id).source_modified, later)


class RepublishLimitTests(unittest.TestCase):
    """MIN_REPUBLISH_SECONDS: a pack that already has a definition waits 10 minutes between publishes."""

    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        self.root = Path(self._tmp.name)
        self.cfg = Config(sync_dir=self.root / "sync", host="sam", data_dir=self.root / "data")
        self.store = FakeStore()
        self.hashes = FakeHashes()
        self.url_cache: dict[str, str] = {}

    def publish(self, inst, *, now: float) -> list[str]:
        return sync.publish_once(
            self.cfg,
            self.store,
            self.hashes,
            discover_sources=lambda cfg: [inst],
            now=lambda: now,
            lookup=lambda sha1s: {},
            url_cache=self.url_cache,
        )

    @staticmethod
    def change(game: Path, data: bytes) -> None:
        (game / "config" / "a.json").write_bytes(data)
        os.utime(game / "config" / "a.json", (OLD, OLD))

    def test_second_publish_within_limit_is_blocked(self) -> None:
        game = make_game_dir(self.root / "inst" / "building", {"config/a.json": b"{}"})
        inst = make_instance(game, "Building Pack")
        self.assertEqual(self.publish(inst, now=T_NOW), [inst.pack_id])

        self.change(game, b'{"v": 2}')

        self.assertEqual(self.publish(inst, now=T_NOW + sync.MIN_REPUBLISH_SECONDS - 1), [])
        self.assertEqual(len(self.store.published), 1)

    def test_publish_allowed_again_once_limit_has_passed(self) -> None:
        game = make_game_dir(self.root / "inst" / "building", {"config/a.json": b"{}"})
        inst = make_instance(game, "Building Pack")
        self.publish(inst, now=T_NOW)

        self.change(game, b'{"v": 2}')

        self.assertEqual(self.publish(inst, now=T_NOW + sync.MIN_REPUBLISH_SECONDS), [inst.pack_id])
        self.assertEqual(len(self.store.published), 2)

    def test_new_pack_is_not_rate_limited(self) -> None:
        first_game = make_game_dir(self.root / "inst" / "one", {"config/a.json": b"1"})
        second_game = make_game_dir(self.root / "inst" / "two", {"config/a.json": b"2"})
        first = make_instance(first_game, "One Pack")
        second = make_instance(second_game, "Two Pack")
        self.publish(first, now=T_NOW)

        # A different pack with no definition yet goes out right away.
        self.assertEqual(self.publish(second, now=T_NOW + 1), [second.pack_id])

    def test_unparseable_revision_is_not_rate_limited(self) -> None:
        game = make_game_dir(self.root / "inst" / "odd", {"config/a.json": b"{}"})
        inst = make_instance(game, "Odd Pack")
        self.store.defs[inst.pack_id] = [make_defn(inst.pack_id, "not-a-time-sam")]

        self.assertIsNone(sync.revision_time("not-a-time-sam"))
        self.assertEqual(self.publish(inst, now=T_NOW), [inst.pack_id])


class StubBase(unittest.TestCase):
    """Real Store and Prism files under temp dirs; only modpack_sync.sync.paths is patched."""

    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        self.root = Path(self._tmp.name)
        self.cfg = Config(
            sync_dir=self.root / "sync", host="sam", data_dir=self.root / "data",
            install_max_age_days=30,
        )
        self.store = Store(self.cfg.sync_dir)

        patcher = patch("modpack_sync.sync.paths")
        self.mock_paths = patcher.start()
        self.addCleanup(patcher.stop)
        self.prism_root = self.root / "prism"
        self.instances = self.prism_root / "instances"
        self.mock_paths.prism_dirs.return_value = [self.prism_root]
        self.mock_paths.prism_instances_dir.side_effect = lambda d: Path(d) / "instances"
        self.mock_paths.cache_dir.return_value = self.root / "cache"

    def publish(self, defn: PackDefinition) -> PackDefinition:
        self.store.publish(defn)
        return defn

    def instance(self, pack_id: str) -> Path:
        return prism.instance_dir(self.instances, pack_id)


class StubsOnceTests(StubBase):
    def stubs(self, *, local=frozenset()) -> list[str]:
        return sync.stubs_once(self.cfg, self.store, local_pack_ids=set(local), now=lambda: T_NOW)

    def test_only_recently_edited_packs_get_placeholders(self) -> None:
        self.publish(make_defn("recent", "20261205T230000Z-alex", source_modified=T_NOW - DAY))
        self.publish(make_defn("old", "20261205T230000Z-alex", source_modified=T_NOW - 60 * DAY))
        self.publish(make_defn("undated", "20261205T230000Z-alex", source_modified=None))

        created = self.stubs()

        self.assertEqual(created, ["recent"])
        self.assertTrue((self.instance("recent") / "instance.cfg").is_file())
        self.assertFalse(self.instance("old").exists())
        self.assertFalse(self.instance("undated").exists())

    def test_placeholder_downloads_nothing_and_has_prelaunch_command(self) -> None:
        self.publish(make_defn("recent", source_modified=T_NOW - DAY))

        self.stubs()

        inst = self.instance("recent")
        self.assertEqual(sorted(p.name for p in inst.iterdir()), ["instance.cfg", "mmc-pack.json"])
        cfg = (inst / "instance.cfg").read_text(encoding="utf-8")
        self.assertIn("OverrideCommands=true", cfg)
        self.assertIn("PreLaunchCommand=", cfg)
        self.assertIn("fetch", cfg)

    def test_second_pass_creates_nothing_new(self) -> None:
        self.publish(make_defn("recent", source_modified=T_NOW - DAY))
        self.assertEqual(self.stubs(), ["recent"])
        self.assertEqual(self.stubs(), [])

    def test_age_zero_means_no_age_limit(self) -> None:
        self.cfg.install_max_age_days = 0
        self.publish(make_defn("recent", source_modified=T_NOW - DAY))
        self.publish(make_defn("old", source_modified=T_NOW - 400 * DAY))
        self.publish(make_defn("undated", source_modified=None))

        self.assertEqual(sorted(self.stubs()), ["old", "recent", "undated"])

    def test_existing_instance_is_refreshed_even_when_old(self) -> None:
        prism.write_stub(make_defn("kept", "20261205T230000Z-alex", name="Old Name"),
                         self.instances, "old-command")
        self.publish(make_defn("kept", "20261206T000000Z-alex", name="New Name",
                               source_modified=T_NOW - 90 * DAY))

        created = self.stubs()

        self.assertEqual(created, [])  # refreshed, not newly added
        cfg = (self.instance("kept") / "instance.cfg").read_text(encoding="utf-8")
        self.assertIn("name=New Name · alex\n", cfg)  # display name: pack name + origin PC
        self.assertNotIn("old-command", cfg)

    def test_own_packs_are_not_stubbed(self) -> None:
        self.publish(make_defn("mine", source_modified=T_NOW - DAY))
        self.publish(make_defn("theirs", source_modified=T_NOW - DAY))

        created = self.stubs(local={"mine"})

        self.assertEqual(created, ["theirs"])
        self.assertFalse(self.instance("mine").exists())

    def test_own_packs_are_stubbed_when_enabled(self) -> None:
        self.cfg.install_own_packs = True
        self.publish(make_defn("mine", source_modified=T_NOW - DAY))
        self.publish(make_defn("theirs", source_modified=T_NOW - DAY))

        self.assertEqual(sorted(self.stubs(local={"mine"})), ["mine", "theirs"])


class FetchPackTests(StubBase):
    FILES = {"config/a.json": b'{"a": 1}', "config/b.txt": b"plain text\n"}

    def setUp(self) -> None:
        super().setUp()
        self.contents = {sha1(data): data for data in self.FILES.values()}
        self.entries = [
            FileEntry(path, sha1(data), len(data), f"https://cdn.invalid/{sha1(data)}")
            for path, data in self.FILES.items()
        ]
        self.revision = "20261205T230000Z-alex"
        self.defn = self.publish(make_defn(
            "fresh", self.revision, source_modified=T_NOW - DAY, files=self.entries,
        ))
        self.fetcher = FakeFetcher(self.root / "cache", self.contents)

    def stub(self) -> None:
        self.assertEqual(sync.stubs_once(self.cfg, self.store, local_pack_ids=set(), now=lambda: T_NOW),
                         ["fresh"])

    def fetch(self, fetcher=None) -> str:
        return sync.fetch_pack(self.cfg, "fresh", fetcher=fetcher or self.fetcher)

    def test_fetch_installs_files_and_records_revision(self) -> None:
        self.stub()

        summary = self.fetch()

        self.assertIn(self.revision, summary)
        self.assertEqual(prism.installed_revision(self.instances, "fresh"), self.revision)
        game = prism.game_dir(self.instance("fresh"))
        for path, data in self.FILES.items():
            self.assertEqual((game / path).read_bytes(), data)
        self.assertEqual(sorted(self.fetcher.fetched), sorted(self.FILES))
        # The cache only stages the install; nothing is left behind.
        for sha in self.contents:
            self.assertFalse(self.fetcher.cache_path(sha).exists())

    def test_install_keeps_the_prelaunch_setting_of_the_placeholder(self) -> None:
        self.stub()
        self.fetch()
        cfg = (self.instance("fresh") / "instance.cfg").read_text(encoding="utf-8")
        self.assertIn("OverrideCommands=true", cfg)
        self.assertIn("PreLaunchCommand=", cfg)

    def test_up_to_date_pack_returns_without_fetching(self) -> None:
        self.stub()
        self.fetch()

        second = FakeFetcher(self.root / "cache", self.contents)
        summary = self.fetch(fetcher=second)

        self.assertIn("up to date", summary)
        self.assertEqual(second.fetched, [])

    def test_missing_definition_with_nothing_installed_raises(self) -> None:
        ghost = make_defn("ghost", source_modified=T_NOW - DAY)
        prism.write_stub(ghost, self.instances, "fetch-cmd")  # placeholder, but no definition
        with self.assertRaises(sync.FetchFailed):
            sync.fetch_pack(self.cfg, "ghost", fetcher=self.fetcher)
        self.assertIsNone(prism.installed_revision(self.instances, "ghost"))

    def test_missing_definition_plays_what_is_installed(self) -> None:
        self.stub()
        self.fetch()
        (self.store.packs_dir / "fresh" / f"{self.revision}.json").unlink()

        summary = self.fetch(fetcher=FakeFetcher(self.root / "cache", self.contents))

        self.assertIn("playing installed", summary)

    def test_no_instance_raises(self) -> None:
        with self.assertRaises(sync.FetchFailed):
            self.fetch()
        self.assertEqual(self.fetcher.fetched, [])

    def test_download_failure_raises_and_leaves_no_instance_state(self) -> None:
        self.stub()
        failing = FakeFetcher(self.root / "cache", self.contents, fail=FetchError("network down"))

        with self.assertRaises(sync.FetchFailed) as ctx:
            self.fetch(fetcher=failing)

        self.assertIn("download failed", str(ctx.exception))
        self.assertIsNone(prism.installed_revision(self.instances, "fresh"))


class PruneTests(StubBase):
    """stubs_once removes placeholders whose pack is gone, but never against an empty store."""

    def stubs(self) -> list[str]:
        return sync.stubs_once(self.cfg, self.store, local_pack_ids=set(), now=lambda: T_NOW)

    def test_empty_store_does_not_prune(self):
        prism.write_stub(make_defn("orphan"), self.instances, "fetch-cmd")

        self.assertEqual(self.stubs(), [])

        self.assertTrue(self.instance("orphan").is_dir())

    def test_pack_missing_from_a_nonempty_store_is_pruned(self):
        prism.write_stub(make_defn("orphan"), self.instances, "fetch-cmd")
        self.publish(make_defn("recent", source_modified=T_NOW - DAY))

        self.assertEqual(self.stubs(), ["recent"])

        self.assertFalse(self.instance("orphan").exists())
        self.assertTrue(self.instance("recent").is_dir())


class DiscoverLocalTests(unittest.TestCase):
    def test_every_discovered_instance_gets_this_pc_as_host(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            cfg = Config(sync_dir=root / "sync", host="sam", data_dir=root / "data")
            found = [
                SourceInstance(name="A", launcher="modrinth", game_dir=root / "a",
                               minecraft="1.21.1", loader=Loader("vanilla")),
            ]
            cf_found = [
                SourceInstance(name="B", launcher="curseforge", game_dir=root / "b",
                               minecraft="1.21.1", loader=Loader("vanilla")),
            ]
            with patch("modpack_sync.sync.paths") as mock_paths, \
                    patch("modpack_sync.sync.modrinth_app.discover", return_value=found), \
                    patch("modpack_sync.sync.curseforge_app.discover", return_value=cf_found):
                mock_paths.modrinth_dirs.return_value = [root / "mr"]
                mock_paths.curseforge_instances_dirs.return_value = [root / "cf"]
                result = sync.discover_local(cfg)

        self.assertEqual([i.name for i in result], ["A", "B"])
        self.assertEqual({i.host for i in result}, {"sam"})


if __name__ == "__main__":
    unittest.main()
