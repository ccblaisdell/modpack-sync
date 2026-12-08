package modrinthdb

import (
	"bytes"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// schema is the part of the Modrinth App's app.db that this package reads.
const schema = `
CREATE TABLE instances (
	id TEXT NOT NULL,
	path TEXT NOT NULL,
	applied_content_set_id TEXT NULL,
	install_stage TEXT NOT NULL,
	launcher_feature_version TEXT NOT NULL,
	update_channel TEXT NOT NULL DEFAULT 'release',
	name TEXT NOT NULL,
	icon_path TEXT NULL,
	created INTEGER NOT NULL,
	modified INTEGER NOT NULL,
	last_played INTEGER NULL,
	submitted_time_played INTEGER NOT NULL DEFAULT 0,
	recent_time_played INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (id),
	UNIQUE (path)
);
CREATE TABLE instance_content_sets (
	id TEXT NOT NULL,
	instance_id TEXT NOT NULL,
	name TEXT NOT NULL,
	source_kind TEXT NOT NULL,
	status TEXT NOT NULL,
	game_version TEXT NOT NULL,
	protocol_version INTEGER NULL,
	loader TEXT NOT NULL,
	loader_version TEXT NULL,
	created INTEGER NOT NULL,
	modified INTEGER NOT NULL,
	PRIMARY KEY (id),
	FOREIGN KEY (instance_id) REFERENCES instances(id) ON DELETE CASCADE
);`

// newDataDir makes a data folder with app.db in the given schema-ready state.
// The database is written in WAL mode and the returned *sql.DB stays open, so
// the -wal file holds data that has not been checkpointed into app.db.
func newDataDir(t *testing.T, walMode bool) (dir string, db *sql.DB) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "Modrinth App with space")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	db = openRW(t, filepath.Join(dir, DBFile))
	if walMode {
		mustExec(t, db, `PRAGMA journal_mode=WAL`)
	}
	mustExec(t, db, schema)
	return dir, db
}

