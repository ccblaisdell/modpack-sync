package modrinthdb

import (
	"bytes"
	"database/sql"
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
		if got[name] != w {
			t.Errorf("%s = %+v, want %+v", name, got[name], w)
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

func TestCacheHoldsResultForTTL(t *testing.T) {
	dir, db := newDataDir(t, false)
	addInstance(t, db, "i1", "one", "cs1")
	addSet(t, db, "cs1", "i1", "1.20.1", "fabric", "0.19.5", 1)

	now := time.Unix(1_000_000, 0)
	c := &Cache{Now: func() time.Time { return now }}

	first, err := c.Instances(dir)
	if err != nil {
		t.Fatal(err)
	}
	if first["one"].Minecraft != "1.20.1" {
		t.Fatalf("first read: %+v", first)
	}

	// Change the version in the database. Within 60 s the cached value is returned.
	mustExec(t, db, `UPDATE instance_content_sets SET game_version = '1.21.1' WHERE id = 'cs1'`)
	now = now.Add(59 * time.Second)
	cached, err := c.Instances(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cached["one"].Minecraft != "1.20.1" {
		t.Fatalf("expected the cached 1.20.1 within the TTL, got %+v", cached)
	}

	// After the TTL the database is read again.
	now = now.Add(2 * time.Second)
	fresh, err := c.Instances(dir)
	if err != nil {
		t.Fatal(err)
	}
	if fresh["one"].Minecraft != "1.21.1" {
		t.Fatalf("expected a fresh read after the TTL, got %+v", fresh)
	}
	if CacheTTL != 60*time.Second {
		t.Fatalf("CacheTTL = %v, want 60s", CacheTTL)
	}
}
