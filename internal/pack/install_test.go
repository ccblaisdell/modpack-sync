package pack

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ccblaisdell/modpack-sync/internal/launcher"
	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// publisherManifest builds a CurseForge manifest from a fake publisher instance.
func publisherManifest(t *testing.T, b *fakeBlobs) manifest.Manifest {
	t.Helper()
	pubRoot := t.TempDir()
	pubDir := newCFInstance(t, pubRoot, "Skyblock Adventure", "PUB-GUID", []string{"create.jar"})
	writeFile(t, pubDir, "mods/create.jar", "create bytes")
	writeFile(t, pubDir, "config/create.toml", "x = 1")
	writeFile(t, pubDir, "options.txt", "pack defaults")
	pub, err := Snapshot(launcher.Instance{Launcher: launcher.NameCurseForge, Name: "Skyblock Adventure", Dir: pubDir}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	b.data = map[string][]byte{}
	for sha, local := range pub.Local {
		data, err := os.ReadFile(local)
		if err != nil {
			t.Fatal(err)
		}
		b.data[sha] = data
	}
	return manifest.Manifest{
		PackID: "pack1", Version: 1, Name: "Skyblock Adventure", Launcher: manifest.LauncherCurseForge,
		Minecraft: pub.Minecraft, Loader: pub.Loader, Files: pub.Files, LauncherMeta: pub.LauncherMeta,
	}
}

func TestInstallNewCurseForge(t *testing.T) {
	b := &fakeBlobs{}
	m := publisherManifest(t, b)
	root := t.TempDir()
	cf := cfLauncher(root)

	inst, err := InstallNew(context.Background(), cf, m, b)
	if err != nil {
		t.Fatal(err)
	}
	if inst.Name != "Skyblock Adventure" || inst.Dir != filepath.Join(root, "Skyblock Adventure") {
		t.Fatalf("instance = %+v", inst)
	}
	if got, _ := readFile(t, inst.Dir, "mods/create.jar"); got != "create bytes" {
		t.Errorf("mods/create.jar = %q", got)
	}
	if got, _ := readFile(t, inst.Dir, "options.txt"); got != "pack defaults" {
		t.Errorf("options.txt = %q", got)
	}

	top := decodeJSONFile(t, filepath.Join(inst.Dir, cfInstanceFile))
	if top["name"] != "Skyblock Adventure" {
		t.Errorf("name = %v", top["name"])
	}
	if top["guid"] == "" || top["guid"] == "PUB-GUID" {
		t.Errorf("guid = %v, want a new random one", top["guid"])
	}
	if top["installPath"] != inst.Dir+string(filepath.Separator) {
		t.Errorf("installPath = %v", top["installPath"])
	}
	if top["gameVersion"] != "1.20.1" || top["isValid"] != true || top["isUnlocked"] != true {
		t.Errorf("gameVersion/isValid/isUnlocked = %v/%v/%v", top["gameVersion"], top["isValid"], top["isUnlocked"])
	}
	if top["lastPlayed"] != "0001-01-01T00:00:00Z" {
		t.Errorf("lastPlayed = %v", top["lastPlayed"])
	}
	if n, _ := top["allocatedMemory"].(json.Number); n.String() != "4096" {
		t.Errorf("allocatedMemory = %v", top["allocatedMemory"])
	}
	bml, _ := top["baseModLoader"].(map[string]any)
	if bml["name"] != "fabric-0.16.9" {
		t.Errorf("baseModLoader = %v", top["baseModLoader"])
	}
	addons, _ := top["installedAddons"].([]any)
	if len(addons) != 1 {
		t.Fatalf("installedAddons = %v", addons)
	}
	fps, _ := addons[0].(map[string]any)["filePaths"].([]any)
	if len(fps) != 1 || fps[0] != filepath.Join(inst.Dir, "mods", "create.jar") {
		t.Errorf("filePaths = %v", fps)
	}

	st, ok, err := ReadState(inst.Dir)
	if err != nil || !ok || st.PackID != "pack1" || st.Version != 1 {
		t.Errorf("state = %+v ok=%v err=%v", st, ok, err)
	}

	// A second install of the same pack gets a unique folder name.
	inst2, err := InstallNew(context.Background(), cf, m, b)
	if err != nil {
		t.Fatal(err)
	}
	if inst2.Name != "Skyblock Adventure (2)" {
		t.Errorf("second instance name = %q", inst2.Name)
	}
	if _, err := os.Stat(filepath.Join(inst.Dir, "mods", "create.jar")); err != nil {
		t.Errorf("first instance damaged: %v", err)
	}
}

func TestInstallNewFailureRemovesFolder(t *testing.T) {
	b := &fakeBlobs{}
	m := publisherManifest(t, b)
	b.data = map[string][]byte{} // every blob is now missing
	root := t.TempDir()
	if _, err := InstallNew(context.Background(), cfLauncher(root), m, b); err == nil {
		t.Fatal("expected an error")
	}
	entries, _ := os.ReadDir(root)
	if len(entries) != 0 {
		t.Errorf("failed install left %d folders behind", len(entries))
	}
}

func TestInstallNewNotInstalled(t *testing.T) {
	b := &fakeBlobs{}
	m := publisherManifest(t, b)
	cf := cfLauncher(filepath.Join(t.TempDir(), "missing"))
	if _, err := InstallNew(context.Background(), cf, m, b); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("err = %v, want ErrNotInstalled", err)
	}
}

func TestInstallNewModrinthNeedsManualImport(t *testing.T) {
	b := &fakeBlobs{}
	m := buildManifest(t, b, manifest.LauncherModrinth, "pack1", 1, map[string]string{"mods/a.jar": "A"})
	ml := launcher.Modrinth{DataDir: t.TempDir()}
	if _, err := InstallNew(context.Background(), ml, m, b); !errors.Is(err, ErrNeedsManualImport) {
		t.Errorf("err = %v, want ErrNeedsManualImport", err)
	}
}

func TestSanitizeName(t *testing.T) {
	if got := sanitizeName(`a/b:c*d? "e" `); got != "a_b_c_d_ _e_" {
		t.Errorf("sanitizeName = %q", got)
	}
	if got := sanitizeName(" .. "); got != "" {
		t.Errorf("sanitizeName of dots = %q, want empty", got)
	}
}
