package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

const unsharePackID = "k3x9q2"

// publishTestPack publishes one version of the test pack.
func publishTestPack(t *testing.T, e *env, jar string, note string) {
	t.Helper()
	m := manifest.Manifest{
		PackID:      unsharePackID,
		Name:        "Skyblock Adventure",
		Launcher:    manifest.LauncherModrinth,
		Minecraft:   "1.20.1",
		Loader:      manifest.Loader{Type: "fabric", Version: "0.16.9"},
		Note:        note,
		PublishedBy: "builder-pc",
		Files:       []manifest.File{{Path: "mods/create.jar", SHA256: jar, Size: 10}},
	}
	if rec := e.do(http.MethodPost, "/api/packs/"+unsharePackID+"/versions", testToken, manifestJSON(t, m)); rec.Code != http.StatusCreated {
		t.Fatalf("publish: status %d: %s", rec.Code, rec.Body)
	}
}

// unsharedEntries returns the GET /api/unshared list.
func unsharedEntries(t *testing.T, e *env) []UnsharedPack {
	t.Helper()
	rec := e.do(http.MethodGet, "/api/unshared", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/unshared: status %d: %s", rec.Code, rec.Body)
	}
	var list []UnsharedPack
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	return list
}

func TestUnsharePack(t *testing.T) {
	e := newEnv(t, 0)
	jar := e.upload([]byte("create jar"))
	publishTestPack(t, e, jar, "first")
	publishTestPack(t, e, jar, "added Create")
	deletePath := "/api/packs/" + unsharePackID

	t.Run("token required", func(t *testing.T) {
		if rec := e.do(http.MethodDelete, deletePath, "", nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("no token: status %d, want 401", rec.Code)
		}
		if rec := e.do(http.MethodDelete, deletePath, "nope", nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("wrong token: status %d, want 401", rec.Code)
		}
		if rec := e.do(http.MethodGet, "/api/packs/"+unsharePackID+"/versions/latest", "", nil); rec.Code != http.StatusOK {
			t.Fatalf("pack vanished after refused delete: status %d", rec.Code)
		}
	})

	t.Run("unknown pack", func(t *testing.T) {
		if rec := e.do(http.MethodDelete, "/api/packs/nobody-here", testToken, nil); rec.Code != http.StatusNotFound {
			t.Fatalf("unknown pack: status %d, want 404", rec.Code)
		}
		if rec := e.do(http.MethodDelete, "/api/packs/BAD_ID", testToken, nil); rec.Code != http.StatusNotFound {
			t.Fatalf("invalid pack id: status %d, want 404", rec.Code)
		}
	})

	var unsharedAt time.Time
	t.Run("moves, does not delete", func(t *testing.T) {
		before := time.Now().Add(-time.Second)
		rec := e.do(http.MethodDelete, deletePath, testToken, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("unshare: status %d: %s", rec.Code, rec.Body)
		}
		var got UnsharedPack
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.PackID != unsharePackID || got.Name != "Skyblock Adventure" || got.Launcher != manifest.LauncherModrinth {
			t.Fatalf("unshare response = %+v", got)
		}
		if got.UnsharedAt.Before(before) {
			t.Fatalf("unshared_at %v is not recent", got.UnsharedAt)
		}
		unsharedAt = got.UnsharedAt

		if _, err := os.Stat(e.srv.packDir(unsharePackID)); !os.IsNotExist(err) {
			t.Fatalf("pack folder still in packs/: %v", err)
		}
		dst := filepath.Join(e.srv.dir, "unshared", unsharePackID+"-"+strconv.FormatInt(got.UnsharedAt.Unix(), 10))
		for _, n := range []string{"1.json", "2.json"} {
			if _, err := os.Stat(filepath.Join(dst, n)); err != nil {
				t.Fatalf("%s not kept under unshared/: %v", n, err)
			}
		}
		if _, err := os.Stat(e.srv.blobPath(jar)); err != nil {
			t.Fatalf("blob was removed: %v", err)
		}

		select {
		case p := <-e.notifier.unshared:
			if p.PackID != unsharePackID || p.Name != "Skyblock Adventure" {
				t.Fatalf("notifier got %+v", p)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("notifier was not called")
		}
	})

	t.Run("gone from the list and manifests", func(t *testing.T) {
		rec := e.do(http.MethodGet, "/api/packs", "", nil)
		if strings.Contains(rec.Body.String(), unsharePackID) {
			t.Fatalf("unshared pack still listed: %s", rec.Body)
		}
		for _, path := range []string{"/api/packs/" + unsharePackID + "/versions/latest", "/api/packs/" + unsharePackID + "/versions/1"} {
			if rec := e.do(http.MethodGet, path, "", nil); rec.Code != http.StatusNotFound {
				t.Fatalf("GET %s: status %d, want 404", path, rec.Code)
			}
		}
	})

	t.Run("listed as unshared", func(t *testing.T) {
		list := unsharedEntries(t, e)
		if len(list) != 1 || list[0].PackID != unsharePackID || list[0].Name != "Skyblock Adventure" ||
			list[0].Launcher != manifest.LauncherModrinth || !list[0].UnsharedAt.Equal(unsharedAt) {
			t.Fatalf("unshared list = %+v", list)
		}
	})

	t.Run("entries older than 30 days are not listed", func(t *testing.T) {
		old := time.Now().Add(-31 * 24 * time.Hour).Unix()
		dir := filepath.Join(e.srv.dir, "unshared", "old-pack-"+strconv.FormatInt(old, 10))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		if err := os.WriteFile(filepath.Join(dir, "1.json"), []byte(`{"pack_id":"old-pack","name":"Old"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, u := range unsharedEntries(t, e) {
			if u.PackID == "old-pack" {
				t.Fatalf("pack unshared 31 days ago is listed: %+v", u)
			}
		}
	})

	t.Run("publishing again starts at version 1", func(t *testing.T) {
		publishTestPack(t, e, jar, "shared again")
		rec := e.do(http.MethodGet, "/api/packs/"+unsharePackID+"/versions/latest", "", nil)
		var m manifest.Manifest
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &m) != nil || m.Version != 1 || m.Note != "shared again" {
			t.Fatalf("re-share: status %d body %s", rec.Code, rec.Body)
		}
		<-e.notifier.got

		// Unsharing again in the same second must not overwrite the first copy.
		if rec := e.do(http.MethodDelete, deletePath, testToken, nil); rec.Code != http.StatusOK {
			t.Fatalf("second unshare: status %d", rec.Code)
		}
		<-e.notifier.unshared
		count := 0
		for _, u := range unsharedEntries(t, e) {
			if u.PackID == unsharePackID {
				count++
			}
		}
		if count != 2 {
			t.Fatalf("entries for %s = %d, want 2", unsharePackID, count)
		}
	})
}
