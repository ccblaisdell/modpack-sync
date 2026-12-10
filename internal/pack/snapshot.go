package pack

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ccblaisdell/modpack-sync/internal/launcher"
	"github.com/ccblaisdell/modpack-sync/internal/manifest"
	"github.com/ccblaisdell/modpack-sync/internal/modrinthdb"
)

// MaxFileSize is the largest file a pack may contain. Bigger files are skipped with a warning.
const MaxFileSize = 512 << 20

// Result is the publishable state of one local instance.
type Result struct {
	Files        []manifest.File
	Local        map[string]string // sha256 -> absolute path of a copy on this PC
	Minecraft    string
	Loader       manifest.Loader
	LauncherMeta json.RawMessage // CurseForge only
}

// Snapshot reads an instance and returns its files, hashed, plus the launcher
// details a subscriber needs. Files outside the synced roots are not read, except
// options.txt. Warnings (skipped files) go to log, which may be nil.
func Snapshot(inst launcher.Instance, log *slog.Logger) (Result, error) {
	if log == nil {
		log = slog.Default()
	}
	rels, err := collectPaths(inst.Dir)
	if err != nil {
		return Result{}, err
	}
	res := Result{Local: map[string]string{}}
	present := map[string]bool{}
	for _, rel := range rels {
		if err := manifest.ValidatePath(rel); err != nil {
			log.Warn("skipping file that a pack cannot contain", "path", rel, "err", err)
			continue
		}
		local := filepath.Join(inst.Dir, filepath.FromSlash(rel))
		fi, err := os.Stat(local)
		if err != nil {
			return Result{}, err
		}
		if fi.Size() > MaxFileSize {
			log.Warn("skipping file larger than 512 MiB", "path", rel, "size", fi.Size())
			continue
		}
		sum, n, err := hashFile(local)
		if err != nil {
			return Result{}, err
		}
		res.Files = append(res.Files, manifest.File{Path: rel, SHA256: sum, Size: n})
		present[rel] = true
		if _, ok := res.Local[sum]; !ok {
			res.Local[sum] = local
		}
	}
	if res.Files == nil {
		res.Files = []manifest.File{}
	}

	switch inst.Launcher {
	case launcher.NameCurseForge:
		meta, err := curseForgeSnapshot(inst.Dir, present, log)
		if err != nil {
			return Result{}, err
		}
		res.LauncherMeta = meta.raw
		res.Minecraft = meta.minecraft
		res.Loader = meta.loader
	case launcher.NameModrinth:
		res.Minecraft, res.Loader = modrinthVersions(inst, log)
	}
	return res, nil
}

