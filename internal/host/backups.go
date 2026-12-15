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
	"strings"
	"time"
)

const (
	// scheduledRetain is how many scheduled backups are kept. Older ones are deleted.
	scheduledRetain = 14
	// ScheduledEvery is how often a backup is taken automatically.
	ScheduledEvery = 24 * time.Hour
	scheduledTag   = "-scheduled-"
)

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
	if err := h.backupWorld(live, "scheduled-"+level); err != nil {
		return "", err
	}
	if err := h.pruneScheduled(); err != nil {
		return "", err
	}
	return h.newestScheduled(), nil
}

// BackupDue reports whether the newest scheduled backup is older than every.
func (h *Host) BackupDue(every time.Duration) bool {
	list, err := h.ListBackups()
	if err != nil {
		return false
	}
	for _, b := range list {
		if strings.Contains(b.Name, scheduledTag) {
			return h.now().Sub(b.Modified) >= every
		}
	}
	return true
}

func (h *Host) newestScheduled() string {
	list, _ := h.ListBackups()
	for _, b := range list {
		if strings.Contains(b.Name, scheduledTag) {
			return b.Name
		}
	}
	return ""
}

// pruneScheduled deletes the oldest scheduled backups beyond scheduledRetain.
func (h *Host) pruneScheduled() error {
	list, err := h.ListBackups() // newest first
	if err != nil {
		return err
	}
	var sched []WorldInfo
	for _, b := range list {
		if strings.Contains(b.Name, scheduledTag) {
			sched = append(sched, b)
		}
	}
	for i := scheduledRetain; i < len(sched); i++ {
		if err := os.Remove(filepath.Join(h.backupsDir(), sched[i].Name)); err != nil {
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
