package pack

import (
	"encoding/json"
	"io"
	"log/slog"
	"testing"

	"github.com/ccblaisdell/modpack-sync/internal/launcher"
	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestSnapshotSyncedRootsOnly(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "mods/a.jar", "A")
	writeFile(t, dir, "config/sub/c.toml", "C")
	writeFile(t, dir, "options.txt", "opts")
	writeFile(t, dir, "saves/world/level.dat", "not synced")
	writeFile(t, dir, "logs/latest.log", "not synced")
	writeFile(t, dir, "mods/bad..jar", "skipped: '..' is not a valid pack path")

	res, err := Snapshot(launcher.Instance{Launcher: launcher.NameModrinth, Name: "p", Dir: dir}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{"config/sub/c.toml": 1, "mods/a.jar": 1, "options.txt": 4}
	if len(res.Files) != len(want) {
		t.Fatalf("got %d files %+v, want %d", len(res.Files), res.Files, len(want))
	}
	prev := ""
	for _, f := range res.Files {
		if f.Path <= prev {
			t.Errorf("files not sorted: %q after %q", f.Path, prev)
		}
		prev = f.Path
		if want[f.Path] != f.Size {
			t.Errorf("%s size %d, want %d", f.Path, f.Size, want[f.Path])
		}
		if !manifest.ValidSHA256(f.SHA256) {
			t.Errorf("%s: bad sha %q", f.Path, f.SHA256)
		}
		if res.Local[f.SHA256] == "" {
			t.Errorf("%s: no local path recorded", f.Path)
		}
	}
	if res.LauncherMeta != nil {
		t.Errorf("modrinth snapshot should have no launcher meta, got %s", res.LauncherMeta)
	}
}

func TestSnapshotModrinthProfileJSON(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "profile.json", `{"game_version":"1.21.1","loader":"NeoForge","loader_version":"21.1.5"}`)
	res, err := Snapshot(launcher.Instance{Launcher: launcher.NameModrinth, Name: "p", Dir: dir}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if res.Minecraft != "1.21.1" || res.Loader.Type != "neoforge" || res.Loader.Version != "21.1.5" {
		t.Errorf("got minecraft %q loader %+v", res.Minecraft, res.Loader)
	}
}

func TestSnapshotCurseForgeMeta(t *testing.T) {
	instances := t.TempDir()
	dir := newCFInstance(t, instances, "Skyblock", "AAAA-GUID", []string{"create.jar", "ghost.jar"})
	writeFile(t, dir, "mods/create.jar", "create bytes")
	writeFile(t, dir, "mods/local-only.jar", "a jar with no CurseForge record")

	res, err := Snapshot(launcher.Instance{Launcher: launcher.NameCurseForge, Name: "Skyblock", Dir: dir}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if res.Minecraft != "1.20.1" {
		t.Errorf("minecraft = %q", res.Minecraft)
	}
	if res.Loader != (manifest.Loader{Type: "fabric", Version: "0.16.9"}) {
		t.Errorf("loader = %+v", res.Loader)
	}
	var meta struct {
		GameVersion     string                `json:"gameVersion"`
		BaseModLoader   struct{ Name string } `json:"baseModLoader"`
		InstalledAddons []struct {
			FileNameOnDisk string `json:"fileNameOnDisk"`
		} `json:"installedAddons"`
	}
	if err := json.Unmarshal(res.LauncherMeta, &meta); err != nil {
		t.Fatalf("launcher meta: %v\n%s", err, res.LauncherMeta)
	}
	if meta.GameVersion != "1.20.1" || meta.BaseModLoader.Name != "fabric-0.16.9" {
		t.Errorf("meta gameVersion/baseModLoader = %q / %q", meta.GameVersion, meta.BaseModLoader.Name)
	}
	if len(meta.InstalledAddons) != 1 || meta.InstalledAddons[0].FileNameOnDisk != "create.jar" {
		t.Errorf("installedAddons = %+v, want only create.jar (ghost.jar is not in the pack)", meta.InstalledAddons)
	}
	// The meta must pass manifest validation as part of a manifest.
	m := manifest.Manifest{PackID: "abc", Launcher: manifest.LauncherCurseForge, Files: res.Files, LauncherMeta: res.LauncherMeta}
	if err := m.Validate(); err != nil {
		t.Errorf("validate: %v", err)
	}
}

func TestSnapshotCurseForgeUsesPublisherInstallPath(t *testing.T) {
	// A publisher on Windows: backslash paths in the json must still map to mods/.
	dir := t.TempDir()
	top := map[string]any{
		"installPath":     `C:\Users\x\curseforge\minecraft\Instances\Pack\`,
		"gameVersion":     "1.20.1",
		"baseModLoader":   map[string]any{"name": "forge-47.2.0"},
		"installedAddons": []map[string]any{{"fileNameOnDisk": "a.jar", "filePaths": []string{`C:\Users\x\curseforge\minecraft\Instances\Pack\mods\a.jar`}}},
	}
	data, _ := json.Marshal(top)
	writeFile(t, dir, cfInstanceFile, string(data))
	writeFile(t, dir, "mods/a.jar", "a")
	res, err := Snapshot(launcher.Instance{Launcher: launcher.NameCurseForge, Name: "Pack", Dir: dir}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if res.Loader != (manifest.Loader{Type: "forge", Version: "47.2.0"}) {
		t.Errorf("loader = %+v", res.Loader)
	}
	if got := addonRelPath(`C:\Users\x\curseforge\minecraft\Instances\Pack\`, `C:\Users\x\curseforge\minecraft\Instances\Pack\mods\a.jar`, "a.jar"); got != "mods/a.jar" {
		t.Errorf("addonRelPath = %q", got)
	}
	var meta struct {
		InstalledAddons []json.RawMessage `json:"installedAddons"`
	}
	if err := json.Unmarshal(res.LauncherMeta, &meta); err != nil || len(meta.InstalledAddons) != 1 {
		t.Errorf("want one addon in meta, got %s (%v)", res.LauncherMeta, err)
	}
}

func TestCurseForgeAddonRelPathFallback(t *testing.T) {
	if got := addonRelPath("/x/Pack/", "/elsewhere/a.jar", "a.jar"); got != "mods/a.jar" {
		t.Errorf("fallback = %q", got)
	}
	if got := addonRelPath("/x/Pack/", "/x/Pack/resourcepacks/r.zip", "r.zip"); got != "resourcepacks/r.zip" {
		t.Errorf("rel = %q", got)
	}
}
