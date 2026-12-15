package desktop

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// worldHost records world calls and answers like the host agent.
type worldHost struct {
	mu      sync.Mutex
	calls   []string
	zipBody []byte
	status  int
}

func (wh *worldHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	wh.mu.Lock()
	defer wh.mu.Unlock()
	auth := r.Header.Get("Authorization")
	call := r.Method + " " + r.URL.RequestURI() + " auth=" + auth
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/worlds":
		wh.calls = append(wh.calls, call)
		json.NewEncoder(w).Encode(map[string]any{"pack_id": "xgcqe8qo", "active": "world", "worlds": []map[string]any{{"name": "Skyblock", "size_bytes": 10, "active": false}}})
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/worlds/"):
		body, _ := io.ReadAll(r.Body)
		wh.calls = append(wh.calls, call)
		wh.zipBody = body
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"name":"x"}`))
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/activate"):
		wh.calls = append(wh.calls, call)
		w.WriteHeader(http.StatusAccepted)
	default:
		wh.calls = append(wh.calls, call)
		http.Error(w, "nope", http.StatusNotFound)
	}
}

func TestHostWorldListAndActivate(t *testing.T) {
	r := newRig(t)
	wh := &worldHost{}
	hostSrv := httptest.NewServer(wh)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)

	list, err := r.svc.HostWorldList(r.ctx, "mbp2015")
	if err != nil {
		t.Fatal(err)
	}
	if list.Active != "world" || len(list.Worlds) != 1 || list.Worlds[0].Name != "Skyblock" {
		t.Errorf("list = %+v", list)
	}
	if err := r.svc.HostActivate(r.ctx, "mbp2015", "Skyblock Adventure"); err != nil {
		t.Fatal(err)
	}
	wh.mu.Lock()
	defer wh.mu.Unlock()
	if len(wh.calls) != 3 || wh.calls[1] != "GET /api/backups auth=" {
		t.Fatalf("calls = %v, want worlds and backups reads, then the activate", wh.calls)
	}
	if !strings.HasPrefix(wh.calls[0], "GET /api/worlds auth=") || wh.calls[0] != "GET /api/worlds auth=" {
		t.Errorf("reads should send no token: %q", wh.calls[0])
	}
	if want := "POST /api/worlds/Skyblock%20Adventure/activate auth=Bearer " + testToken; wh.calls[2] != want {
		t.Errorf("activate call = %q, want %q", wh.calls[2], want)
	}
}

func TestLocalWorldsListsOnlyWorldFolders(t *testing.T) {
	r := newRig(t)
	r.addLocalCF("pack-a", nil)
	dir := filepath.Join(r.subCF, "pack-a")
	writeFiles(t, dir, map[string]string{
		"saves/Survival/level.dat": "x",
		"saves/Empty/readme.txt":   "x",
	})
	list, err := r.svc.LocalWorlds("curseforge/pack-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0] != "Survival" {
		t.Errorf("worlds = %v, want [Survival]", list)
	}
}

func TestHostUploadWorldStreamsZip(t *testing.T) {
	r := newRig(t)
	r.addLocalCF("pack-a", nil)
	writeFiles(t, filepath.Join(r.subCF, "pack-a"), map[string]string{
		"saves/Survival/level.dat":        "lvl",
		"saves/Survival/region/r.0.0.mca": "reg",
	})
	wh := &worldHost{}
	hostSrv := httptest.NewServer(wh)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)

	if err := r.svc.HostUploadWorld(r.ctx, "mbp2015", "curseforge/pack-a", "Survival", "Survival copy"); err != nil {
		t.Fatal(err)
	}
	wh.mu.Lock()
	defer wh.mu.Unlock()
	if len(wh.calls) != 1 || !strings.HasPrefix(wh.calls[0], "PUT /api/worlds/Survival%20copy") {
		t.Fatalf("calls = %v", wh.calls)
	}
	zr, err := zip.NewReader(bytes.NewReader(wh.zipBody), int64(len(wh.zipBody)))
	if err != nil {
		t.Fatalf("uploaded body is not a zip: %v", err)
	}
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	if !names["Survival copy/level.dat"] || !names["Survival copy/region/r.0.0.mca"] {
		t.Errorf("zip entries = %v", names)
	}
}

func TestHostUploadRefusesWhileMinecraftRuns(t *testing.T) {
	r := newRig(t)
	r.minecraft = true
	r.addLocalCF("pack-a", nil)
	writeFiles(t, filepath.Join(r.subCF, "pack-a"), map[string]string{"saves/Survival/level.dat": "lvl"})
	wh := &worldHost{}
	hostSrv := httptest.NewServer(wh)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)

	err := r.svc.HostUploadWorld(r.ctx, "mbp2015", "curseforge/pack-a", "Survival", "S")
	if err == nil || !strings.Contains(err.Error(), "close Minecraft") {
		t.Errorf("err = %v, want the Minecraft-running refusal", err)
	}
	wh.mu.Lock()
	defer wh.mu.Unlock()
	if len(wh.calls) != 0 {
		t.Errorf("host was called: %v", wh.calls)
	}
}
