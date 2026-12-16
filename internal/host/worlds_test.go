package host

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// makeZip writes a zip with the given entries (name -> content) and returns its path.
// A name ending in "/" is a folder. A name starting with "link:" is a symlink to its content.
func makeZip(t *testing.T, entries map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range entries {
		if strings.HasSuffix(name, "/") {
			zw.Create(name)
			continue
		}
		hdr := &zip.FileHeader{Name: name}
		if strings.HasPrefix(name, "link:") {
			hdr.Name = strings.TrimPrefix(name, "link:")
			hdr.SetMode(0o777 | os.ModeSymlink)
		}
		fw, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		fw.Write([]byte(content))
	}
	zw.Close()
	p := filepath.Join(t.TempDir(), "world.zip")
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// newTestServer serves an agent over httptest.
func newTestServer(t *testing.T, a *Agent) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(a.Handler())
	t.Cleanup(srv.Close)
	t.Cleanup(a.Wait)
	return srv
}

// worldFiles is a minimal world: a level.dat and one region file.
func worldFiles(prefix string) map[string]string {
	return map[string]string{
		prefix + "level.dat":        "level",
		prefix + "region/r.0.0.mca": "region",
	}
}

// running sets up a host with a running pack and returns the host and root.
func running(t *testing.T, world string) (*Host, string) {
	t.Helper()
	root := t.TempDir()
	h := &Host{Cfg: DefaultConfig(root), Runner: &fakeRunner{}}
	if err := SaveState(h.stateFile(), State{PackID: "xgcqe8qo", Version: 2, World: world,
		Env: map[string]string{"TYPE": "NEOFORGE", "VERSION": "1.21.1", "NEOFORGE_VERSION": "21.1.268"}}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "compose.yaml"), "x")
	return h, root
}

func TestValidWorldName(t *testing.T) {
	for name, ok := range map[string]bool{
		"world":                 true,
		"Skyblock Adventure":    true,
		"my_world-2":            true,
		"":                      false,
		"../etc":                false,
		".hidden":               false,
		"a/b":                   false,
		"trailing ":             false,
		"x..y":                  false,
		strings.Repeat("a", 41): false,
	} {
		if err := ValidWorldName(name); (err == nil) != ok {
			t.Errorf("ValidWorldName(%q) = %v, want ok=%v", name, err, ok)
		}
	}
}

func TestImportWorldAcceptsRootAndFolderLayouts(t *testing.T) {
	h, root := running(t, "")
	if err := h.ImportWorld("rooted", makeZip(t, worldFiles("")), false); err != nil {
		t.Fatalf("root layout: %v", err)
	}
	if err := h.ImportWorld("nested", makeZip(t, worldFiles("Skyblock/")), false); err != nil {
		t.Fatalf("folder layout: %v", err)
	}
	for _, name := range []string{"rooted", "nested"} {
		if _, err := os.Stat(filepath.Join(root, "worlds", "xgcqe8qo", name, "level.dat")); err != nil {
			t.Errorf("%s: level.dat not saved: %v", name, err)
		}
	}
	_, list, err := h.ListWorlds()
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %+v, %v", list, err)
	}
}

func TestImportWorldRejects(t *testing.T) {
	h, _ := running(t, "")
	cases := map[string]struct {
		entries map[string]string
		want    error
	}{
		"no level.dat": {map[string]string{"region/r.0.0.mca": "x"}, ErrNotWorld},
		"path escape":  {map[string]string{"level.dat": "l", "../evil.txt": "x"}, nil},
		"symlink":      {map[string]string{"level.dat": "l", "link:danger": "/etc/passwd"}, nil},
	}
	for what, tc := range cases {
		err := h.ImportWorld("bad", makeZip(t, tc.entries), false)
		if err == nil {
			t.Errorf("%s: want error", what)
			continue
		}
		if tc.want != nil && !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", what, err, tc.want)
		}
	}
	if _, err := os.Stat(filepath.Join(h.Cfg.Root, "worlds", "xgcqe8qo", "bad")); err == nil {
		t.Error("a rejected upload left a world behind")
	}
}

func TestImportWorldExistingAndActive(t *testing.T) {
	h, _ := running(t, "live")
	if err := h.ImportWorld("saved", makeZip(t, worldFiles("")), false); err != nil {
		t.Fatal(err)
	}
	if err := h.ImportWorld("saved", makeZip(t, worldFiles("")), false); !errors.Is(err, ErrWorldExists) {
		t.Errorf("replace without overwrite: %v, want ErrWorldExists", err)
	}
	if err := h.ImportWorld("saved", makeZip(t, worldFiles("")), true); err != nil {
		t.Errorf("overwrite: %v", err)
	}
	if err := h.ImportWorld("live", makeZip(t, worldFiles("")), true); !errors.Is(err, ErrWorldActive) {
		t.Errorf("active name: %v, want ErrWorldActive", err)
	}
}