// collectPaths lists the files under the synced roots plus options.txt, as
// forward-slash paths relative to the instance folder, sorted.
func collectPaths(dir string) ([]string, error) {
	var rels []string
	for _, root := range manifest.SyncedRoots {
		base := filepath.Join(dir, root)
		fi, err := os.Stat(base)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !fi.IsDir() {
			continue
		}
		err = filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !d.Type().IsRegular() {
				return nil // symlinks and other special files are not synced
			}
			rel, err := filepath.Rel(dir, p)
			if err != nil {
				return err
			}
			rels = append(rels, filepath.ToSlash(rel))
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if fi, err := os.Stat(filepath.Join(dir, manifest.OptionsFile)); err == nil && fi.Mode().IsRegular() {
		rels = append(rels, manifest.OptionsFile)
	}
	sort.Strings(rels)
	return rels, nil
}

// hashFile returns the lower-case hex SHA-256 and the byte count of a file.
func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// fileMatches reports whether path exists with the size and hash of f.
func fileMatches(path string, f manifest.File) (bool, error) {
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !fi.Mode().IsRegular() || fi.Size() != f.Size {
		return false, nil
	}
	sum, _, err := hashFile(path)
	if err != nil {
		return false, err
	}
	return sum == f.SHA256, nil
}

// modrinthVersions returns the Minecraft version and loader of a Modrinth instance.
// Newer app versions keep them in app.db (read through modrinthdb); older ones
// write profiles/<x>/profile.json. Empty values mean neither said.
func modrinthVersions(inst launcher.Instance, log *slog.Logger) (string, manifest.Loader) {
	if inst.DataDir != "" {
		info, ok, err := modrinthdb.Lookup(inst.DataDir, inst.Name)
		switch {
		case err != nil:
			log.Warn("cannot read the Modrinth App database, trying profile.json", "err", err)
		case ok:
			return info.Minecraft, manifest.Loader{Type: info.Loader, Version: info.LoaderVersion}
		}
	}
	return modrinthProfile(inst.Dir)
}

// modrinthProfile reads the game version and loader from profiles/<x>/profile.json,
// which older Modrinth App versions write.
func modrinthProfile(dir string) (string, manifest.Loader) {
	data, err := os.ReadFile(filepath.Join(dir, "profile.json"))
	if err != nil {
		return "", manifest.Loader{}
	}
	var p struct {
		GameVersion   string `json:"game_version"`
		Loader        string `json:"loader"`
		LoaderVersion string `json:"loader_version"`
	}
	if json.Unmarshal(data, &p) != nil {
		return "", manifest.Loader{}
	}
	return p.GameVersion, manifest.Loader{Type: strings.ToLower(p.Loader), Version: p.LoaderVersion}
}

// cfMeta is the launcher_meta of a CurseForge manifest. The publisher's
// installedAddons entries are kept verbatim; the subscriber re-paths them.
type cfMeta struct {
	InstallPath     string            `json:"installPath,omitempty"` // publisher's instance folder
	GameVersion     string            `json:"gameVersion,omitempty"`
	BaseModLoader   json.RawMessage   `json:"baseModLoader,omitempty"`
	InstalledAddons []json.RawMessage `json:"installedAddons"`
}

// curseForgeSnapshot builds launcher_meta from minecraftinstance.json, keeping
// only the addons whose file is in the snapshot (present).
type cfSnapshot struct {
	raw       json.RawMessage
	minecraft string
	loader    manifest.Loader
}

func curseForgeSnapshot(dir string, present map[string]bool, log *slog.Logger) (cfSnapshot, error) {
	var out cfSnapshot
	data, err := os.ReadFile(filepath.Join(dir, cfInstanceFile))
	if err != nil {
		return out, fmt.Errorf("reading %s: %w", cfInstanceFile, err)
	}
	var src struct {
		InstallPath     string            `json:"installPath"`
		GameVersion     string            `json:"gameVersion"`
		BaseModLoader   json.RawMessage   `json:"baseModLoader"`
		InstalledAddons []json.RawMessage `json:"installedAddons"`
	}
	if err := json.Unmarshal(data, &src); err != nil {
		return out, fmt.Errorf("parsing %s: %w", cfInstanceFile, err)
	}
	meta := cfMeta{
		InstallPath:     src.InstallPath,
		GameVersion:     src.GameVersion,
		BaseModLoader:   src.BaseModLoader,
		InstalledAddons: []json.RawMessage{},
	}
	for _, raw := range src.InstalledAddons {
		var a struct {
			FileNameOnDisk string   `json:"fileNameOnDisk"`
			FilePaths      []string `json:"filePaths"`
		}
		if err := json.Unmarshal(raw, &a); err != nil || a.FileNameOnDisk == "" {
			continue
		}
		rel := addonRelPath(src.InstallPath, firstString(a.FilePaths), a.FileNameOnDisk)
		if !present[rel] {
			log.Info("addon not in the synced files, left out of the pack", "file", a.FileNameOnDisk)
			continue
		}
		meta.InstalledAddons = append(meta.InstalledAddons, raw)
	}
	out.raw, err = json.Marshal(meta)
	if err != nil {
		return out, err
	}
	out.minecraft = src.GameVersion
	out.loader = parseBaseModLoader(src.BaseModLoader)
	return out, nil
}

// parseBaseModLoader turns CurseForge's {"name": "fabric-0.16.9"} into a Loader.
func parseBaseModLoader(raw json.RawMessage) manifest.Loader {
	// Real files look like {"name": "fabric-0.20.1-1.20.1", "forgeVersion": "0.20.1"}:
	// forgeVersion holds the loader version for every loader type.
	var b struct {
		Name         string `json:"name"`
		ForgeVersion string `json:"forgeVersion"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &b) != nil || b.Name == "" {
		return manifest.Loader{}
	}
	typ, ver, _ := strings.Cut(b.Name, "-")
	if b.ForgeVersion != "" {
		ver = b.ForgeVersion
	}
	return manifest.Loader{Type: strings.ToLower(typ), Version: ver}
}

// addonRelPath returns the synced-folder path (forward slashes) of an addon file:
// its filePath relative to the publisher's install path, or mods/<file> if that
// cannot be worked out.
func addonRelPath(installPath, filePath, fileNameOnDisk string) string {
	if filePath != "" && installPath != "" {
		ip := strings.TrimRight(strings.ReplaceAll(installPath, `\`, "/"), "/")
		fp := strings.ReplaceAll(filePath, `\`, "/")
		if rest, ok := strings.CutPrefix(fp, ip+"/"); ok && manifest.ValidatePath(rest) == nil {
			return rest
		}
	}
	return "mods/" + fileNameOnDisk
}

func firstString(list []string) string {
	if len(list) == 0 {
		return ""
	}
	return list[0]
}
