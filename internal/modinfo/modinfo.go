// Package modinfo reads what an instance folder holds: its mods, resource packs
// and shader packs with names and versions taken from each jar's metadata, and
// the facts Pack Share shows about an instance (last played, size, worlds).
//
// Everything here only reads. Jar metadata is cached per file (path, size and
// modification time), and folder sizes are cached per folder tree, so a poll
// that finds nothing changed does almost no work.
package modinfo

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// Kinds of entry in a mod list.
const (
	KindMod          = "mod"
	KindResourcePack = "resourcepack"
	KindShaderPack   = "shaderpack"
)

// disabledSuffix is appended to a jar or pack that the user has switched off.
const disabledSuffix = ".disabled"

// maxEntryBytes caps how much of one metadata file inside a jar is read. Larger
// entries are skipped, so a hostile or broken jar cannot use much memory.
const maxEntryBytes = 1 << 20

// maxCacheEntries bounds the jar cache. It is cleared when full, which only
// costs one re-read per jar.
const maxCacheEntries = 50000

// Mod is one entry of an instance's mod list.
type Mod struct {
	Name     string `json:"name"`              // display name, from the jar or the file name
	Version  string `json:"version,omitempty"` // version from the jar, if it says
	File     string `json:"file"`              // file or folder name on disk, as it is
	Kind     string `json:"kind"`              // KindMod, KindResourcePack or KindShaderPack
	Disabled bool   `json:"disabled,omitempty"`
}

// jarMeta is what one jar's metadata says.
type jarMeta struct {
	name    string
	version string
}

type jarKey struct {
	path  string
	size  int64
	mtime int64
}

var jarCache = struct {
	sync.Mutex
	m map[jarKey]jarMeta
}{m: map[jarKey]jarMeta{}}

// jarParses counts real jar reads, so tests can check the cache is used.
var jarParses atomic.Int64

// ModList returns the mods, resource packs and shader packs of an instance folder,
// sorted by name. launcher is the launcher name; for CurseForge, names come from
// installedAddons when the file matches. A missing folder is not an error.
func ModList(instanceDir, launcher string) ([]Mod, error) {
	mods := []Mod{}
	roots := []struct {
		dir  string
		kind string
		ext  string // the extension of a file entry, without the .disabled suffix
	}{
		{"mods", KindMod, ".jar"},
		{"resourcepacks", KindResourcePack, ".zip"},
		{"shaderpacks", KindShaderPack, ".zip"},
	}
	for _, root := range roots {
		entries, err := os.ReadDir(filepath.Join(instanceDir, root.dir))
		if err != nil {
			continue // a missing folder simply has nothing in it
		}
		for _, e := range entries {
			name := e.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			core := strings.TrimSuffix(name, disabledSuffix)
			disabled := core != name
			path := filepath.Join(instanceDir, root.dir, name)
			switch {
			case e.IsDir():
				if root.kind == KindMod || disabled {
					continue
				}
				mods = append(mods, Mod{Name: name, File: name, Kind: root.kind})
			case e.Type().IsRegular() && strings.HasSuffix(strings.ToLower(core), root.ext):
				fi, err := e.Info()
				if err != nil {
					continue
				}
				fallback := strings.TrimSuffix(core, filepath.Ext(core))
				m := Mod{Name: fallback, File: name, Kind: root.kind, Disabled: disabled}
				if root.kind == KindMod {
					meta := cachedJarMeta(path, fi.Size(), fi.ModTime().UnixNano(), fallback)
					m.Name, m.Version = meta.name, meta.version
				}
				mods = append(mods, m)
			}
		}
	}
	if launcher == "curseforge" {
		names := addonNames(instanceDir)
		for i := range mods {
			if n, ok := names[mods[i].File]; ok {
				mods[i].Name = n
			} else if n, ok := names[strings.TrimSuffix(mods[i].File, disabledSuffix)]; ok {
				mods[i].Name = n
			}
		}
	}
	sort.SliceStable(mods, func(i, j int) bool {
		a, b := strings.ToLower(mods[i].Name), strings.ToLower(mods[j].Name)
		if a != b {
			return a < b
		}
		return mods[i].File < mods[j].File
	})
	return mods, nil
}

// Count returns how many entries are enabled mods, the number Pack Share reports as "N mods".
func Count(mods []Mod) int {
	n := 0
	for _, m := range mods {
		if m.Kind == KindMod && !m.Disabled {
			n++
		}
	}
	return n
}

