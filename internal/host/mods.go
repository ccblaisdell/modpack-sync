package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// HostMod is one mod of the running pack and whether it is left out of the server.
type HostMod struct {
	Path     string `json:"path"`
	Name     string `json:"name"`
	Excluded bool   `json:"excluded"`
}

func (h *Host) manifestFile(pack string, version int) string {
	return filepath.Join(h.Cfg.Root, "manifests", fmt.Sprintf("%s-%d.json", pack, version))
}

// loadManifest reads the saved copy of a manifest written by saveManifest.
func (h *Host) loadManifest(pack string, version int) (manifest.Manifest, error) {
	var m manifest.Manifest
	b, err := os.ReadFile(h.manifestFile(pack, version))
	if err != nil {
		return m, err
	}
	err = json.Unmarshal(b, &m)
	return m, err
}

// saveManifest keeps a copy of the synced manifest, for listing mods later.
func (h *Host) saveManifest(m manifest.Manifest) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	dir := filepath.Join(h.Cfg.Root, "manifests")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(h.manifestFile(m.PackID, m.Version), append(b, '\n'), 0o644)
}

// ListMods returns the mods of the running pack, with their excluded state.
func (h *Host) ListMods() (State, []HostMod, error) {
	s, err := LoadState(h.stateFile())
	if err != nil {
		return s, nil, err
	}
	if s.PackID == "" {
		return s, []HostMod{}, nil
	}
	b, err := os.ReadFile(h.manifestFile(s.PackID, s.Version))
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil, errors.New("the pack's file list is not recorded yet; sync the pack once")
	}
	if err != nil {
		return s, nil, err
	}
	var m manifest.Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return s, nil, err
	}
	ex, err := LoadExcludes(h.excludesFile(s.PackID))
	if err != nil {
		return s, nil, err
	}
	out := []HostMod{}
	for _, f := range m.Files {
		if !strings.HasPrefix(f.Path, "mods/") {
			continue
		}
		out = append(out, HostMod{Path: f.Path, Name: path.Base(f.Path), Excluded: ex.Matches(f.Path)})
	}
	return s, out, nil
}

// SetExcluded adds or removes one mod from the server copy. The change takes
// effect at the next sync of the pack, which the UI offers as Apply.
func (h *Host) SetExcluded(rel string, excluded bool) error {
	s, err := LoadState(h.stateFile())
	if err != nil {
		return err
	}
	if s.PackID == "" {
		return ErrNoPack
	}
	if err := manifest.ValidatePath(rel); err != nil || !strings.HasPrefix(rel, "mods/") {
		return errors.New("only mods can be excluded")
	}
	_, mods, err := h.ListMods()
	if err != nil {
		return err
	}
	known := false
	for _, m := range mods {
		if m.Path == rel {
			known = true
		}
	}
	if !known {
		return errors.New("that file is not in the running pack")
	}
	ex, err := LoadExcludes(h.excludesFile(s.PackID))
	if err != nil {
		return err
	}
	var kept []string
	for _, p := range ex.Paths {
		if p != rel {
			kept = append(kept, p)
		}
	}
	if excluded {
		kept = append(kept, rel)
	}
	ex.Paths = kept
	return SaveExcludes(h.excludesFile(s.PackID), ex)
}
