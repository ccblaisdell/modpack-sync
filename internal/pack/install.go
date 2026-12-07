package pack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/launcher"
	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// ErrNeedsManualImport is returned for Modrinth packs a PC does not have yet.
var ErrNeedsManualImport = errors.New("Modrinth packs are not installed automatically yet; import the pack in the Modrinth App")

// ErrNotInstalled is returned when the CurseForge App's instances folder does not exist.
var ErrNotInstalled = errors.New("CurseForge App is not installed on this PC")

// InstallNew creates a new instance for a pack this PC does not have yet, then
// applies the pack to it. Only CurseForge is supported; for Modrinth it returns
// ErrNeedsManualImport.
func InstallNew(ctx context.Context, l launcher.Launcher, m manifest.Manifest, blobs BlobFetcher) (launcher.Instance, error) {
	cf, ok := l.(launcher.CurseForge)
	if !ok {
		return launcher.Instance{}, ErrNeedsManualImport
	}
	if m.Launcher != launcher.NameCurseForge {
		return launcher.Instance{}, fmt.Errorf("pack is for %s, not CurseForge", m.Launcher)
	}
	if fi, err := os.Stat(cf.InstancesDir); err != nil || !fi.IsDir() {
		return launcher.Instance{}, ErrNotInstalled
	}

	var meta cfMeta
	if len(m.LauncherMeta) > 0 {
		if err := json.Unmarshal(m.LauncherMeta, &meta); err != nil {
			return launcher.Instance{}, fmt.Errorf("launcher_meta: %w", err)
		}
	}
	gameVersion := meta.GameVersion
	if gameVersion == "" {
		gameVersion = m.Minecraft
	}
	var bml any
	if len(meta.BaseModLoader) > 0 {
		bml = meta.BaseModLoader
	} else if m.Loader.Type != "" {
		bml = map[string]any{"name": m.Loader.Type + "-" + m.Loader.Version}
	}

	name, dir, err := createInstanceDir(cf.InstancesDir, m)
	if err != nil {
		return launcher.Instance{}, err
	}
	fail := func(err error) (launcher.Instance, error) {
		os.RemoveAll(dir)
		return launcher.Instance{}, err
	}

	guid, err := newGUID()
	if err != nil {
		return fail(err)
	}
	base := map[string]any{
		"name":            name,
		"installPath":     dir + string(filepath.Separator),
		"guid":            guid,
		"gameVersion":     gameVersion,
		"installedAddons": []any{},
		"isValid":         true,
		"isUnlocked":      true,
		"lastPlayed":      "0001-01-01T00:00:00Z",
		"installDate":     time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
		"allocatedMemory": 4096,
	}
	if bml != nil {
		base["baseModLoader"] = bml
	}
	data, err := json.MarshalIndent(base, "", "  ")
	if err != nil {
		return fail(err)
	}
	if err := writeFileAtomic(filepath.Join(dir, cfInstanceFile), append(data, '\n'), 0o644); err != nil {
		return fail(err)
	}

	inst := launcher.Instance{Launcher: launcher.NameCurseForge, Name: name, Dir: dir}
	if err := Apply(ctx, inst, m, blobs); err != nil {
		return fail(err)
	}
	return inst, nil
}

// createInstanceDir makes <instancesDir>/<name>, adding " (2)", " (3)"... if the name is taken.
func createInstanceDir(instancesDir string, m manifest.Manifest) (string, string, error) {
	base := sanitizeName(m.Name)
	if base == "" {
		base = m.PackID
	}
	for i := 1; i <= 100; i++ {
		name := base
		if i > 1 {
			name = fmt.Sprintf("%s (%d)", base, i)
		}
		dir := filepath.Join(instancesDir, name)
		err := os.Mkdir(dir, 0o755)
		if err == nil {
			return name, dir, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", "", err
		}
	}
	return "", "", fmt.Errorf("no free instance name for %q", base)
}

// sanitizeName removes characters that are not allowed in folder names on any OS.
func sanitizeName(s string) string {
	const bad = `/\:*?"<>|`
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(bad, r) || r < 0x20 {
			b.WriteRune('_')
		} else {
			b.WriteRune(r)
		}
	}
	return strings.Trim(b.String(), " .")
}