// HashList returns the SHA-256 (hex) of a mod list as JSON. The list must already
// be in ModList's order, which is what makes the hash stable.
func HashList(mods []Mod) string {
	data, _ := json.Marshal(mods)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// addonNames maps a CurseForge instance's file names to the addon names it records.
// A missing or unreadable minecraftinstance.json gives an empty map.
func addonNames(dir string) map[string]string {
	out := map[string]string{}
	data, err := os.ReadFile(filepath.Join(dir, "minecraftinstance.json"))
	if err != nil {
		return out
	}
	var src struct {
		InstalledAddons []struct {
			Name           string `json:"name"`
			FileNameOnDisk string `json:"fileNameOnDisk"`
		} `json:"installedAddons"`
	}
	if json.Unmarshal(data, &src) != nil {
		return out
	}
	for _, a := range src.InstalledAddons {
		if a.FileNameOnDisk != "" && strings.TrimSpace(a.Name) != "" {
			out[a.FileNameOnDisk] = a.Name
		}
	}
	return out
}

// cachedJarMeta returns the metadata of one jar, reading it only when the file's
// path, size or modification time differs from the last read.
func cachedJarMeta(path string, size, mtime int64, fallback string) jarMeta {
	key := jarKey{path: path, size: size, mtime: mtime}
	jarCache.Lock()
	meta, ok := jarCache.m[key]
	jarCache.Unlock()
	if ok {
		if meta.name == "" {
			meta.name = fallback
		}
		return meta
	}
	meta = readJarMeta(path, fallback)
	jarCache.Lock()
	if len(jarCache.m) >= maxCacheEntries {
		jarCache.m = map[jarKey]jarMeta{}
	}
	jarCache.m[key] = meta
	jarCache.Unlock()
	return meta
}

// readJarMeta reads a jar's mod metadata. It never fails: a jar that cannot be
// read, or has no usable metadata, gets fallback as its name and no version.
func readJarMeta(path, fallback string) (out jarMeta) {
	out = jarMeta{name: fallback}
	defer func() {
		if recover() != nil { // a malformed archive must not take the app down
			out = jarMeta{name: fallback}
		}
	}()
	jarParses.Add(1)
	zr, err := zip.OpenReader(path)
	if err != nil {
		return out
	}
	defer zr.Close()
	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[f.Name] = f
	}
	read := func(name string) (string, bool) {
		f := files[name]
		if f == nil || f.UncompressedSize64 > maxEntryBytes {
			return "", false
		}
		rc, err := f.Open()
		if err != nil {
			return "", false
		}
		defer rc.Close()
		b, err := io.ReadAll(io.LimitReader(rc, maxEntryBytes+1))
		if err != nil || len(b) > maxEntryBytes {
			return "", false
		}
		return string(b), true
	}

	if s, ok := read("fabric.mod.json"); ok {
		if n, v, ok := parseFabric(s); ok {
			return jarMeta{name: n, version: v}
		}
	}
	if s, ok := read("quilt.mod.json"); ok {
		if n, v, ok := parseQuilt(s); ok {
			return jarMeta{name: n, version: v}
		}
	}
	for _, name := range []string{"META-INF/neoforge.mods.toml", "META-INF/mods.toml"} {
		s, ok := read(name)
		if !ok {
			continue
		}
		display, version, modID := parseModsTOML(s)
		if display == "" && modID == "" && version == "" {
			continue
		}
		if version == "${file.jarVersion}" || version == "" {
			version = ""
			if mf, ok := read("META-INF/MANIFEST.MF"); ok {
				version = manifestValue(mf, "Implementation-Version")
			}
		}
		name := display
		if name == "" {
			name = modID
		}
		if name == "" {
			name = fallback
		}
		return jarMeta{name: name, version: version}
	}
	return out
}

// parseFabric reads fabric.mod.json: name (or id) and version.
func parseFabric(s string) (name, version string, ok bool) {
	var j struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if json.Unmarshal([]byte(s), &j) != nil {
		return "", "", false
	}
	name = j.Name
	if name == "" {
		name = j.ID
	}
	return name, j.Version, name != ""
}

// parseQuilt reads quilt.mod.json: quilt_loader.metadata.name (or id) and quilt_loader.version.
func parseQuilt(s string) (name, version string, ok bool) {
	var j struct {
		QuiltLoader struct {
			ID       string `json:"id"`
			Version  string `json:"version"`
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		} `json:"quilt_loader"`
	}
	if json.Unmarshal([]byte(s), &j) != nil {
		return "", "", false
	}
	name = j.QuiltLoader.Metadata.Name
	if name == "" {
		name = j.QuiltLoader.ID
	}
	return name, j.QuiltLoader.Version, name != ""
}

// manifestValue returns the value of the first header named key in a MANIFEST.MF.
// Header names are case-insensitive.
func manifestValue(s, key string) string {
	for _, line := range strings.Split(s, "\n") {
		k, v, ok := strings.Cut(strings.TrimRight(line, "\r"), ":")
		if ok && strings.EqualFold(strings.TrimSpace(k), key) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