func TestActivateSavesRunningWorldAndBacksItUp(t *testing.T) {
	h, root := running(t, "")
	run := h.Runner.(*fakeRunner)
	writeFile(t, filepath.Join(root, "data", "world", "level.dat"), "running")
	writeFile(t, filepath.Join(root, "data", "world", "progress.txt"), "mine")
	if err := h.ImportWorld("alt", makeZip(t, worldFiles("")), false); err != nil {
		t.Fatal(err)
	}

	if err := h.Activate(context.Background(), "alt"); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(root, "data", "alt", "region", "r.0.0.mca")); got != "region" {
		t.Errorf("alt world not loaded: %q", got)
	}
	if exists(filepath.Join(root, "data", "world")) {
		t.Error("running world still in data after the switch")
	}
	if got := readFile(t, filepath.Join(root, "worlds", "xgcqe8qo", "world", "progress.txt")); got != "mine" {
		t.Errorf("running world not saved: %q", got)
	}
	backups, _ := os.ReadDir(filepath.Join(root, "backups"))
	if len(backups) != 1 || !strings.HasSuffix(backups[0].Name(), "__xgcqe8qo__before-swap__world.tar.gz") {
		t.Errorf("backups = %v, want one before-swap archive for pack xgcqe8qo", backups)
	}
	s, _ := LoadState(h.stateFile())
	if s.World != "alt" {
		t.Errorf("state world = %q, want alt", s.World)
	}
	compose := readFile(t, filepath.Join(root, "compose.yaml"))
	if !strings.Contains(compose, `LEVEL: "alt"`) {
		t.Errorf("compose not updated with LEVEL:\n%s", compose)
	}
	last := run.calls[len(run.calls)-1]
	if !strings.HasSuffix(last, " up -d") {
		t.Errorf("server not started after the switch: %v", run.calls)
	}
}

func TestActivateNeedsRecordedSettings(t *testing.T) {
	h, root := running(t, "")
	// A state file from before settings were recorded has no env.
	if err := SaveState(h.stateFile(), State{PackID: "xgcqe8qo", Version: 2}); err != nil {
		t.Fatal(err)
	}
	if err := h.ImportWorld("alt", makeZip(t, worldFiles("")), false); err != nil {
		t.Fatal(err)
	}
	if err := h.Activate(context.Background(), "alt"); err == nil {
		t.Fatal("want an error without recorded settings")
	}
	if exists(filepath.Join(root, "data", "alt")) {
		t.Error("world was loaded even though the server cannot start with it")
	}
}

func TestActivateRejectsUnknownWorld(t *testing.T) {
	h, _ := running(t, "")
	if err := h.Activate(context.Background(), "nope"); !errors.Is(err, ErrNoWorld) {
		t.Errorf("err = %v, want ErrNoWorld", err)
	}
}

func TestStopSavesRunningWorld(t *testing.T) {
	h, root := running(t, "")
	writeFile(t, filepath.Join(root, "data", "world", "level.dat"), "lvl")
	if err := h.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(root, "worlds", "xgcqe8qo", "world", "level.dat")) {
		t.Error("Stop did not save the running world")
	}
}

func TestDownloadRoundTrip(t *testing.T) {
	h, _ := running(t, "")
	if err := h.ImportWorld("orig", makeZip(t, worldFiles("")), false); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := h.DownloadWorld(context.Background(), "orig", &buf); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	if !contains(names, "orig/level.dat") {
		t.Errorf("download entries = %v, want orig/level.dat", names)
	}
	// It can be uploaded again under another name.
	tmp := filepath.Join(t.TempDir(), "dl.zip")
	os.WriteFile(tmp, buf.Bytes(), 0o644)
	if err := h.ImportWorld("copy", tmp, false); err != nil {
		t.Errorf("re-import of a download: %v", err)
	}
}

