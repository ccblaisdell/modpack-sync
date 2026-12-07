// Package manifest defines the version manifest that the Pack Share server
// stores and serves, and the rules a manifest must follow.
package manifest

import (
	"encoding/json"
	"time"
)

// Launcher values. A pack only ever syncs within the launcher it was built in.
const (
	LauncherModrinth   = "modrinth"
	LauncherCurseForge = "curseforge"
)

// MaxLauncherMetaBytes caps the launcher_meta blob of one manifest.
const MaxLauncherMetaBytes = 8 << 20 // 8 MiB

// OptionsFile is the one file outside the synced roots that is allowed.
const OptionsFile = "options.txt"

// SyncedRoots are the top-level directories a pack may contain files under.
var SyncedRoots = []string{
	"mods",
	"config",
	"defaultconfigs",
	"kubejs",
	"resourcepacks",
	"shaderpacks",
	"scripts",
}

// Manifest describes one published version of a pack.
type Manifest struct {
	PackID      string    `json:"pack_id"`
	Version     int       `json:"version"`
	Name        string    `json:"name"`
	Launcher    string    `json:"launcher"`
	Minecraft   string    `json:"minecraft"`
	Loader      Loader    `json:"loader"`
	Note        string    `json:"note"`
	PublishedBy string    `json:"published_by"`
	PublishedAt time.Time `json:"published_at"`
	Files       []File    `json:"files"`
	// LauncherMeta carries launcher-specific data that is not a file. For
	// CurseForge it holds installedAddons, baseModLoader and gameVersion.
	LauncherMeta json.RawMessage `json:"launcher_meta,omitempty"`
}

// Loader is the mod loader and its version, for example fabric 0.16.9.
type Loader struct {
	Type    string `json:"type"`
	Version string `json:"version"`
}

// File is one file in the pack. The bytes live in the blob store under SHA256.
type File struct {
	Path   string  `json:"path"`
	SHA256 string  `json:"sha256"`
	Size   int64   `json:"size"`
	Source *Source `json:"source,omitempty"`
}

// Source records where a file came from, so clients can look up its metadata.
type Source struct {
	Modrinth   *ModrinthSource   `json:"modrinth,omitempty"`
	CurseForge *CurseForgeSource `json:"curseforge,omitempty"`
}

// ModrinthSource identifies a Modrinth project and version.
type ModrinthSource struct {
	Project string `json:"project"`
	Version string `json:"version"`
}

// CurseForgeSource identifies a CurseForge project and file. The plan does not
// fix this shape yet; these fields follow the CurseForge API's numeric IDs.
type CurseForgeSource struct {
	Project int64 `json:"project"`
	File    int64 `json:"file"`
}