func openRW(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// addInstance inserts an instance; applied "" means applied_content_set_id is NULL.
func addInstance(t *testing.T, db *sql.DB, id, name, applied string) {
	t.Helper()
	var appliedVal any
	if applied != "" {
		appliedVal = applied
	}
	mustExec(t, db, `INSERT INTO instances (id, path, applied_content_set_id, install_stage, launcher_feature_version, name, created, modified)
		VALUES (?, ?, ?, 'installed', '1', ?, 1, 1)`, id, name, appliedVal, name)
}

func addSet(t *testing.T, db *sql.DB, id, instanceID, gameVersion, loader, loaderVersion string, created int64) {
	t.Helper()
	mustExec(t, db, `INSERT INTO instance_content_sets (id, instance_id, name, source_kind, status, game_version, loader, loader_version, created, modified)
		VALUES (?, ?, 'set', 'local', 'ready', ?, ?, ?, ?, ?)`, id, instanceID, gameVersion, loader, loaderVersion, created, created)
}

func TestReadDBAppliedAndFallback(t *testing.T) {
	dir, db := newDataDir(t, false)
	// "applied": the applied set is older than the newest one, and the applied one wins.
	addInstance(t, db, "i-applied", "applied", "cs-old")
	addSet(t, db, "cs-old", "i-applied", "1.20.1", "fabric", "0.19.5", 100)
	addSet(t, db, "cs-new", "i-applied", "1.21.1", "neoforge", "21.1.5", 200)
	// "fallback": no applied set, so the most recent set is used.
	addInstance(t, db, "i-fallback", "fallback", "")
	addSet(t, db, "fb-1", "i-fallback", "1.19.2", "Forge", "43.2.0", 10)
	addSet(t, db, "fb-2", "i-fallback", "1.20.4", "Fabric", "0.15.0", 50)
	// "dangling": the applied id matches no set, so it falls back too.
	addInstance(t, db, "i-dangling", "dangling", "missing-set")
	addSet(t, db, "d-1", "i-dangling", "1.18.2", "fabric", "0.14.0", 5)
	// "empty": no content sets at all, so it is not reported.
	addInstance(t, db, "i-empty", "empty", "")

	got, err := ReadDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Info{
		"applied":  {Minecraft: "1.20.1", Loader: "fabric", LoaderVersion: "0.19.5"},
		"fallback": {Minecraft: "1.20.4", Loader: "fabric", LoaderVersion: "0.15.0"},
		"dangling": {Minecraft: "1.18.2", Loader: "fabric", LoaderVersion: "0.14.0"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d instances, want %d: %v", len(got), len(want), got)
	}
	for name, w := range want {
		g := got[name]
		if g.Minecraft != w.Minecraft || g.Loader != w.Loader || g.LoaderVersion != w.LoaderVersion {
			t.Errorf("%s = %+v, want %+v", name, g, w)
		}
	}
}

func TestReadDBPicksUpWriteAheadLog(t *testing.T) {
	// The rows are only in app.db-wal while the writer is open, so the copy must
	// include the -wal file to see them.
	dir, db := newDataDir(t, true)
	addInstance(t, db, "i1", "zz-sync-test", "cs1")
	addSet(t, db, "cs1", "i1", "1.20.1", "fabric", "0.19.5", 1)
	if _, err := os.Stat(filepath.Join(dir, DBFile+"-wal")); err != nil {
		t.Fatalf("expected a -wal file: %v", err)
	}
	got, err := ReadDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got["zz-sync-test"].Minecraft != "1.20.1" {
		t.Fatalf("WAL rows not seen: %+v", got)
	}
}

func TestReadDBLeavesDatabaseAndTempFilesAlone(t *testing.T) {
	dir, db := newDataDir(t, false)
	addInstance(t, db, "i1", "one", "cs1")
	addSet(t, db, "cs1", "i1", "1.20.1", "fabric", "0.19.5", 1)
	db.Close()

	before, err := os.ReadFile(filepath.Join(dir, DBFile))
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp) // os.MkdirTemp uses TMPDIR on Unix; this shows the copy is removed
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)

	if _, err := ReadDB(dir); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(filepath.Join(dir, DBFile))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("app.db changed during the read")
	}
	if _, err := os.Stat(filepath.Join(dir, DBFile+"-wal")); err == nil {
		t.Fatal("a -wal file was created next to the real database")
	}
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("temp copy was not deleted: %d entries left", len(entries))
	}
}

func TestReadDBWithoutDatabase(t *testing.T) {
	got, err := ReadDB(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("want an empty map, got %v", got)
	}
}

