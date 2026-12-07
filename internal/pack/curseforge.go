package pack

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

const (
	cfInstanceFile = "minecraftinstance.json"
	cfBackupDir    = ".packshare"
	cfBackupFile   = "minecraftinstance.prev.json"
)

// instanceIDKeys are per-addon fields that hold the owning instance's ID, if present.
var instanceIDKeys = []string{"instanceID", "instanceId", "instanceGuid"}

// decodeObject parses a JSON object, keeping numbers exact (json.Number), so keys
// this tool does not understand survive a rewrite unchanged.
func decodeObject(data []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	if m == nil {
		return nil, fmt.Errorf("expected a JSON object")
	}
	return m, nil
}

// applyCurseForgeJSON rewrites the instance's minecraftinstance.json from the
// pack's launcher_meta. Unknown keys are preserved. The previous file is kept in
// .packshare/minecraftinstance.prev.json.
func applyCurseForgeJSON(dir string, rawMeta []byte) error {
	var meta cfMeta
	if err := json.Unmarshal(rawMeta, &meta); err != nil {
		return fmt.Errorf("launcher_meta: %w", err)
	}
	path := filepath.Join(dir, cfInstanceFile)
	old, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("reading %s: %w", cfInstanceFile, err)
	}
	top, err := decodeObject(old)
	if err != nil {
		return fmt.Errorf("parsing %s: %w", cfInstanceFile, err)
	}

	backupDir := filepath.Join(dir, cfBackupDir)
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(backupDir, cfBackupFile), old, 0o644); err != nil {
		return err
	}

	guid, _ := top["guid"].(string)
	top["installPath"] = dir + string(filepath.Separator)
	if meta.GameVersion != "" {
		top["gameVersion"] = meta.GameVersion
	}
	if len(meta.BaseModLoader) > 0 {
		bml, err := decodeObject(meta.BaseModLoader)
		if err != nil {
			return fmt.Errorf("launcher_meta baseModLoader: %w", err)
		}
		top["baseModLoader"] = bml
	}

	addons := make([]any, 0, len(meta.InstalledAddons))
	for _, raw := range meta.InstalledAddons {
		entry, err := decodeObject(raw)
		if err != nil {
			return fmt.Errorf("launcher_meta installedAddons: %w", err)
		}
		name, _ := entry["fileNameOnDisk"].(string)
		var first string
		if fps, ok := entry["filePaths"].([]any); ok && len(fps) > 0 {
			first, _ = fps[0].(string)
		}
		rel := addonRelPath(meta.InstallPath, first, name)
		entry["filePaths"] = []any{filepath.Join(dir, filepath.FromSlash(rel))}
		for _, k := range instanceIDKeys {
			if _, ok := entry[k].(string); ok && guid != "" {
				entry[k] = guid
			}
		}
		addons = append(addons, entry)
	}
	top["installedAddons"] = addons

	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(out, '\n'), 0o644)
}
