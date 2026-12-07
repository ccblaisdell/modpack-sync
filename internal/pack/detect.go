package pack

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/ccblaisdell/modpack-sync/internal/launcher"
	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// KnownVersions returns the Minecraft version and loader an instance is known to
// use, without hashing its files. Empty values mean the launcher did not say.
func KnownVersions(inst launcher.Instance) (string, manifest.Loader) {
	switch inst.Launcher {
	case launcher.NameModrinth:
		return modrinthVersions(inst, slog.Default())
	case launcher.NameCurseForge:
		data, err := os.ReadFile(filepath.Join(inst.Dir, cfInstanceFile))
		if err != nil {
			return "", manifest.Loader{}
		}
		var src struct {
			GameVersion   string          `json:"gameVersion"`
			BaseModLoader json.RawMessage `json:"baseModLoader"`
		}
		if json.Unmarshal(data, &src) != nil {
			return "", manifest.Loader{}
		}
		return src.GameVersion, parseBaseModLoader(src.BaseModLoader)
	}
	return "", manifest.Loader{}
}
