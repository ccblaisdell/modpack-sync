package desktop

import (
	"bytes"
	"database/sql"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/ccblaisdell/modpack-sync/internal/modrinthdb"
	_ "modernc.org/sqlite"
)

// pngBytes is the start of a PNG file: enough for content sniffing.
var pngBytes = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 64)...)

func getIcon(t *testing.T, r *rig, instance string) (int, string, []byte) {
	t.Helper()
	resp, err := http.Get(r.ui + "/api/icon?instance=" + url.QueryEscape(instance))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	buf.ReadFrom(resp.Body)
	return resp.StatusCode, resp.Header.Get("Content-Type"), buf.Bytes()
}

func TestIconFromCurseForgeMetadata(t *testing.T) {
	r := newRig(t)
	imgDir := t.TempDir()
	img := filepath.Join(imgDir, "profile.png")
	if err := os.WriteFile(img, pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	txt := filepath.Join(imgDir, "notes.txt")
	os.WriteFile(txt, []byte("hello, not an image"), 0o644)
	writeFiles(t, filepath.Join(r.subCF, "Skyblock"), map[string]string{
		"minecraftinstance.json": `{"name":"Skyblock","gameVersion":"1.20.1","profileImagePath":"` + img + `"}`,
	})
	writeFiles(t, filepath.Join(r.subCF, "Plain"), map[string]string{
		"minecraftinstance.json": `{"name":"Plain","gameVersion":"1.20.1"}`,
	})
	writeFiles(t, filepath.Join(r.subCF, "Texty"), map[string]string{
		"minecraftinstance.json": `{"name":"Texty","profileImagePath":"` + txt + `"}`,
	})

	// The state reports which instances have an icon.
	st := r.svc.State(r.ctx)
	has := map[string]bool{}
	for _, l := range st.Local {
		has[l.Name] = l.Icon
	}
	if !has["Skyblock"] || has["Plain"] || has["Texty"] {
		t.Errorf("icon flags = %v, want only Skyblock", has)
	}

	code, ct, body := getIcon(t, r, "curseforge/Skyblock")
	if code != http.StatusOK || ct != "image/png" || !bytes.Equal(body, pngBytes) {
		t.Errorf("icon: status %d type %q, %d bytes", code, ct, len(body))
	}
	if code, _, _ := getIcon(t, r, "curseforge/Plain"); code != http.StatusNotFound {
		t.Errorf("instance without icon: status %d, want 404", code)
	}
	if code, _, _ := getIcon(t, r, "curseforge/Texty"); code != http.StatusNotFound {
		t.Errorf("non-image file: status %d, want 404", code)
	}
	if code, _, _ := getIcon(t, r, "curseforge/Nope"); code != http.StatusNotFound {
		t.Errorf("unknown instance: status %d, want 404", code)
	}
	if code, _, _ := getIcon(t, r, ""); code != http.StatusBadRequest {
		t.Errorf("missing instance: status %d, want 400", code)
	}
}

func TestIconFromModrinthDatabaseStaysInDataFolder(t *testing.T) {
	r := newRig(t)
	inside := filepath.Join(r.subMR, "caches", "icons", "abc.png")
	outside := filepath.Join(t.TempDir(), "elsewhere.png")
	for _, p := range []string{inside, outside} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, pngBytes, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"Good", "Bad"} {
		if err := os.MkdirAll(filepath.Join(r.subMR, "profiles", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite", filepath.Join(r.subMR, modrinthdb.DBFile))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE instances (id TEXT PRIMARY KEY, path TEXT, applied_content_set_id TEXT, created INTEGER, last_played INTEGER, icon_path TEXT)`,
		`CREATE TABLE instance_content_sets (id TEXT PRIMARY KEY, instance_id TEXT, game_version TEXT, loader TEXT, loader_version TEXT, created INTEGER)`,
		`INSERT INTO instances VALUES ('i1', 'Good', '', 1, 0, '` + inside + `')`,
		`INSERT INTO instances VALUES ('i2', 'Bad', '', 1, 0, '` + outside + `')`,
		`INSERT INTO instance_content_sets VALUES ('c1', 'i1', '1.21.1', 'fabric', '0.16.9', 1)`,
		`INSERT INTO instance_content_sets VALUES ('c2', 'i2', '1.21.1', 'fabric', '0.16.9', 1)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	if code, ct, body := getIcon(t, r, "modrinth/Good"); code != http.StatusOK || ct != "image/png" || !bytes.Equal(body, pngBytes) {
		t.Errorf("modrinth icon inside the data folder: status %d type %q", code, ct)
	}
	if code, _, _ := getIcon(t, r, "modrinth/Bad"); code != http.StatusNotFound {
		t.Errorf("icon outside the data folder: status %d, want 404", code)
	}
}