func TestDownloadRunningWorldSavesLiveFilesFirst(t *testing.T) {
	h, root := running(t, "")
	// The stored copy is older than the running world: it lacks a region file.
	writeFile(t, filepath.Join(root, "worlds", "xgcqe8qo", "world", "level.dat"), "stored")
	writeFile(t, filepath.Join(root, "data", "world", "level.dat"), "running")
	writeFile(t, filepath.Join(root, "data", "world", "region", "r.1.0.mca"), "new region")

	var buf bytes.Buffer
	if err := h.DownloadWorld(context.Background(), "world", &buf); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		got[f.Name] = string(b)
	}
	if got["world/region/r.1.0.mca"] != "new region" {
		t.Errorf("zip entries = %v, want world/region/r.1.0.mca from the live world", got)
	}
	if got["world/level.dat"] != "running" {
		t.Errorf("level.dat = %q, want the live copy", got["world/level.dat"])
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func TestSyncPackChangeSavesOldWorldAndStartsNew(t *testing.T) {
	h, root := running(t, "")
	writeFile(t, filepath.Join(root, "data", "world", "level.dat"), "old pack world")
	writeFile(t, filepath.Join(root, "data", "mods", "old.jar"), "old")

	files := map[string][]byte{"mods/new.jar": []byte("new")}
	other := pack(1, files, "1.21.1")
	other.PackID = "otherpk1"
	src := &fakeSource{manifests: map[int]manifest.Manifest{1: other}, latest: 1}
	addBlobs(src, files)
	h.Source = src

	s, err := h.Sync(context.Background(), "otherpk1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if s.PackID != "otherpk1" || s.World != "" {
		t.Errorf("state = %+v, want new pack with the default world", s)
	}
	if exists(filepath.Join(root, "data", "world")) {
		t.Error("old pack's world still live for the new pack")
	}
	if !exists(filepath.Join(root, "worlds", "xgcqe8qo", "world", "level.dat")) {
		t.Error("old pack's world was not saved under the old pack")
	}
}

func TestSyncPackChangeLoadsNewPacksSavedWorld(t *testing.T) {
	h, root := running(t, "")
	writeFile(t, filepath.Join(root, "worlds", "otherpk1", "Survival", "level.dat"), "saved")
	files := map[string][]byte{"mods/new.jar": []byte("new")}
	other := pack(1, files, "1.21.1")
	other.PackID = "otherpk1"
	src := &fakeSource{manifests: map[int]manifest.Manifest{1: other}, latest: 1}
	addBlobs(src, files)
	h.Source = src

	s, err := h.Sync(context.Background(), "otherpk1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if s.World != "Survival" || !exists(filepath.Join(root, "data", "Survival", "level.dat")) {
		t.Errorf("saved world not loaded: state %+v", s)
	}
}

func TestAgentWorldUploadListAndDownload(t *testing.T) {
	h, root := running(t, "")
	a := &Agent{Host: h, HostID: "mbp2015", Name: "x", URL: "http://x", Token: agentToken}
	srv := newTestServer(t, a)

	body, _ := os.ReadFile(makeZip(t, worldFiles("Skyblock/")))
	put := func(path string, data []byte) *http.Response {
		req, _ := http.NewRequest(http.MethodPut, srv.URL+path, bytes.NewReader(data))
		req.Header.Set("Authorization", "Bearer "+agentToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	if resp := put("/api/worlds/Skyblock", body); resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload: %d", resp.StatusCode)
	}
	if resp := put("/api/worlds/Skyblock", body); resp.StatusCode != http.StatusConflict {
		t.Errorf("second upload without overwrite: %d, want 409", resp.StatusCode)
	}
	if resp := put("/api/worlds/Skyblock?overwrite=1", body); resp.StatusCode != http.StatusCreated {
		t.Errorf("overwrite: %d, want 201", resp.StatusCode)
	}
	if resp := put("/api/worlds/Bad", []byte("not a zip")); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("not a zip: %d, want 422", resp.StatusCode)
	}
	if resp := put("/api/worlds/Skyblock", []byte("x")); resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusConflict {
		t.Errorf("unexpected status %d", resp.StatusCode)
	}

	list := call(t, srv, http.MethodGet, "/api/worlds", "", nil)
	var out struct {
		Active string      `json:"active"`
		Worlds []WorldInfo `json:"worlds"`
	}
	json.NewDecoder(list.Body).Decode(&out)
	if out.Active != "world" || len(out.Worlds) != 1 || out.Worlds[0].Name != "Skyblock" {
		t.Errorf("list = %+v", out)
	}

	dl := call(t, srv, http.MethodGet, "/api/worlds/Skyblock/download", "", nil)
	if dl.StatusCode != http.StatusOK || dl.Header.Get("Content-Type") != "application/zip" {
		t.Errorf("download: %d %s", dl.StatusCode, dl.Header.Get("Content-Type"))
	}
	if miss := call(t, srv, http.MethodGet, "/api/worlds/Missing/download", "", nil); miss.StatusCode != http.StatusNotFound {
		t.Errorf("missing download: %d, want 404", miss.StatusCode)
	}
	_ = root
}

func TestDeleteWorldBacksUpThenRemoves(t *testing.T) {
	h, root := running(t, "")
	if err := h.ImportWorld("Old", makeZip(t, worldFiles("")), false); err != nil {
		t.Fatal(err)
	}
	if err := h.DeleteWorld("Old"); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(root, "worlds", "xgcqe8qo", "Old")) {
		t.Error("saved folder still there after delete")
	}
	backups, _ := os.ReadDir(filepath.Join(root, "backups"))
	if len(backups) != 1 || !strings.HasSuffix(backups[0].Name(), "__xgcqe8qo__before-swap__Old.tar.gz") {
		t.Errorf("backups = %v, want one before-swap archive of Old", backups)
	}
}

