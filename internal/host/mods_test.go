package host

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// modPack sets up a host whose running pack has two mods and one config file.
func modPack(t *testing.T) (*Host, *fakeSource, string) {
	t.Helper()
	files := map[string][]byte{
		"mods/keep.jar":         []byte("keep"),
		"mods/softimprints.jar": []byte("client only"),
		"config/c.toml":         []byte("c"),
	}
	m := pack(1, files, "1.21.1")
	src := &fakeSource{manifests: map[int]manifest.Manifest{1: m}, latest: 1}
	addBlobs(src, files)
	root := t.TempDir()
	h := &Host{Cfg: DefaultConfig(root), Source: src, Runner: &fakeRunner{}}
	if _, err := h.Sync(context.Background(), "xgcqe8qo", 1); err != nil {
		t.Fatal(err)
	}
	return h, src, root
}

func TestExcludeAndApplyRemovesTheJar(t *testing.T) {
	h, _, root := modPack(t)
	if !exists(filepath.Join(root, "data", "mods", "softimprints.jar")) {
		t.Fatal("setup: mod not installed")
	}
	if err := h.SetExcluded("mods/softimprints.jar", true); err != nil {
		t.Fatal(err)
	}
	_, mods, err := h.ListMods()
	if err != nil {
		t.Fatal(err)
	}
	excluded := map[string]bool{}
	for _, m := range mods {
		excluded[m.Name] = m.Excluded
	}
	if !excluded["softimprints.jar"] || excluded["keep.jar"] {
		t.Errorf("excluded flags = %v", excluded)
	}

	// Applying means syncing the same version again: the excluded jar goes away.
	if _, err := h.Sync(context.Background(), "xgcqe8qo", 1); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(root, "data", "mods", "softimprints.jar")) {
		t.Error("excluded jar still installed after apply")
	}
	if !exists(filepath.Join(root, "data", "mods", "keep.jar")) {
		t.Error("kept jar missing after apply")
	}

	// Including it again brings it back.
	if err := h.SetExcluded("mods/softimprints.jar", false); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Sync(context.Background(), "xgcqe8qo", 1); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(root, "data", "mods", "softimprints.jar")) {
		t.Error("re-included jar not installed after apply")
	}
}

func TestSetExcludedRejectsUnknownAndNonMods(t *testing.T) {
	h, _, _ := modPack(t)
	for _, p := range []string{"mods/nope.jar", "config/c.toml", "../mods/x.jar", "options.txt"} {
		if err := h.SetExcluded(p, true); err == nil {
			t.Errorf("SetExcluded(%q): want error", p)
		}
	}
}

func TestModsEndpointsAndAuth(t *testing.T) {
	h, _, _ := modPack(t)
	a := &Agent{Host: h, HostID: "mbp2015", Name: "x", URL: "http://x", Token: agentToken}
	srv := newTestServer(t, a)

	list := call(t, srv, http.MethodGet, "/api/mods", "", nil)
	var out struct {
		Mods []HostMod `json:"mods"`
	}
	json.NewDecoder(list.Body).Decode(&out)
	if len(out.Mods) != 2 {
		t.Fatalf("mods = %+v, want the two mods", out.Mods)
	}

	if resp := call(t, srv, http.MethodPost, "/api/mods/exclude", "", map[string]any{"path": "mods/keep.jar", "excluded": true}); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("exclude without token: %d, want 401", resp.StatusCode)
	}
	if resp := call(t, srv, http.MethodPost, "/api/mods/exclude", agentToken, map[string]any{"path": "mods/keep.jar", "excluded": true}); resp.StatusCode != http.StatusOK {
		t.Errorf("exclude: %d, want 200", resp.StatusCode)
	}
	data, _ := os.ReadFile(filepath.Join(h.Cfg.Root, "excludes", "xgcqe8qo.json"))
	if !bytes.Contains(data, []byte("mods/keep.jar")) {
		t.Errorf("excludes file = %s", data)
	}
	if !strings.Contains(string(data), "paths") {
		t.Errorf("excludes file has no paths key: %s", data)
	}
}
