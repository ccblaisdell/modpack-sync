package host

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// defaultLevel is the world folder itzg uses when LEVEL is not set.
const defaultLevel = "world"

// Limits for uploads. A world is a folder of region files; these cap a bad upload.
const (
	maxUploadBytes   = 4 << 30 // the zip as sent
	maxUnpackedBytes = 8 << 30 // the sum of its files
	maxUnpackFiles   = 100000
)

var (
	ErrNoPack      = errors.New("no pack is running yet")
	ErrNoWorld     = errors.New("no saved world with that name")
	ErrWorldExists = errors.New("a world with that name is already saved for this pack")
	ErrWorldActive = errors.New("that world is running now; switch to another world first")
	ErrNotWorld    = errors.New("the upload is not a Minecraft world (no level.dat)")
	ErrBadZip      = errors.New("the upload is not a zip file")
	errNoSettings  = errors.New("the pack's server settings are not recorded yet; run sync for this pack once")
)

var worldNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _.-]{0,39}$`)

// ValidWorldName reports whether name can be used as a world folder.
func ValidWorldName(name string) error {
	if !worldNameRE.MatchString(name) || strings.Contains(name, "..") || strings.HasSuffix(name, " ") {
		return fmt.Errorf("world name %q must be 1-40 letters, digits, spaces, _ . or -", name)
	}
	return nil
}

// activeLevel is the world folder the running server uses.
func activeLevel(s State) string {
	if s.World == "" {
		return defaultLevel
	}
	return s.World
}

// WorldInfo describes one world, saved or running.
type WorldInfo struct {
	Name     string    `json:"name"`
	Size     int64     `json:"size_bytes"`
	Modified time.Time `json:"modified"`
	Active   bool      `json:"active"`
}

func (h *Host) packWorlds(pack string) string { return filepath.Join(h.Cfg.Root, "worlds", pack) }
func (h *Host) backupsDir() string            { return filepath.Join(h.Cfg.Root, "backups") }
func (h *Host) incomingDir() string           { return filepath.Join(h.Cfg.Root, "incoming") }
func (h *Host) liveWorld(level string) string { return filepath.Join(h.dataDir(), level) }

// ListWorlds lists the saved worlds of the running pack, plus the running world
// even if it has never been saved.
func (h *Host) ListWorlds() (State, []WorldInfo, error) {
	s, err := LoadState(h.stateFile())
	if err != nil {
		return s, nil, err
	}
	out := []WorldInfo{}
	if s.PackID == "" {
		return s, out, nil
	}
	active := activeLevel(s)
	entries, err := os.ReadDir(h.packWorlds(s.PackID))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return s, nil, err
	}
	seen := map[string]bool{}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return s, nil, err
		}
		size, _ := treeSize(filepath.Join(h.packWorlds(s.PackID), e.Name()))
		out = append(out, WorldInfo{Name: e.Name(), Size: size, Modified: info.ModTime().UTC(), Active: e.Name() == active})
		seen[e.Name()] = true
	}
	if !seen[active] {
		if info, err := os.Stat(h.liveWorld(active)); err == nil && info.IsDir() {
			size, _ := treeSize(h.liveWorld(active))
			out = append(out, WorldInfo{Name: active, Size: size, Modified: info.ModTime().UTC(), Active: true})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return s, out, nil
}

// ListBackups lists backup archives, newest first.
func (h *Host) ListBackups() ([]WorldInfo, error) {
	entries, err := os.ReadDir(h.backupsDir())
	if errors.Is(err, fs.ErrNotExist) {
		return []WorldInfo{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []WorldInfo{}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || e.IsDir() {
			continue
		}
		out = append(out, WorldInfo{Name: e.Name(), Size: info.Size(), Modified: info.ModTime().UTC()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name > out[j].Name })
	return out, nil
}

// Activate makes a saved world the one the server runs. The server stops, the
// running world is saved and backed up, the chosen world is copied in, and the
// server starts again.
func (h *Host) Activate(ctx context.Context, name string) error {
	s, err := LoadState(h.stateFile())
	if err != nil {
		return err
	}
	if s.PackID == "" {
		return ErrNoPack
	}
	if err := ValidWorldName(name); err != nil {
		return err
	}
	if activeLevel(s) == name {
		return nil
	}
	if len(s.Env) == 0 {
		// Checked before anything moves, so a failure leaves the running world alone.
		return errNoSettings
	}
	saved := filepath.Join(h.packWorlds(s.PackID), name)
	if _, err := os.Stat(filepath.Join(saved, "level.dat")); err != nil {
		return ErrNoWorld
	}
	if err := h.stopServer(ctx); err != nil {
		return err
	}
	if err := h.retire(s); err != nil {
		return fmt.Errorf("save current world: %w", err)
	}
	if err := replaceTree(saved, h.liveWorld(name)); err != nil {
		return fmt.Errorf("load %s: %w", name, err)
	}
	s.World = name
	s.UpdatedAt = h.now()
	return h.commitRunning(ctx, s)
}

// ImportWorld saves an uploaded zip as a world of the running pack. The zip may
// hold the world at its root or inside one folder. It does not change the running
// world, and it never replaces a world without overwrite.
func (h *Host) ImportWorld(name, zipPath string, overwrite bool) error {
	s, err := LoadState(h.stateFile())
	if err != nil {
		return err
	}
	if s.PackID == "" {
		return ErrNoPack
	}
	if err := ValidWorldName(name); err != nil {
		return err
	}
	if activeLevel(s) == name {
		return ErrWorldActive
	}
	dst := filepath.Join(h.packWorlds(s.PackID), name)
	if _, err := os.Stat(dst); err == nil && !overwrite {
		return ErrWorldExists
	}
	if err := os.MkdirAll(h.incomingDir(), 0o755); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(h.incomingDir(), "unzip-")
	if err != nil {
		return err
	}
	if err := unzipWorld(zipPath, stage); err != nil {
		os.RemoveAll(stage)
		return err
	}
	if err := os.MkdirAll(h.packWorlds(s.PackID), 0o755); err != nil {
		os.RemoveAll(stage)
		return err
	}
	if err := os.RemoveAll(dst); err != nil {
		os.RemoveAll(stage)
		return err
	}
	return os.Rename(stage, dst)
}

// DeleteWorld removes a saved world of the running pack. The world is backed up
// first, as a before-swap backup, so the deletion can be undone by restoring it.
// If the backup fails, nothing is deleted. The running world cannot be deleted.
func (h *Host) DeleteWorld(name string) error {
	if err := ValidWorldName(name); err != nil {
		return err
	}
	s, err := LoadState(h.stateFile())
	if err != nil {
		return err
	}
	if s.PackID == "" {
		return ErrNoPack
	}
	if activeLevel(s) == name {
		return ErrWorldActive
	}
	saved := filepath.Join(h.packWorlds(s.PackID), name)
	if _, err := os.Stat(filepath.Join(saved, "level.dat")); err != nil {
		return ErrNoWorld
	}
	if err := h.backupWorld(saved, s.PackID, kindBeforeSwap, name); err != nil {
		return fmt.Errorf("back up %s before deleting it: %w", name, err)
	}
	// Best effort: a failed prune only leaves extra backups, and the delete goes ahead.
	_ = h.pruneBackups(s.PackID)
	return os.RemoveAll(saved)
}

// DownloadWorld writes a saved world of the running pack as a zip. The zip has
// the world folder at its root, under the world's name. When name is the running
// world, its live files are saved first so the zip is current.
func (h *Host) DownloadWorld(ctx context.Context, name string, w io.Writer) error {
	s, err := LoadState(h.stateFile())
	if err != nil {
		return err
	}
	if s.PackID == "" {
		return ErrNoPack
	}
	if err := ValidWorldName(name); err != nil {
		return err
	}
	if name == activeLevel(s) {
		if err := h.saveRunningForDownload(ctx, s); err != nil {
			return err
		}
	}
	dir := filepath.Join(h.packWorlds(s.PackID), name)
	if _, err := os.Stat(filepath.Join(dir, "level.dat")); err != nil {
		return ErrNoWorld
	}
	return zipTree(dir, name, w)
}

// saveRunningForDownload copies the live running world into the store. If the
// server answers RCON, it flushes and pauses world writes for the copy, and
// resumes them afterwards. If RCON fails, the server is asleep or stopped, so
// the files are not changing and the copy can go ahead without it.
func (h *Host) saveRunningForDownload(ctx context.Context, s State) error {
	live := h.liveWorld(activeLevel(s))
	if _, err := os.Stat(filepath.Join(live, "level.dat")); err != nil {
		return nil
	}
	if _, err := h.rconCall(ctx, "save-off"); err == nil {
		defer h.rconCall(context.Background(), "save-on")
		// A failed flush still leaves the copy as good as the files on disk.
		h.rconCall(ctx, "save-all flush")
	}
	return h.saveActive(s)
}

// retire saves the running world into the pack's store, backs it up, and removes
// it from the data folder. It does nothing when no world has been generated yet.
// The server must be stopped.
func (h *Host) retire(s State) error {
	if s.PackID == "" {
		return nil
	}
	level := activeLevel(s)
	live := h.liveWorld(level)
	if _, err := os.Stat(filepath.Join(live, "level.dat")); err != nil {
		return removeIfExists(live)
	}
	if err := replaceTree(live, filepath.Join(h.packWorlds(s.PackID), level)); err != nil {
		return err
	}
	if err := h.backupWorld(live, s.PackID, kindBeforeSwap, level); err != nil {
		return err
	}
	// Best effort: a failed prune only leaves extra backups, and the switch goes ahead.
	_ = h.pruneBackups(s.PackID)
	return os.RemoveAll(live)
}

// saveActive copies the running world into the pack's store, without a backup.
// Stop calls it so the saved copy is current.
func (h *Host) saveActive(s State) error {
	if s.PackID == "" {
		return nil
	}
	level := activeLevel(s)
	live := h.liveWorld(level)
	if _, err := os.Stat(filepath.Join(live, "level.dat")); err != nil {
		return nil
	}
	if err := os.MkdirAll(h.packWorlds(s.PackID), 0o755); err != nil {
		return err
	}
	return replaceTree(live, filepath.Join(h.packWorlds(s.PackID), level))
}

// pickWorld returns the most recently saved world of a pack, or "" if it has none.
func (h *Host) pickWorld(pack string) string {
	entries, err := os.ReadDir(h.packWorlds(pack))
	if err != nil {
		return ""
	}
	var best string
	var bestTime time.Time
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if _, err := os.Stat(filepath.Join(h.packWorlds(pack), e.Name(), "level.dat")); err != nil {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if best == "" || info.ModTime().After(bestTime) {
			best, bestTime = e.Name(), info.ModTime()
		}
	}
	return best
}

// backupWorld archives a world folder into the backups folder, named for its pack,
// kind and world (see backupFileName).
func (h *Host) backupWorld(src, pack, kind, world string) error {
	if err := os.MkdirAll(h.backupsDir(), 0o755); err != nil {
		return err
	}
	dst := filepath.Join(h.backupsDir(), backupFileName(h.now(), pack, kind, world))
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	base := filepath.Base(src)
	err = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() && !d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(src, p)
		info, err := d.Info()
		if err != nil {
			return err
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = path.Join(base, filepath.ToSlash(rel))
		if d.IsDir() {
			hdr.Name += "/"
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		_, err = io.Copy(tw, in)
		return err
	})
	if cerr := tw.Close(); err == nil {
		err = cerr
	}
	if cerr := gz.Close(); err == nil {
		err = cerr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(dst)
	}
	return err
}

// commitRunning writes the compose file for s's world, saves state, and starts the server.
func (h *Host) commitRunning(ctx context.Context, s State) error {
	if len(s.Env) == 0 {
		// Without the loader settings the server would start as vanilla.
		return errNoSettings
	}
	env := map[string]string{}
	for k, v := range s.Env {
		env[k] = v
	}
	env["LEVEL"] = activeLevel(s)
	// The compose file bind-mounts the password, so it must exist before docker starts.
	if err := h.ensureRCONPassword(); err != nil {
		return err
	}
	if err := os.WriteFile(h.composeFile(), []byte(RenderCompose(h.Cfg, env)), 0o644); err != nil {
		return err
	}
	if err := SaveState(h.stateFile(), s); err != nil {
		return err
	}
	if err := h.clearPauseMarker(); err != nil {
		return err
	}
	_, err := h.Runner.Run(ctx, h.Cfg.Root, "docker", "compose", "-f", h.composeFile(), "up", "-d")
	return err
}

// clearPauseMarker removes the auto-pause marker. A server that is starting cannot
// be paused, so a marker left by an earlier stop must not make the new server look asleep.
func (h *Host) clearPauseMarker() error {
	return removeIfExists(filepath.Join(h.dataDir(), ".paused"))
}

func (h *Host) stopServer(ctx context.Context) error {
	if !h.composeExists() {
		return nil
	}
	// A paused server ignores the stop signal until it runs again, so wake it first.
	if h.Paused() {
		h.Runner.Run(ctx, h.Cfg.Root, "docker", "exec", h.Cfg.ContainerName, "pkill", "-CONT", "java")
		if err := h.clearPauseMarker(); err != nil {
			return err
		}
	}
	_, err := h.Runner.Run(ctx, h.Cfg.Root, "docker", "compose", "-f", h.composeFile(), "stop")
	return err
}

// ---- file helpers

func removeIfExists(p string) error {
	if err := os.RemoveAll(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// replaceTree copies src to dst, replacing dst. dst is only swapped in once the copy is complete.
func replaceTree(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dst), filepath.Base(dst)+".tmp-")
	if err != nil {
		return err
	}
	if err := copyTree(src, tmp); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	if err := os.RemoveAll(dst); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

// copyTree copies the regular files and folders under src into dst. Symlinks are skipped.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(target, 0o755)
		case d.Type().IsRegular():
			return copyFile(p, target)
		default:
			return nil
		}
	})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func treeSize(dir string) (int64, error) {
	var total int64
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		return nil
	})
	return total, err
}

// unzipWorld extracts a world zip into dst. It accepts the world at the zip's
// root or inside one top-level folder, and refuses paths that leave dst, symlinks,
// and archives over the size limits.
func unzipWorld(zipPath, dst string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return ErrBadZip
	}
	defer zr.Close()
	if len(zr.File) > maxUnpackFiles {
		return fmt.Errorf("the world has more than %d files", maxUnpackFiles)
	}
	var total uint64
	for _, f := range zr.File {
		total += f.UncompressedSize64
	}
	if total > maxUnpackedBytes {
		return errors.New("the world is larger than 8 GiB unpacked")
	}

	prefix, err := worldPrefix(zr.File)
	if err != nil {
		return err
	}
	for _, f := range zr.File {
		if !strings.HasPrefix(f.Name, prefix) {
			continue
		}
		rel := strings.TrimPrefix(f.Name, prefix)
		if rel == "" || rel == "/" {
			continue
		}
		if strings.Contains(rel, `\`) || path.IsAbs(rel) || path.Clean(rel) != strings.TrimSuffix(rel, "/") || strings.HasPrefix(path.Clean(rel), "..") {
			return fmt.Errorf("unsafe path in the zip: %q", f.Name)
		}
		if f.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("symlinks are not allowed: %q", f.Name)
		}
		target := filepath.Join(dst, filepath.FromSlash(rel))
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := writeZipFile(f, target); err != nil {
			return err
		}
	}
	if _, err := os.Stat(filepath.Join(dst, "level.dat")); err != nil {
		return ErrNotWorld
	}
	return nil
}

// worldPrefix finds the folder inside the zip that holds level.dat: "" for the
// root, or "<folder>/" for one top-level folder.
func worldPrefix(files []*zip.File) (string, error) {
	for _, f := range files {
		if f.Name == "level.dat" {
			return "", nil
		}
	}
	for _, f := range files {
		dir, file := path.Split(f.Name)
		if file == "level.dat" && dir != "" && strings.Count(strings.TrimSuffix(dir, "/"), "/") == 0 {
			return dir, nil
		}
	}
	return "", ErrNotWorld
}

func writeZipFile(f *zip.File, target string) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	in, err := f.Open()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(target)
	if err != nil {
		return err
	}
	// Copy at most the declared size plus one byte, so a lying header cannot fill the disk.
	n, err := io.Copy(out, io.LimitReader(in, int64(f.UncompressedSize64)+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > int64(f.UncompressedSize64) {
		err = fmt.Errorf("%q is larger than its header says", f.Name)
	}
	return err
}

// zipTree writes dir as a zip with every entry under prefix/.
func zipTree(dir, prefix string, w io.Writer) error {
	zw := zip.NewWriter(w)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() && !d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		name := path.Join(prefix, filepath.ToSlash(rel))
		if d.IsDir() {
			if rel == "." {
				return nil
			}
			_, err := zw.Create(name + "/")
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		hdr, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		hdr.Name = name
		hdr.Method = zip.Deflate
		fw, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		_, err = io.Copy(fw, in)
		return err
	})
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	return err
}
