package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// testHash is a valid mods_hash for tests that do not care about its value.
const testHash = "0000000000000000000000000000000000000000000000000000000000000001"

// skyblockKey is the instance key of oneInstance("") on a CurseForge PC.
var skyblockKey = manifest.InstanceKey("curseforge", "Skyblock")

func modsBody(t *testing.T, hash string, n int) []byte {
	t.Helper()
	body := ModsBody{ModsHash: hash, Mods: []ModEntry{}}
	for i := 0; i < n; i++ {
		body.Mods = append(body.Mods, ModEntry{Name: fmt.Sprintf("Mod %d", i), File: fmt.Sprintf("mod-%d.jar", i), Kind: "mod"})
	}
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func putInventory(t *testing.T, e *env, pc string, instances ...PCInstance) {
	t.Helper()
	rec := e.do(http.MethodPut, "/api/pcs/"+pc, testToken, pcReport("Example Desk", instances...))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT inventory: status %d: %s", rec.Code, rec.Body)
	}
}

func TestPutModsStoresAndServes(t *testing.T) {
	e := newEnv(t, 0)
	inst := oneInstance("")
	putInventory(t, e, pcA, inst)

	body := modsBody(t, testHash, 2)
	rec := e.do(http.MethodPut, "/api/pcs/"+pcA+"/mods/"+skyblockKey, testToken, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT mods: status %d: %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(filepath.Join(e.srv.dir, "pcs", pcA, "mods", skyblockKey+".json")); err != nil {
		t.Fatalf("list not stored: %v", err)
	}

	got := e.do(http.MethodGet, "/api/pcs/"+pcA+"/mods/"+skyblockKey, "", nil)
	if got.Code != http.StatusOK {
		t.Fatalf("GET mods: status %d: %s", got.Code, got.Body)
	}
	var mods ModsBody
	if err := json.Unmarshal(got.Body.Bytes(), &mods); err != nil {
		t.Fatal(err)
	}
	if mods.ModsHash != testHash || len(mods.Mods) != 2 || mods.Mods[1].File != "mod-1.jar" {
		t.Errorf("served %+v", mods)
	}

	// The next inventory reports which hash the server holds for the instance.
	list := listPCs(t, e)
	if len(list) != 1 || list[0].Instances[0].ModsStoredHash != testHash {
		t.Errorf("stored hash not reported: %+v", list)
	}
}

func TestGetModsUnknownIsNotFound(t *testing.T) {
	e := newEnv(t, 0)
	for _, path := range []string{
		"/api/pcs/" + pcA + "/mods/" + skyblockKey,
		"/api/pcs/BAD/mods/" + skyblockKey,
		"/api/pcs/" + pcA + "/mods/nothex",
	} {
		if rec := e.do(http.MethodGet, path, "", nil); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: status %d, want 404", path, rec.Code)
		}
	}
}

func TestPutModsRejects(t *testing.T) {
	e := newEnv(t, 0)
	putInventory(t, e, pcA, oneInstance(""))
	good := modsBody(t, testHash, 1)
	cases := []struct {
		name   string
		path   string
		token  string
		body   []byte
		status int
	}{
		{"no token", "/api/pcs/" + pcA + "/mods/" + skyblockKey, "", good, http.StatusUnauthorized},
		{"bad pc id", "/api/pcs/BAD/mods/" + skyblockKey, testToken, good, http.StatusBadRequest},
		{"bad key", "/api/pcs/" + pcA + "/mods/ABCDEF0123456789", testToken, good, http.StatusBadRequest},
		{"bad hash", "/api/pcs/" + pcA + "/mods/" + skyblockKey, testToken, modsBody(t, "xyz", 1), http.StatusBadRequest},
		{"bad kind", "/api/pcs/" + pcA + "/mods/" + skyblockKey, testToken,
			[]byte(`{"mods_hash":"` + testHash + `","mods":[{"file":"a.jar","kind":"plugin"}]}`), http.StatusBadRequest},
		{"no file name", "/api/pcs/" + pcA + "/mods/" + skyblockKey, testToken,
			[]byte(`{"mods_hash":"` + testHash + `","mods":[{"file":"","kind":"mod"}]}`), http.StatusBadRequest},
		{"not in inventory", "/api/pcs/" + pcA + "/mods/" + manifest.InstanceKey("modrinth", "Other"), testToken, good, http.StatusNotFound},
		{"too large", "/api/pcs/" + pcA + "/mods/" + skyblockKey, testToken,
			[]byte(`{"mods_hash":"` + testHash + `","mods":[{"file":"` + strings.Repeat("a", maxModsBytes) + `","kind":"mod"}]}`),
			http.StatusRequestEntityTooLarge},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := e.do(http.MethodPut, c.path, c.token, c.body)
			if rec.Code != c.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, c.status, rec.Body)
			}
		})
	}
}