func TestDeleteWorldRefusesActiveAndMissing(t *testing.T) {
	h, root := running(t, "live")
	writeFile(t, filepath.Join(root, "data", "live", "level.dat"), "x")
	if err := h.DeleteWorld("live"); !errors.Is(err, ErrWorldActive) {
		t.Errorf("active world: %v, want ErrWorldActive", err)
	}
	if !exists(filepath.Join(root, "data", "live", "level.dat")) {
		t.Error("active world was touched")
	}
	if err := h.DeleteWorld("Missing"); !errors.Is(err, ErrNoWorld) {
		t.Errorf("missing world: %v, want ErrNoWorld", err)
	}
	if err := h.DeleteWorld("../escape"); err == nil {
		t.Error("bad name: want error")
	}
}

func TestDeleteWorldKeepsWorldWhenBackupFails(t *testing.T) {
	h, root := running(t, "")
	if err := h.ImportWorld("Keep", makeZip(t, worldFiles("")), false); err != nil {
		t.Fatal(err)
	}
	// A file where the backups folder should be makes the backup fail.
	writeFile(t, filepath.Join(root, "backups"), "not a folder")
	if err := h.DeleteWorld("Keep"); err == nil {
		t.Fatal("want the backup error")
	}
	if !exists(filepath.Join(root, "worlds", "xgcqe8qo", "Keep", "level.dat")) {
		t.Error("world deleted although its backup failed")
	}
}

func TestAgentWorldDelete(t *testing.T) {
	h, root := running(t, "")
	if err := h.ImportWorld("Old", makeZip(t, worldFiles("")), false); err != nil {
		t.Fatal(err)
	}
	a := &Agent{Host: h, HostID: "mbp2015", Name: "x", URL: "http://x", Token: agentToken}
	srv := newTestServer(t, a)

	if resp := call(t, srv, http.MethodDelete, "/api/worlds/Old", "", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no token: %d, want 401", resp.StatusCode)
	}
	if resp := call(t, srv, http.MethodDelete, "/api/worlds/Missing", agentToken, nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("missing: %d, want 404", resp.StatusCode)
	}
	if resp := call(t, srv, http.MethodDelete, "/api/worlds/world", agentToken, nil); resp.StatusCode != http.StatusConflict {
		t.Errorf("running world: %d, want 409", resp.StatusCode)
	}
	if resp := call(t, srv, http.MethodDelete, "/api/worlds/.hidden", agentToken, nil); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad name: %d, want 400", resp.StatusCode)
	}
	resp := call(t, srv, http.MethodDelete, "/api/worlds/Old", agentToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete: %d, want 200", resp.StatusCode)
	}
	var body map[string]string
	json.NewDecoder(resp.Body).Decode(&body)
	if body["deleted"] != "Old" {
		t.Errorf("body = %v", body)
	}
	if exists(filepath.Join(root, "worlds", "xgcqe8qo", "Old")) {
		t.Error("world still saved after delete")
	}
}

func TestAgentWorldDeleteActiveIsConflict(t *testing.T) {
	h, root := running(t, "live")
	writeFile(t, filepath.Join(root, "worlds", "xgcqe8qo", "live", "level.dat"), "x")
	a := &Agent{Host: h, HostID: "mbp2015", Name: "x", URL: "http://x", Token: agentToken}
	srv := newTestServer(t, a)
	if resp := call(t, srv, http.MethodDelete, "/api/worlds/live", agentToken, nil); resp.StatusCode != http.StatusConflict {
		t.Errorf("active world: %d, want 409", resp.StatusCode)
	}
	if !exists(filepath.Join(root, "worlds", "xgcqe8qo", "live", "level.dat")) {
		t.Error("active world's saved copy was deleted")
	}
}
