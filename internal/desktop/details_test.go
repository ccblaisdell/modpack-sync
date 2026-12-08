package desktop

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/client"
	"github.com/ccblaisdell/modpack-sync/internal/manifest"
	"github.com/ccblaisdell/modpack-sync/internal/modinfo"
)

// writeJar writes a zip file (a jar) at path with the given entries.
func writeJar(t *testing.T, path string, entries map[string]string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// getDetails calls GET /api/details on the UI and decodes the answer.
func getDetails(t *testing.T, r *rig, query string) (int, Details) {
	t.Helper()
	resp, err := http.Get(r.ui + "/api/details" + query)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var d Details
	if resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(&d); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode, d
}

func TestModListsUploadedOnlyWhenChanged(t *testing.T) {
	r := newRig(t)
	r.addLocalCF("Alpha", map[string]string{"mods/a.jar": "a"})
	r.addLocalCF("Beta", map[string]string{"mods/b.jar": "b"})
	r.addLocalCF("Gamma", map[string]string{"mods/g.jar": "g"})

	r.svc.pass(r.ctx)
	if n := r.modsPuts.Load(); n != 3 {
		t.Fatalf("first pass sent %d mod lists, want 3", n)
	}
	r.svc.pass(r.ctx)
	if n := r.modsPuts.Load(); n != 3 {
		t.Fatalf("an unchanged pass sent lists: total %d, want 3", n)
	}

	writeFiles(t, filepath.Join(r.subCF, "Beta"), map[string]string{"mods/extra.jar": "e"})
	r.svc.pass(r.ctx)
	if n := r.modsPuts.Load(); n != 4 {
		t.Fatalf("after one instance changed, total %d, want 4", n)
	}
	got, err := r.client().GetPCMods(r.ctx, testPCID, manifest.InstanceKey("curseforge", "Beta"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Mods) != 2 {
		t.Errorf("stored Beta list has %d entries, want 2: %+v", len(got.Mods), got.Mods)
	}
}

func TestModListUploadsLimitedPerPass(t *testing.T) {
	r := newRig(t)
	for i := 0; i < 25; i++ {
		r.addLocalCF(fmt.Sprintf("Pack %02d", i), map[string]string{"mods/m.jar": "m"})
	}
	r.svc.pass(r.ctx)
	if n := r.modsPuts.Load(); n != maxModUploadsPerPass {
		t.Fatalf("first pass sent %d lists, want %d", n, maxModUploadsPerPass)
	}
	r.svc.pass(r.ctx)
	if n := r.modsPuts.Load(); n != 25 {
		t.Fatalf("second pass brought the total to %d, want 25", n)
	}
	r.svc.pass(r.ctx)
	if n := r.modsPuts.Load(); n != 25 {
		t.Fatalf("third pass sent more lists: total %d", n)
	}
}

func TestDetailsForLocalInstance(t *testing.T) {
	r := newRig(t)
	dir := filepath.Join(r.subCF, "Skyblock")
	writeJar(t, filepath.Join(dir, "mods", "create.jar"), map[string]string{
		"fabric.mod.json": `{"id":"create","name":"Create","version":"0.5.1"}`,
	})
	writeFiles(t, dir, map[string]string{
		"minecraftinstance.json": `{"name":"Skyblock","gameVersion":"1.20.1","baseModLoader":{"name":"fabric-0.16.9"},` +
			`"installedAddons":[],"lastPlayed":"2026-12-01T10:00:00.000Z","allocatedMemory":6144}`,
		"mods/old.jar.disabled":  "x",
		"resourcepacks/Cool.zip": "z",
		"saves/World/level.dat":  "w",
	})

	code, d := getDetails(t, r, "?instance="+url.QueryEscape("curseforge/Skyblock"))
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if d.Where != "This PC" || d.ModsSource != ModsLive || d.Minecraft != "1.20.1" || d.Loader != "fabric" {
		t.Errorf("header = %+v", d)
	}
	if d.LastPlayed == nil || d.LastPlayed.Year() != 2026 || d.MemoryMB != 6144 || d.Worlds != 1 {
		t.Errorf("facts = last %v memory %d worlds %d", d.LastPlayed, d.MemoryMB, d.Worlds)
	}
	if len(d.Mods) != 3 {
		t.Fatalf("mods = %+v, want 3 entries", d.Mods)
	}
	byFile := map[string]modinfo.Mod{}
	for _, m := range d.Mods {
		byFile[m.File] = m
	}
	if m := byFile["create.jar"]; m.Name != "Create" || m.Version != "0.5.1" || m.Kind != modinfo.KindMod {
		t.Errorf("create.jar = %+v", m)
	}
	if m := byFile["old.jar.disabled"]; !m.Disabled {
		t.Errorf("disabled jar = %+v", m)
	}
	if m := byFile["Cool.zip"]; m.Kind != modinfo.KindResourcePack {
		t.Errorf("resource pack = %+v", m)
	}
	if d.PackID != "" || d.Versions != nil {
		t.Errorf("unshared instance has pack data: %+v", d)
	}
}

func TestDetailsForRemotePCUsesStoredList(t *testing.T) {
	r := newRig(t)
	const otherID = "pcoth002"
	mods := []modinfo.Mod{
		{Name: "Create", Version: "0.5", File: "create.jar", Kind: modinfo.KindMod},
		{Name: "Sodium", File: "sodium.jar", Kind: modinfo.KindMod, Disabled: true},
	}
	hash := modinfo.HashList(mods)
	lastPlayed := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
	inv := client.PCInventory{PCName: "Example Laptop", AppVersion: "0.4.0", Instances: []client.PCInstance{
		{Launcher: "curseforge", Name: "Skyblock", Minecraft: "1.20.1", Loader: "fabric", LoaderVersion: "0.16.9",
			ModsCount: 1, ModsHash: hash, LastPlayed: &lastPlayed, Worlds: 3, SizeBytes: 999, MemoryMB: 4096},
	}}
	if _, err := r.client().PutPC(r.ctx, otherID, inv); err != nil {
		t.Fatal(err)
	}
	key := manifest.InstanceKey("curseforge", "Skyblock")
	if err := r.client().PutPCMods(r.ctx, otherID, key, client.ModsBody{ModsHash: hash, Mods: mods}); err != nil {
		t.Fatal(err)
	}

	q := "?pc_id=" + otherID + "&instance=" + url.QueryEscape("curseforge/Skyblock")
	code, d := getDetails(t, r, q)
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if d.Where != "Example Laptop" || !d.Online || d.ModsSource != ModsStored || d.ModsNote != "" {
		t.Errorf("online PC = %+v", d)
	}
	if len(d.Mods) != 2 || !d.Mods[1].Disabled {
		t.Errorf("mods = %+v", d.Mods)
	}
	if d.LastPlayed == nil || d.Worlds != 3 || d.MemoryMB != 4096 || d.SizeBytes != 999 {
		t.Errorf("facts = %+v", d)
	}

	// Once the PC has been gone a while, its stored list is shown with a note.
	ageRecord(t, r, otherID, time.Hour)
	_, d = getDetails(t, r, q)
	if d.Online || d.ModsNote != "Example Laptop is off. Showing the mod list from when it was last on." {
		t.Errorf("off PC note = %q (online %v)", d.ModsNote, d.Online)
	}
	if len(d.Mods) != 2 {
		t.Errorf("off PC lost its list: %+v", d.Mods)
	}

	// An instance with no list yet says so.
	inv.Instances = append(inv.Instances, client.PCInstance{Launcher: "modrinth", Name: "Bare", Minecraft: "1.21.1", Loader: "fabric"})
	if _, err := r.client().PutPC(r.ctx, otherID, inv); err != nil {
		t.Fatal(err)
	}
	_, d = getDetails(t, r, "?pc_id="+otherID+"&instance="+url.QueryEscape("modrinth/Bare"))
	if d.ModsSource != ModsNone || d.ModsNote != "No mod list yet." || len(d.Mods) != 0 {
		t.Errorf("no list yet = %+v", d)
	}

	if code, _ := getDetails(t, r, "?pc_id="+otherID+"&instance=curseforge/Missing"); code != http.StatusBadRequest {
		t.Errorf("missing instance: status %d, want 400", code)
	}
	if code, _ := getDetails(t, r, ""); code != http.StatusBadRequest {
		t.Errorf("no query: status %d, want 400", code)
	}
}

// ageRecord moves a PC's last-seen time back, as if it had not reported for a while.
func ageRecord(t *testing.T, r *rig, pcID string, by time.Duration) {
	t.Helper()
	path := filepath.Join(r.dataDir, "pcs", pcID+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	rec["last_seen"] = time.Now().Add(-by).UTC().Format(time.RFC3339Nano)
	out, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDetailsForSharedPack(t *testing.T) {
	r := newRig(t)
	r.publishCF("Skyblock", "first", map[string]string{"mods/create.jar": "c"})
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()
	id := r.packID(filepath.Join(r.pubCF, "Skyblock"))

	code, d := getDetails(t, r, "?pack_id="+id)
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if d.Where != "Shared pack" || d.PublishedVersion != 1 || d.Name != "Skyblock" {
		t.Errorf("header = %+v", d)
	}
	if len(d.Versions) != 1 || d.Versions[0].Version != 1 || d.Versions[0].Note != "first" || d.Versions[0].Files != 1 {
		t.Errorf("versions = %+v", d.Versions)
	}
	// This PC installed the pack and has sent its list, so that copy is shown.
	if d.ModsSource != ModsStored || len(d.Mods) != 1 || d.Mods[0].File != "create.jar" {
		t.Errorf("mods = %s %+v", d.ModsSource, d.Mods)
	}
	if len(d.OnPCs) != 1 || !d.OnPCs[0].ThisPC || d.OnPCs[0].Version != 1 || d.OnPCs[0].OutOfDate {
		t.Errorf("on PCs = %+v", d.OnPCs)
	}
}

func TestOnPCsAndManifestModsHelpers(t *testing.T) {
	now := time.Now()
	pcs := []client.PC{
		{PCID: "pcaaaa01", PCName: "B", LastSeen: now, Instances: []client.PCInstance{{PackID: "k", InstalledVersion: 2}}},
		{PCID: "pcbbbb02", PCName: "A", LastSeen: now.Add(-time.Hour), Instances: []client.PCInstance{{PackID: "k", InstalledVersion: 3}}},
		{PCID: "pcccc03", PCName: "C", LastSeen: now, Instances: []client.PCInstance{{PackID: "k"}}},
		{PCID: "pcdddd04", PCName: "D", LastSeen: now, Instances: []client.PCInstance{{PackID: "other", InstalledVersion: 1}}},
	}
	got := onPCs(pcs, "k", 3, "pcbbbb02", now)
	if len(got) != 3 || got[0].Name != "A" || got[1].Name != "B" || got[2].Name != "C" {
		t.Fatalf("on PCs = %+v", got)
	}
	if !got[0].ThisPC || got[0].Online || got[0].OutOfDate {
		t.Errorf("A = %+v", got[0])
	}
	if !got[1].OutOfDate || !got[1].Online {
		t.Errorf("B should be online and out of date: %+v", got[1])
	}
	if !got[2].UnknownVersion || got[2].OutOfDate {
		t.Errorf("C = %+v, want unknown version", got[2])
	}

	m := manifest.Manifest{Files: []manifest.File{
		{Path: "mods/Create.jar"}, {Path: "mods/old.jar.disabled"}, {Path: "resourcepacks/Pack.zip"},
		{Path: "config/x.toml"}, {Path: "shaderpacks/S.zip"}, {Path: "mods/sub/nested.jar"},
	}}
	mods := modsFromManifest(m)
	if len(mods) != 4 {
		t.Fatalf("mods from manifest = %+v, want 4", mods)
	}
	kinds := map[string]string{}
	for _, mod := range mods {
		kinds[mod.File] = mod.Kind
	}
	if kinds["Create.jar"] != modinfo.KindMod || kinds["Pack.zip"] != modinfo.KindResourcePack || kinds["S.zip"] != modinfo.KindShaderPack {
		t.Errorf("kinds = %v", kinds)
	}
	if !mods[1].Disabled && !mods[0].Disabled {
		t.Errorf("disabled entry not marked: %+v", mods)
	}
}