func TestModsForVanishedInstancesAreDeleted(t *testing.T) {
	e := newEnv(t, 0)
	other := PCInstance{Launcher: "modrinth", Name: "Vanilla Plus", Minecraft: "1.21.1", Loader: "fabric"}
	putInventory(t, e, pcA, oneInstance(""), other)
	otherKey := manifest.InstanceKey("modrinth", "Vanilla Plus")
	for _, key := range []string{skyblockKey, otherKey} {
		if rec := e.do(http.MethodPut, "/api/pcs/"+pcA+"/mods/"+key, testToken, modsBody(t, testHash, 1)); rec.Code != http.StatusOK {
			t.Fatalf("PUT %s: status %d: %s", key, rec.Code, rec.Body)
		}
	}

	// The next inventory has only Skyblock, so the other instance's list goes.
	putInventory(t, e, pcA, oneInstance(""))
	if rec := e.do(http.MethodGet, "/api/pcs/"+pcA+"/mods/"+otherKey, "", nil); rec.Code != http.StatusNotFound {
		t.Errorf("vanished instance's list still served: status %d", rec.Code)
	}
	if _, err := os.Stat(filepath.Join(e.srv.dir, "pcs", pcA, "mods", otherKey+".json")); !os.IsNotExist(err) {
		t.Errorf("vanished instance's file still on disk: %v", err)
	}
	if rec := e.do(http.MethodGet, "/api/pcs/"+pcA+"/mods/"+skyblockKey, "", nil); rec.Code != http.StatusOK {
		t.Errorf("kept instance's list gone: status %d", rec.Code)
	}
}

func TestInventoryFieldValidation(t *testing.T) {
	e := newEnv(t, 0)
	bad := oneInstance("")
	bad.ModsHash = "not-a-digest"
	cases := []PCInstance{bad}
	neg := oneInstance("")
	neg.Worlds = -1
	cases = append(cases, neg)
	for i, in := range cases {
		rec := e.do(http.MethodPut, "/api/pcs/"+pcA, testToken, pcReport("Example Desk", in))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("case %d: status %d, want 400: %s", i, rec.Code, rec.Body)
		}
	}
}

func TestInventoryKeepsNewFields(t *testing.T) {
	e := newEnv(t, 0)
	in := oneInstance("")
	in.ModsHash = testHash
	in.InstalledVersion = 4
	in.Worlds = 2
	in.SizeBytes = 12345
	in.MemoryMB = 6144
	putInventory(t, e, pcA, in)
	got := listPCs(t, e)[0].Instances[0]
	if got.ModsHash != testHash || got.InstalledVersion != 4 || got.Worlds != 2 || got.SizeBytes != 12345 || got.MemoryMB != 6144 {
		t.Errorf("fields lost: %+v", got)
	}
	if got.ModsStoredHash != "" {
		t.Errorf("no list stored yet, but stored hash is %q", got.ModsStoredHash)
	}
}

func TestListVersions(t *testing.T) {
	e := newEnv(t, 0)
	const id = "k3x9q2"
	for i := 1; i <= 3; i++ {
		m := manifest.Manifest{
			PackID: id, Name: "Skyblock", Launcher: "curseforge", Note: fmt.Sprintf("note %d", i),
			PublishedBy: "desk", Files: []manifest.File{{Path: "mods/a.jar", SHA256: testHash, Size: 1}},
		}
		if _, err := e.srv.commitVersion(m); err != nil {
			t.Fatal(err)
		}
	}
	rec := e.do(http.MethodGet, "/api/packs/"+id+"/versions", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), `"path"`) {
		t.Errorf("file lists leaked into the summary: %s", rec.Body)
	}
	var list []VersionSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[0].Version != 3 || list[2].Version != 1 {
		t.Fatalf("versions = %+v, want 3,2,1", list)
	}
	if list[0].Note != "note 3" || list[0].Files != 1 || list[0].PublishedBy != "desk" || list[0].PublishedAt.IsZero() {
		t.Errorf("newest summary = %+v", list[0])
	}

	empty := e.do(http.MethodGet, "/api/packs/zz-none/versions", "", nil)
	if empty.Code != http.StatusOK || strings.TrimSpace(empty.Body.String()) != "[]" {
		t.Errorf("pack with no versions: status %d body %s", empty.Code, empty.Body)
	}
	if bad := e.do(http.MethodGet, "/api/packs/BAD!/versions", "", nil); bad.Code != http.StatusNotFound {
		t.Errorf("invalid id: status %d", bad.Code)
	}
}
