package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

const replicaPackID = "r7k2m4"

// primaryFixture is a primary server served over HTTP. blobGets counts blob downloads.
type primaryFixture struct {
	env      *env
	ts       *httptest.Server
	blobGets atomic.Int64
}

func newPrimaryFixture(t *testing.T) *primaryFixture {
	t.Helper()
	p := &primaryFixture{env: newEnv(t, 0)}
	p.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/blobs/") {
			p.blobGets.Add(1)
		}
		p.env.srv.ServeHTTP(w, r)
	}))
	t.Cleanup(p.ts.Close)
	return p
}

// newReplicaEnv returns a replica of the primary at url, with its own data directory.
func newReplicaEnv(t *testing.T, url string) *env {
	t.Helper()
	srv, err := New(Config{
		DataDir:   t.TempDir(),
		ReplicaOf: url,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return &env{t: t, srv: srv}
}

// publishReplicaPack publishes a manifest of the given files as the next version on the primary.
func publishReplicaPack(t *testing.T, e *env, files ...manifest.File) {
	t.Helper()
	m := manifest.Manifest{
		PackID:      replicaPackID,
		Name:        "Mirror Test",
		Launcher:    manifest.LauncherModrinth,
		Minecraft:   "1.20.1",
		Loader:      manifest.Loader{Type: "fabric", Version: "0.16.9"},
		PublishedBy: "builder-pc",
		Files:       files,
	}
	if rec := e.do(http.MethodPost, "/api/packs/"+replicaPackID+"/versions", testToken, manifestJSON(t, m)); rec.Code != http.StatusCreated {
		t.Fatalf("publish: status %d: %s", rec.Code, rec.Body)
	}
}

func syncReplica(t *testing.T, r *env) {
	t.Helper()
	if err := r.srv.SyncReplica(context.Background()); err != nil {
		t.Fatalf("sync: %v", err)
	}
}

func getJSON(t *testing.T, e *env, path string, v any) {
	t.Helper()
	rec := e.do(http.MethodGet, path, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: status %d: %s", path, rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
		t.Fatal(err)
	}
}

func TestReplicaMirrorsPackAndSkipsKnownBlobs(t *testing.T) {
	p := newPrimaryFixture(t)
	jar := []byte("create jar")
	cfg := []byte("options")
	jarSHA := p.env.upload(jar)
	cfgSHA := p.env.upload(cfg)
	publishReplicaPack(t, p.env, manifest.File{Path: "mods/create.jar", SHA256: jarSHA, Size: int64(len(jar))})
	publishReplicaPack(t, p.env,
		manifest.File{Path: "mods/create.jar", SHA256: jarSHA, Size: int64(len(jar))},
		manifest.File{Path: "options.txt", SHA256: cfgSHA, Size: int64(len(cfg))})

	r := newReplicaEnv(t, p.ts.URL)
	syncReplica(t, r)

	if got := p.blobGets.Load(); got != 2 {
		t.Fatalf("first sync fetched %d blobs, want 2", got)
	}
	for _, sha := range []string{jarSHA, cfgSHA} {
		if rec := r.do(http.MethodGet, "/api/blobs/"+sha, "", nil); rec.Code != http.StatusOK {
			t.Fatalf("replica blob %s: status %d", sha, rec.Code)
		}
	}
	var versions []VersionSummary
	getJSON(t, r, "/api/packs/"+replicaPackID+"/versions", &versions)
	if len(versions) != 2 {
		t.Fatalf("replica has %d versions, want 2", len(versions))
	}
	var latest manifest.Manifest
	getJSON(t, r, "/api/packs/"+replicaPackID+"/versions/latest", &latest)
	if latest.Version != 2 || len(latest.Files) != 2 {
		t.Fatalf("latest on replica: version %d with %d files, want 2 and 2", latest.Version, len(latest.Files))
	}

	// Nothing new on the primary: the second sync must not download any blob.
	before := p.blobGets.Load()
	syncReplica(t, r)
	if got := p.blobGets.Load() - before; got != 0 {
		t.Fatalf("second sync fetched %d blobs, want 0", got)
	}
}

func TestReplicaRejectsBlobWithWrongHash(t *testing.T) {
	p := newPrimaryFixture(t)
	good := []byte("the real jar")
	sha := sha(good)
	// Corrupt the primary's copy: the file at the hash's path holds other bytes.
	if err := os.MkdirAll(filepath.Dir(p.env.srv.blobPath(sha)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.env.srv.blobPath(sha), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	publishReplicaPack(t, p.env, manifest.File{Path: "mods/create.jar", SHA256: sha, Size: int64(len(good))})

	r := newReplicaEnv(t, p.ts.URL)
	if err := r.srv.SyncReplica(context.Background()); err == nil {
		t.Fatal("sync with a corrupt blob succeeded, want an error")
	}
	if _, err := os.Stat(filepath.Join(r.srv.packDir(replicaPackID), "1.json")); err == nil {
		t.Fatal("manifest was written although its blob failed the hash check")
	}
	if _, err := os.Stat(r.srv.blobPath(sha)); err == nil {
		t.Fatal("corrupt blob was stored on the replica")
	}
	if rec := r.do(http.MethodGet, "/api/packs/"+replicaPackID+"/versions/latest", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("latest on replica: status %d, want 404", rec.Code)
	}
}

func TestReplicaUnsharesRemovedPack(t *testing.T) {
	p := newPrimaryFixture(t)
	jar := p.env.upload([]byte("create jar"))
	publishReplicaPack(t, p.env, manifest.File{Path: "mods/create.jar", SHA256: jar, Size: 10})

	r := newReplicaEnv(t, p.ts.URL)
	syncReplica(t, r)
	var packs []PackSummary
	getJSON(t, r, "/api/packs", &packs)
	if len(packs) != 1 {
		t.Fatalf("replica lists %d packs after first sync, want 1", len(packs))
	}

	if rec := p.env.do(http.MethodDelete, "/api/packs/"+replicaPackID, testToken, nil); rec.Code != http.StatusOK {
		t.Fatalf("unshare on primary: status %d: %s", rec.Code, rec.Body)
	}
	syncReplica(t, r)

	getJSON(t, r, "/api/packs", &packs)
	if len(packs) != 0 {
		t.Fatalf("replica still lists %d packs after the primary unshared it", len(packs))
	}
	var unshared []UnsharedPack
	getJSON(t, r, "/api/unshared", &unshared)
	if len(unshared) != 1 || unshared[0].PackID != replicaPackID {
		t.Fatalf("replica unshared list = %+v, want the removed pack", unshared)
	}
}

func TestReplicaRefusesWrites(t *testing.T) {
	p := newPrimaryFixture(t)
	jar := p.env.upload([]byte("create jar"))
	publishReplicaPack(t, p.env, manifest.File{Path: "mods/create.jar", SHA256: jar, Size: 10})
	r := newReplicaEnv(t, p.ts.URL)
	syncReplica(t, r)

	// A PC and a host on the primary, so the replica has records to read.
	if rec := p.env.do(http.MethodPut, "/api/pcs/"+pcA, testToken, pcReport("Desk", oneInstance(replicaPackID))); rec.Code != http.StatusOK {
		t.Fatalf("PUT PC on primary: status %d", rec.Code)
	}
	hostBody := []byte(`{"name":"Host One","url":"https://example.test:25565","state":"idle"}`)
	if rec := p.env.do(http.MethodPut, "/api/hosts/host-one", testToken, hostBody); rec.Code != http.StatusOK {
		t.Fatalf("PUT host on primary: status %d", rec.Code)
	}
	syncReplica(t, r)

	writes := []struct {
		name, method, path string
		body               []byte
	}{
		{"publish", http.MethodPost, "/api/packs/" + replicaPackID + "/versions", manifestJSON(t, manifest.Manifest{PackID: replicaPackID})},
		{"unshare", http.MethodDelete, "/api/packs/" + replicaPackID, nil},
		{"upload blob", http.MethodPost, "/api/blobs/" + jar, []byte("create jar")},
		{"put pc", http.MethodPut, "/api/pcs/" + pcB, pcReport("Other", oneInstance(""))},
		{"put mods", http.MethodPut, "/api/pcs/" + pcA + "/mods/" + skyblockKey, modsBody(t, testHash, 1)},
		{"create request", http.MethodPost, "/api/requests", []byte(`{"pc_id":"` + pcA + `","instance":"curseforge/Skyblock","requested_by":"x"}`)},
		{"patch request", http.MethodPatch, "/api/requests/req-1", []byte(`{"status":"done"}`)},
		{"put host", http.MethodPut, "/api/hosts/host-two", hostBody},
		{"put description", http.MethodPut, "/api/packs/" + replicaPackID + "/description", []byte(`{"text":"x","author":"x"}`)},
		{"post comment", http.MethodPost, "/api/packs/" + replicaPackID + "/comments", []byte(`{"text":"x","author":"x"}`)},
		{"delete comment", http.MethodDelete, "/api/packs/" + replicaPackID + "/comments/1", nil},
	}
	for _, w := range writes {
		for _, token := range []string{"", testToken} {
			rec := r.do(w.method, w.path, token, w.body)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("%s (token %q): status %d, want 503", w.name, token, rec.Code)
			}
			var got map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got["error"] != replicaReadOnlyMsg {
				t.Fatalf("%s: body %s", w.name, rec.Body)
			}
		}
	}

	// Reads still work from the mirrored data.
	var packs []PackSummary
	getJSON(t, r, "/api/packs", &packs)
	if len(packs) != 1 {
		t.Fatalf("replica lists %d packs, want 1", len(packs))
	}
	if rec := r.do(http.MethodGet, "/api/blobs/"+jar, "", nil); rec.Code != http.StatusOK {
		t.Fatalf("blob read on replica: status %d", rec.Code)
	}
	var pcs []PCRecord
	getJSON(t, r, "/api/pcs", &pcs)
	if len(pcs) != 1 || pcs[0].PCID != pcA {
		t.Fatalf("replica PCs = %+v, want the mirrored PC", pcs)
	}
	var hosts []HostRecord
	getJSON(t, r, "/api/hosts", &hosts)
	if len(hosts) != 1 || hosts[0].HostID != "host-one" {
		t.Fatalf("replica hosts = %+v, want the mirrored host", hosts)
	}
}

func TestReplicaStatusEndpoint(t *testing.T) {
	p := newPrimaryFixture(t)
	jar := p.env.upload([]byte("create jar"))
	publishReplicaPack(t, p.env, manifest.File{Path: "mods/create.jar", SHA256: jar, Size: 10})

	t.Run("not a replica is 404", func(t *testing.T) {
		e := newEnv(t, 0)
		if rec := e.do(http.MethodGet, "/api/replica", "", nil); rec.Code != http.StatusNotFound {
			t.Fatalf("status %d, want 404", rec.Code)
		}
	})

	r := newReplicaEnv(t, p.ts.URL)
	type status struct {
		Primary   string  `json:"primary"`
		LastSync  *string `json:"last_sync"`
		LastError string  `json:"last_error"`
		Packs     int     `json:"packs"`
	}
	var st status
	getJSON(t, r, "/api/replica", &st)
	if st.LastSync != nil || st.Packs != 0 || st.Primary != p.ts.URL {
		t.Fatalf("before any sync: %+v", st)
	}

	syncReplica(t, r)
	getJSON(t, r, "/api/replica", &st)
	if st.LastSync == nil || st.LastError != "" || st.Packs != 1 || st.Primary != p.ts.URL {
		t.Fatalf("after sync: %+v", st)
	}

	// With the primary down, the last sync stays and the error is reported.
	p.ts.Close()
	if err := r.srv.SyncReplica(context.Background()); err == nil {
		t.Fatal("sync against a closed primary succeeded")
	}
	getJSON(t, r, "/api/replica", &st)
	if st.LastSync == nil || st.LastError == "" || st.Packs != 1 {
		t.Fatalf("after failed sync: %+v", st)
	}
}

func TestReplicaOfMustBeURL(t *testing.T) {
	if _, err := New(Config{DataDir: t.TempDir(), ReplicaOf: "packshare.example.test:8765"}); err == nil {
		t.Fatal("New accepted a replica-of without a scheme")
	}
}
