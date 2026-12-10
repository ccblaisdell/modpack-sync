package pack

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// modrinthLoaderKeys maps a pack loader type to the dependency key Modrinth uses.
var modrinthLoaderKeys = map[string]string{
	"fabric":   "fabric-loader",
	"quilt":    "quilt-loader",
	"forge":    "forge",
	"neoforge": "neoforge",
}

// ShellMRPackPath is where WriteShellMRPack puts the shell for a pack named name.
func ShellMRPackPath(importsDir, name string) string {
	base := sanitizeName(name)
	if base == "" {
		base = "pack"
	}
	return filepath.Join(importsDir, base+".mrpack")
}

// WriteShellMRPack writes a Modrinth .mrpack with no files, only the pack's name,
// Minecraft version and loader, plus overrides/.packshare.json. Importing it in the
// Modrinth App creates an instance that the next sync fills in. If the file already
// exists it is left alone and created is false. The Modrinth pack must have a
// Minecraft version and a known loader.
func WriteShellMRPack(importsDir string, m manifest.Manifest) (path string, created bool, err error) {
	path = ShellMRPackPath(importsDir, m.Name)
	if _, err := os.Stat(path); err == nil {
		return path, false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return path, false, err
	}

	data, err := shellMRPackBytes(m)
	if err != nil {
		return path, false, err
	}
	if err := os.MkdirAll(importsDir, 0o755); err != nil {
		return path, false, err
	}
	if err := writeFileAtomic(path, data, 0o644); err != nil {
		return path, false, err
	}
	return path, true, nil
}

// shellMRPackBytes builds the .mrpack archive in memory.
func shellMRPackBytes(m manifest.Manifest) ([]byte, error) {
	if m.Minecraft == "" {
		return nil, fmt.Errorf("%s has no Minecraft version; publish it with --minecraft", m.Name)
	}
	depKey, ok := modrinthLoaderKeys[m.Loader.Type]
	if !ok {
		return nil, fmt.Errorf("%s: loader %q is not supported by the Modrinth App", m.Name, m.Loader.Type)
	}
	if m.Loader.Version == "" {
		return nil, fmt.Errorf("%s: no %s version recorded; publish it with the loader version", m.Name, m.Loader.Type)
	}

	index := map[string]any{
		"formatVersion": 1,
		"game":          "minecraft",
		"versionId":     "packshare-" + m.PackID,
		"name":          m.Name,
		"files":         []any{},
		"dependencies": map[string]string{
			"minecraft": m.Minecraft,
			depKey:      m.Loader.Version,
		},
	}
	indexJSON, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return nil, err
	}
	marker, err := json.MarshalIndent(State{PackID: m.PackID, Version: 0, Managed: map[string]string{}}, "", "  ")
	if err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range []struct {
		name string
		data []byte
	}{
		{"modrinth.index.json", indexJSON},
		{"overrides/" + StateFile, marker},
	} {
		w, err := zw.Create(f.name)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(f.data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
