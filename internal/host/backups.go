package host

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ScheduledEvery is how often a backup is taken automatically.
const ScheduledEvery = 24 * time.Hour

// Retention. Every backup is written with a name that holds its pack, kind and
// world. pruneBackups applies these after each backup is written.
const (
	// scheduledKeepRunning is how many scheduled backups the running pack keeps.
	scheduledKeepRunning = 14
	// scheduledKeepOther is how many scheduled backups each other pack keeps. Files
	// with no pack in their name (older versions) count as one more pack.
	scheduledKeepOther = 3
	// beforeSwapKeepDays is the age in days after which a before-swap backup is deleted.
	beforeSwapKeepDays = 30
	// beforeSwapKeepMin is how many of the newest before-swap backups each pack keeps,
	// whatever their age.
	beforeSwapKeepMin = 5
)

// Backup kinds, as they appear in backup file names.
const (
	kindScheduled  = "scheduled"
	kindBeforeSwap = "before-swap"
)

const (
	stampLayout = "20060102-150405"
	nameSep     = "__"
)

// backupName is one backup archive, parsed from its file name.
type backupName struct {
	Name  string
	Stamp time.Time
	Pack  string // "" for names from before the pack was recorded
	Kind  string // kindScheduled or kindBeforeSwap
	World string
}

// backupFileName is the file name for a new backup:
// "<stamp>__<pack>__<kind>__<world>.tar.gz". Pack IDs never contain "_", so the
// name splits cleanly; the world is last and may hold anything a world name allows.
func backupFileName(t time.Time, pack, kind, world string) string {
	return t.Format(stampLayout) + nameSep + pack + nameSep + kind + nameSep + world + ".tar.gz"
}

// parseBackupName reads a backup file name. It accepts the current form and the
// older "<stamp>-<kind>-<world>.tar.gz" form, which gives pack "". Any other name
// is not a backup, and ok is false.
func parseBackupName(name string) (stamp time.Time, pack, kind, world string, ok bool) {
	base, found := strings.CutSuffix(name, ".tar.gz")
	if !found || len(base) < len(stampLayout) {
		return time.Time{}, "", "", "", false
	}
	stamp, err := time.Parse(stampLayout, base[:len(stampLayout)])
	if err != nil {
		return time.Time{}, "", "", "", false
	}
	rest := base[len(stampLayout):]
	if strings.HasPrefix(rest, nameSep) {
		parts := strings.SplitN(base, nameSep, 4)
		if len(parts) != 4 || parts[1] == "" || parts[3] == "" {
			return time.Time{}, "", "", "", false
		}
		if parts[2] != kindScheduled && parts[2] != kindBeforeSwap {
			return time.Time{}, "", "", "", false
		}
		return stamp, parts[1], parts[2], parts[3], true
	}
	for _, k := range []string{kindScheduled, kindBeforeSwap} {
		if w, found := strings.CutPrefix(rest, "-"+k+"-"); found && w != "" {
			return stamp, "", k, w, true
		}
	}
	return time.Time{}, "", "", "", false
}

// backupList lists the backup archives in the backups folder, newest first by stamp.
// Names that are not backups are skipped.
func (h *Host) backupList() ([]backupName, error) {
	entries, err := os.ReadDir(h.backupsDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []backupName
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		stamp, pack, kind, world, ok := parseBackupName(e.Name())
		if !ok {
			continue
		}
		out = append(out, backupName{Name: e.Name(), Stamp: stamp, Pack: pack, Kind: kind, World: world})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Stamp.Equal(out[j].Stamp) {
			return out[i].Stamp.After(out[j].Stamp)
		}
		return out[i].Name > out[j].Name
	})
	return out, nil
}

var (
	ErrNoBackup   = errors.New("no backup with that name")
	ErrNoWorldYet = errors.New("no world has been made yet, so there is nothing to back up")
	ErrBadArchive = errors.New("the backup is not a world archive")
)

// ScheduledBackup saves the running world and writes a scheduled backup. While the
// server runs, saving is paused so the files are not written during the copy.
func (h *Host) ScheduledBackup(ctx context.Context) (string, error) {
	s, err := LoadState(h.stateFile())
	if err != nil {
		return "", err
	}
	if s.PackID == "" {
		return "", ErrNoPack
	}
	level := activeLevel(s)
	live := h.liveWorld(level)
	if _, err := os.Stat(filepath.Join(live, "level.dat")); err != nil {
		return "", ErrNoWorldYet
	}
	// Ask a running server to write everything to disk and pause saving. If the
	// server is not running this fails, and the files are already still.
	if _, err := h.rconCall(ctx, "save-all flush"); err == nil {
		h.rconCall(ctx, "save-off")
		defer h.rconCall(context.Background(), "save-on")
	}
	if err := h.backupWorld(live, s.PackID, kindScheduled, level); err != nil {
		return "", err
	}
	// Best effort: a failed prune only leaves extra backups, and the backup stands.
	_ = h.pruneBackups(s.PackID)
	if nb, ok := h.newestScheduled(s.PackID); ok {
		return nb.Name, nil
	}
	return "", nil
}

