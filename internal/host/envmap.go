// Package host runs one Pack Share pack as a Minecraft server in a Docker
// container (itzg/minecraft-server). It materializes a published version into a
// data directory, swaps packs safely, and starts or stops the container.
package host

import (
	"fmt"
	"strings"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// ItzgEnv returns the itzg/minecraft-server environment that installs the
// manifest's Minecraft version and mod loader. Loader names are free-form in
// manifests, so anything unknown is an error rather than a guess.
func ItzgEnv(m manifest.Manifest) (map[string]string, error) {
	if m.Minecraft == "" {
		return nil, fmt.Errorf("manifest has no minecraft version")
	}
	if m.Loader.Version == "" {
		return nil, fmt.Errorf("manifest has no %s loader version", m.Loader.Type)
	}
	env := map[string]string{
		"EULA":    "TRUE",
		"VERSION": m.Minecraft,
	}
	switch strings.ToLower(m.Loader.Type) {
	case "neoforge":
		env["TYPE"] = "NEOFORGE"
		env["NEOFORGE_VERSION"] = m.Loader.Version
	case "forge":
		env["TYPE"] = "FORGE"
		env["FORGE_VERSION"] = m.Loader.Version
	case "fabric":
		env["TYPE"] = "FABRIC"
		env["FABRIC_LOADER_VERSION"] = m.Loader.Version
	case "quilt":
		env["TYPE"] = "QUILT"
		env["QUILT_LOADER_VERSION"] = m.Loader.Version
	default:
		return nil, fmt.Errorf("unsupported mod loader %q", m.Loader.Type)
	}
	return env, nil
}