func TestReadDBRejectsWrites(t *testing.T) {
	// The copy is opened read-only, so a write through it must fail. This checks
	// the mode=ro DSN itself, using a copy of a real database.
	dir, db := newDataDir(t, false)
	addInstance(t, db, "i1", "one", "cs1")
	addSet(t, db, "cs1", "i1", "1.20.1", "fabric", "0.19.5", 1)
	db.Close()
	copyPath := filepath.Join(t.TempDir(), DBFile)
	src, _ := os.ReadFile(filepath.Join(dir, DBFile))
	if err := os.WriteFile(copyPath, src, 0o644); err != nil {
		t.Fatal(err)
	}
	ro, err := openReadOnly(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if _, err := ro.Exec(`DELETE FROM instances`); err == nil {
		t.Fatal("write through the read-only handle succeeded")
	}
}

// fakeFiles is a data folder that exists only in memory: the stat and read
// functions of a Cache are faked over it, and reads are counted.
type fakeFiles struct {
	files map[string]fakeFile // path -> stamp; a missing path has no entry
	reads int
	err   error // if set, reads fail with it
	info  map[string]Info
}

type fakeFile struct {
	size  int64
	mtime time.Time
}

func (f *fakeFiles) stat(path string) (int64, time.Time, error) {
	ff, ok := f.files[path]
	if !ok {
		return 0, time.Time{}, &fs.PathError{Op: "stat", Path: path, Err: fs.ErrNotExist}
	}
	return ff.size, ff.mtime, nil
}

func (f *fakeFiles) read(string) (map[string]Info, error) {
	f.reads++
	if f.err != nil {
		return nil, f.err
	}
	return f.info, nil
}

func TestCacheRereadsOnlyWhenDatabaseFilesChange(t *testing.T) {
	const dir = "/data"
	db := filepath.Join(dir, DBFile)
	wal := filepath.Join(dir, DBFile+"-wal")
	t0 := time.Unix(1_000_000, 0)
	f := &fakeFiles{
		files: map[string]fakeFile{db: {size: 100, mtime: t0}},
		info:  map[string]Info{"one": {Minecraft: "1.20.1", Loader: "fabric", LoaderVersion: "0.19.5"}},
	}
	c := &Cache{Stat: f.stat, Read: f.read}

	get := func(want int) {
		t.Helper()
		got, err := c.Instances(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got["one"].Minecraft != "1.20.1" {
			t.Fatalf("got %+v", got)
		}
		if f.reads != want {
			t.Fatalf("reads = %d, want %d", f.reads, want)
		}
	}

	get(1) // first call reads
	get(1) // unchanged: served from the cache, however long it has been
	get(1)

	f.files[db] = fakeFile{size: 100, mtime: t0.Add(time.Minute)} // same size, newer mtime
	get(2)
	get(2)

	f.files[db] = fakeFile{size: 180, mtime: t0.Add(time.Minute)} // size changed
	get(3)

	f.files[wal] = fakeFile{size: 4096, mtime: t0.Add(2 * time.Minute)} // WAL appeared
	get(4)

	f.files[wal] = fakeFile{size: 8192, mtime: t0.Add(2 * time.Minute)} // WAL grew
	get(5)
	get(5)

	delete(f.files, wal) // WAL checkpointed and removed
	get(6)
}

func TestCacheDoesNotCacheErrors(t *testing.T) {
	const dir = "/data"
	f := &fakeFiles{
		files: map[string]fakeFile{filepath.Join(dir, DBFile): {size: 1, mtime: time.Unix(1, 0)}},
		err:   errors.New("database is locked"),
	}
	c := &Cache{Stat: f.stat, Read: f.read}
	if _, err := c.Instances(dir); err == nil {
		t.Fatal("expected the read error")
	}
	f.err = nil
	f.info = map[string]Info{"one": {Minecraft: "1.20.1"}}
	got, err := c.Instances(dir) // the files did not change, but the failed read is retried
	if err != nil {
		t.Fatal(err)
	}
	if got["one"].Minecraft != "1.20.1" || f.reads != 2 {
		t.Fatalf("got %+v after %d reads", got, f.reads)
	}
}

func TestCacheStatErrorSkipsRead(t *testing.T) {
	f := &fakeFiles{files: map[string]fakeFile{}}
	c := &Cache{Stat: func(string) (int64, time.Time, error) {
		return 0, time.Time{}, errors.New("permission denied")
	}, Read: f.read}
	if _, err := c.Instances("/data"); err == nil {
		t.Fatal("expected the stat error")
	}
	if f.reads != 0 {
		t.Fatalf("read after a stat error: %d", f.reads)
	}
}

func TestCacheWithRealDatabase(t *testing.T) {
	dir, db := newDataDir(t, false)
	addInstance(t, db, "i1", "one", "cs1")
	addSet(t, db, "cs1", "i1", "1.20.1", "fabric", "0.19.5", 1)

	c := &Cache{}
	first, err := c.Instances(dir)
	if err != nil {
		t.Fatal(err)
	}
	if first["one"].Minecraft != "1.20.1" {
		t.Fatalf("first read: %+v", first)
	}
	again, err := c.Instances(dir)
	if err != nil {
		t.Fatal(err)
	}
	if again["one"].Minecraft != "1.20.1" {
		t.Fatalf("cached read: %+v", again)
	}

	// A change to the database is seen on the next call.
	mustExec(t, db, `UPDATE instance_content_sets SET game_version = '1.21.1' WHERE id = 'cs1'`)
	fresh, err := c.Instances(dir)
	if err != nil {
		t.Fatal(err)
	}
	if fresh["one"].Minecraft != "1.21.1" {
		t.Fatalf("expected the change after a write, got %+v", fresh)
	}
}
