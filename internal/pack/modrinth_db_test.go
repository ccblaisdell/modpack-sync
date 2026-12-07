package pack

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/ccblaisdell/modpack-sync/internal/launcher"
	"github.com/ccblaisdell/modpack-sync/internal/manifest"
	"github.com/ccblaisdell/modpack-sync/internal/modrinthdb"
)

// TestSnapshotModrinthReadsAppDB checks that the versions come from app.db when the
// data folder has one, and that an instance missing from it falls back to profile.json.
func TestSnapshotModrinthReadsAppDB(t *testing.T) {
	data := t.TempDir()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(data, modrinthdb.DBFile)))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE instances (id TEXT NOT NULL, path TEXT NOT NULL, applied_content_set_id TEXT NULL)`,
		`CREATE TABLE instance_content_sets (id TEXT NOT NULL, instance_id TEXT NOT NULL, game_version TEXT NOT NULL,
			loader TEXT NOT NULL, loader_version TEXT NULL, created INTEGER NOT NULL)`,
		`INSERT INTO instances VALUES ('local:1', 'zz-sync-test', 'cs-1')`,
		`INSERT INTO instance_content_sets VALUES ('cs-1', 'local:1', '1.20.1', 'Fabric', '0.19.5', 1)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	inst := launcher.Instance{Launcher: launcher.NameModrinth, Name: "zz-sync-test",
		Dir: filepath.Join(data, "profiles", "zz-sync-test"), DataDir: data}
	writeFile(t, inst.Dir, "profile.json", `{"game_version":"1.21.1","loader":"neoforge","loader_version":"21.1.5"}`)

	res, err := Snapshot(inst, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if res.Minecraft != "1.20.1" || res.Loader != (manifest.Loader{Type: "fabric", Version: "0.19.5"}) {
		t.Errorf("from app.db: minecraft %q loader %+v", res.Minecraft, res.Loader)
	}

	// Not in the database: profile.json is used.
	other := launcher.Instance{Launcher: launcher.NameModrinth, Name: "other",
		Dir: filepath.Join(data, "profiles", "other"), DataDir: data}
	writeFile(t, other.Dir, "profile.json", `{"game_version":"1.21.1","loader":"neoforge","loader_version":"21.1.5"}`)
	res, err = Snapshot(other, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if res.Minecraft != "1.21.1" || res.Loader.Type != "neoforge" {
		t.Errorf("profile.json fallback: minecraft %q loader %+v", res.Minecraft, res.Loader)
	}
}
