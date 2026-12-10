package launcher

import (
	"os"
	"path/filepath"
	"testing"
)

func TestModrinthInstancesListsProfileFolders(t *testing.T) {
	data := t.TempDir()
	for _, name := range []string{"Beta", "Alpha"} {
		if err := os.MkdirAll(filepath.Join(data, "profiles", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// A stray file in profiles/ is not an instance.
	if err := os.WriteFile(filepath.Join(data, "profiles", "notes.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	insts, err := Modrinth{DataDir: data}.Instances()
	if err != nil {
		t.Fatal(err)
	}
	if len(insts) != 2 || insts[0].Name != "Alpha" || insts[1].Name != "Beta" {
		t.Fatalf("instances = %+v", insts)
	}
	if insts[0].Launcher != NameModrinth || insts[0].Dir != filepath.Join(data, "profiles", "Alpha") {
		t.Errorf("first instance = %+v", insts[0])
	}
}

func TestMissingDirIsEmpty(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope")
	if insts, err := (Modrinth{DataDir: missing}).Instances(); err != nil || insts != nil {
		t.Errorf("modrinth = %v, %v", insts, err)
	}
	if insts, err := (CurseForge{InstancesDir: missing}).Instances(); err != nil || insts != nil {
		t.Errorf("curseforge = %v, %v", insts, err)
	}
}

func TestCurseForgeOnlyCountsFoldersWithManifest(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "Real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "Real", "minecraftinstance.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "Empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	insts, err := CurseForge{InstancesDir: root}.Instances()
	if err != nil {
		t.Fatal(err)
	}
	if len(insts) != 1 || insts[0].Name != "Real" || insts[0].Launcher != NameCurseForge {
		t.Fatalf("instances = %+v", insts)
	}
}