// BackupDue reports whether the running pack needs a scheduled backup. The check is
// on the running pack's own newest scheduled backup: it is due when that is older
// than every. A pack with no scheduled backup of its own is due at once, even if
// other packs have backups, so a new pack gets its first backup at the next check.
func (h *Host) BackupDue(every time.Duration) bool {
	s, err := LoadState(h.stateFile())
	if err != nil || s.PackID == "" {
		return false
	}
	nb, ok := h.newestScheduled(s.PackID)
	if !ok {
		return true
	}
	return h.now().Sub(nb.Stamp) >= every
}

// newestScheduled returns the newest scheduled backup of pack.
func (h *Host) newestScheduled(pack string) (backupName, bool) {
	list, _ := h.backupList()
	for _, b := range list {
		if b.Kind == kindScheduled && b.Pack == pack {
			return b, true
		}
	}
	return backupName{}, false
}

// pruneBackups deletes backups that are past their keep rule. It runs after every
// backup is written. running is the pack the host runs now. Backups are grouped by
// pack and kind, and each group is ordered newest first by stamp.
//   - Scheduled: the running pack keeps scheduledKeepRunning. Every other pack,
//     and files with no pack, keep scheduledKeepOther.
//   - Before-swap: each pack keeps beforeSwapKeepMin. Older ones are deleted once
//     they are more than beforeSwapKeepDays old.
func (h *Host) pruneBackups(running string) error {
	list, err := h.backupList()
	if err != nil {
		return err
	}
	now := h.now()
	seen := map[string]int{}
	for _, b := range list {
		group := b.Kind + "\x00" + b.Pack
		n := seen[group]
		seen[group]++
		var remove bool
		switch b.Kind {
		case kindScheduled:
			keep := scheduledKeepOther
			if b.Pack == running {
				keep = scheduledKeepRunning
			}
			remove = n >= keep
		case kindBeforeSwap:
			remove = n >= beforeSwapKeepMin && now.Sub(b.Stamp) > beforeSwapKeepDays*24*time.Hour
		}
		if !remove {
			continue
		}
		if err := os.Remove(filepath.Join(h.backupsDir(), b.Name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// RestoreBackup unpacks a backup archive as a new saved world of the running
// pack, named restored-<time>. Nothing is switched; the world can be chosen like
// any other.
func (h *Host) RestoreBackup(name string) (string, error) {
	s, err := LoadState(h.stateFile())
	if err != nil {
		return "", err
	}
	if s.PackID == "" {
		return "", ErrNoPack
	}
	if strings.ContainsAny(name, `/\`) || !strings.HasSuffix(name, ".tar.gz") {
		return "", ErrNoBackup
	}
	src := filepath.Join(h.backupsDir(), name)
	if _, err := os.Stat(src); err != nil {
		return "", ErrNoBackup
	}
	if err := os.MkdirAll(h.incomingDir(), 0o755); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(h.incomingDir(), "restore-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	top, err := unpackWorldArchive(src, stage)
	if err != nil {
		return "", err
	}
	world := "restored-" + h.now().Format("20060102-150405")
	dst := filepath.Join(h.packWorlds(s.PackID), world)
	if err := os.MkdirAll(h.packWorlds(s.PackID), 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(filepath.Join(stage, top), dst); err != nil {
		return "", err
	}
	return world, nil
}

// unpackWorldArchive extracts a backup archive into dst. It accepts only regular
// files and folders, refuses paths that leave dst, and returns the one top-level
// folder that holds level.dat.
func unpackWorldArchive(archive, dst string) (string, error) {
	f, err := os.Open(archive)
	if err != nil {
		return "", err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", ErrBadArchive
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var total int64
	var files int
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", ErrBadArchive
		}
		name := path.Clean(hdr.Name)
		if name == "." || path.IsAbs(name) || strings.HasPrefix(name, "../") || name == ".." || strings.Contains(hdr.Name, `\`) {
			return "", fmt.Errorf("unsafe path in archive: %q", hdr.Name)
		}
		target := filepath.Join(dst, filepath.FromSlash(name))
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return "", err
			}
		case tar.TypeReg:
			files++
			total += hdr.Size
			if files > maxUnpackFiles || total > maxUnpackedBytes {
				return "", errors.New("the backup is too large to restore")
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return "", err
			}
			out, err := os.Create(target)
			if err != nil {
				return "", err
			}
			_, err = io.Copy(out, io.LimitReader(tr, hdr.Size))
			if cerr := out.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return "", err
			}
		default:
			return "", fmt.Errorf("unsupported entry in archive: %q", hdr.Name)
		}
	}
	entries, err := os.ReadDir(dst)
	if err != nil {
		return "", err
	}
	var folders []fs.DirEntry
	for _, e := range entries {
		if e.IsDir() {
			folders = append(folders, e)
		}
	}
	if len(folders) != 1 {
		return "", ErrBadArchive
	}
	top := folders[0].Name()
	if _, err := os.Stat(filepath.Join(dst, top, "level.dat")); err != nil {
		return "", ErrNotWorld
	}
	return top, nil
}
