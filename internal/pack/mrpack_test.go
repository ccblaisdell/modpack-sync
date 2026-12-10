package pack

import (
	"archive/zip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

func readZipEntry(t *testing.T, zipPath, name string) []byte {
	t.Helper()
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name != name {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		data, err := io.ReadAll(rc)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	t.Fatalf("%s has no entry %s", zipPath, name)
	return nil
}

func shellManifest() manifest.Manifest {
	return manifest.Manifest{
		PackID:    "vanilla-plus",
		Version:   3,
		Name:      "Vanilla Plus",
		Launcher:  manifest.LauncherModrinth,
		Minecraft: "1.21.1",
		Loader:    manifest.Loader{Type: "fabric", Version: "0.16.9"},
	}
}

func TestShellMRPackContents(t *testing.T) {
	dir := t.TempDir()
	path, created, err := WriteShellMRPack(dir, shellManifest())
	if err != nil {
		t.Fatal(err)
	}
	if !created || path != filepath.Join(dir, "Vanilla Plus.mrpack") {
		t.Fatalf("path=%s created=%v", path, created)
	}

	var index struct {
		FormatVersion int               `json:"formatVersion"`
		Game          string            `json:"game"`
		VersionID     string            `json:"versionId"`
		Name          string            `json:"name"`
		Files         []any             `json:"files"`
		Dependencies  map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal(readZipEntry(t, path, "modrinth.index.json"), &index); err != nil {
		t.Fatal(err)
	}
	if index.FormatVersion != 1 || index.Game != "minecraft" || index.VersionID != "packshare-vanilla-plus" ||
		index.Name != "Vanilla Plus" || index.Files == nil || len(index.Files) != 0 {
		t.Errorf("index = %+v", index)
	}
	if index.Dependencies["minecraft"] != "1.21.1" || index.Dependencies["fabric-loader"] != "0.16.9" {
		t.Errorf("dependencies = %v", index.Dependencies)
	}

	var marker State
	if err := json.Unmarshal(readZipEntry(t, path, "overrides/"+StateFile), &marker); err != nil {
		t.Fatal(err)
	}
	if marker.PackID != "vanilla-plus" || marker.Version != 0 || marker.Managed == nil || len(marker.Managed) != 0 {
		t.Errorf("marker = %+v", marker)
	}

	// A second call leaves the existing shell alone.
	if _, created, err := WriteShellMRPack(dir, shellManifest()); err != nil || created {
		t.Errorf("second write: created=%v err=%v", created, err)
	}
}

func TestShellMRPackLoaderKeys(t *testing.T) {
	cases := map[string]string{"fabric": "fabric-loader", "quilt": "quilt-loader", "forge": "forge", "neoforge": "neoforge"}
	for loader, key := range cases {
		m := shellManifest()
		m.Loader = manifest.Loader{Type: loader, Version: "1"}
		data, err := shellMRPackBytes(m)
		if err != nil {
			t.Fatalf("%s: %v", loader, err)
		}
		path := filepath.Join(t.TempDir(), "x.mrpack")
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		var index struct {
			Dependencies map[string]string `json:"dependencies"`
		}
		if err := json.Unmarshal(readZipEntry(t, path, "modrinth.index.json"), &index); err != nil {
			t.Fatal(err)
		}
		if index.Dependencies[key] != "1" {
			t.Errorf("%s: dependencies = %v, want %s", loader, index.Dependencies, key)
		}
	}
}

func TestShellMRPackNeedsVersions(t *testing.T) {
	noMC := shellManifest()
	noMC.Minecraft = ""
	if _, err := shellMRPackBytes(noMC); err == nil {
		t.Error("missing Minecraft version was accepted")
	}
	unknown := shellManifest()
	unknown.Loader.Type = "bukkit"
	if _, err := shellMRPackBytes(unknown); err == nil {
		t.Error("unsupported loader was accepted")
	}
	noLoaderVersion := shellManifest()
	noLoaderVersion.Loader.Version = ""
	if _, err := shellMRPackBytes(noLoaderVersion); err == nil {
		t.Error("missing loader version was accepted")
	}
}
