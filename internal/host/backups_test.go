package host

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// backupHost is a running pack with a live world and a fixed clock.
func backupHost(t *testing.T) (*Host, string) {
	t.Helper()
	h, root := running(t, "")
	writeFile(t, filepath.Join(root, "data", "world", "level.dat"), "lvl")
	writeFile(t, filepath.Join(root, "data", "world", "region", "r.0.0.mca"), "reg")
	h.Now = func() time.Time { return time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC) }
	return h, root
}

func TestScheduledBackupWritesArchive(t *testing.T) {
	h, root := backupHost(t)
	name, err := h.ScheduledBackup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(name, "-scheduled-world.tar.gz") {
		t.Errorf("backup name = %q", name)
	}
	if !exists(filepath.Join(root, "backups", name)) {
		t.Error("archive not written")
	}
}

func TestScheduledBackupNeedsAWorld(t *testing.T) {
	h, _ := running(t, "")
	if _, err := h.ScheduledBackup(context.Background()); !errors.Is(err, ErrNoWorldYet) {
		t.Errorf("err = %v, want ErrNoWorldYet", err)
	}
}

func TestPruneKeepsNewestScheduled(t *testing.T) {
	h, root := backupHost(t)
	dir := filepath.Join(root, "backups")
	os.MkdirAll(dir, 0o755)
	for i := 0; i < scheduledRetain+3; i++ {
		os.WriteFile(filepath.Join(dir, "2026121"+string(rune('0'+i%10))+"-"+string(rune('a'+i))+"-scheduled-world.tar.gz"), []byte("x"), 0o644)
	}
	os.WriteFile(filepath.Join(dir, "20261201-000000-before-swap-world.tar.gz"), []byte("x"), 0o644)
	if err := h.pruneScheduled(); err != nil {
		t.Fatal(err)
	}
	list, _ := h.ListBackups()
	var sched, other int
	for _, b := range list {
		if strings.Contains(b.Name, scheduledTag) {
			sched++
		} else {
			other++
		}
	}
	if sched != scheduledRetain || other != 1 {
		t.Errorf("scheduled = %d, other = %d; want %d and 1", sched, other, scheduledRetain)
	}
}

func TestBackupDue(t *testing.T) {
	h, _ := backupHost(t)
	if !h.BackupDue(ScheduledEvery) {
		t.Error("no backups yet: want due")
	}
	if _, err := h.ScheduledBackup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h.BackupDue(ScheduledEvery) {
		t.Error("fresh backup: want not due")
	}
	h.Now = func() time.Time { return time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC) }
	if !h.BackupDue(ScheduledEvery) {
		t.Error("two days later: want due")
	}
}

func TestRestoreBackupMakesANewWorld(t *testing.T) {
	h, _ := backupHost(t)
	name, err := h.ScheduledBackup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	world, err := h.RestoreBackup(name)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(world, "restored-") {
		t.Errorf("world = %q", world)
	}
	_, list, err := h.ListWorlds()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, w := range list {
		if w.Name == world {
			found = true
		}
	}
	if !found {
		t.Errorf("restored world not listed: %+v", list)
	}
}

// tarGz writes a gzip'd tar with the given entries (name -> content).
func tarGz(t *testing.T, path string, entries map[string]string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range entries {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg})
		tw.Write([]byte(content))
	}
	tw.Close()
	gz.Close()
	os.WriteFile(path, buf.Bytes(), 0o644)
}

func TestRestoreRejectsUnsafeArchives(t *testing.T) {
	h, root := backupHost(t)
	dir := filepath.Join(root, "backups")
	os.MkdirAll(dir, 0o755)
	tarGz(t, filepath.Join(dir, "evil.tar.gz"), map[string]string{"world/level.dat": "x", "../escape.txt": "x"})
	if _, err := h.RestoreBackup("evil.tar.gz"); err == nil {
		t.Error("archive with ../ accepted")
	}
	if exists(filepath.Join(root, "escape.txt")) || exists(filepath.Join(root, "incoming", "escape.txt")) {
		t.Error("escape path was written")
	}
	tarGz(t, filepath.Join(dir, "noworld.tar.gz"), map[string]string{"world/region/r.mca": "x"})
	if _, err := h.RestoreBackup("noworld.tar.gz"); !errors.Is(err, ErrNotWorld) {
		t.Errorf("no level.dat: err = %v, want ErrNotWorld", err)
	}
	if _, err := h.RestoreBackup("../x.tar.gz"); !errors.Is(err, ErrNoBackup) {
		t.Errorf("path in name: err = %v, want ErrNoBackup", err)
	}
}

func TestBackupRestoreEndpoints(t *testing.T) {
	h, _ := backupHost(t)
	a := &Agent{Host: h, HostID: "mbp2015", Name: "x", URL: "http://x", Token: agentToken}
	srv := newTestServer(t, a)
	if resp := call(t, srv, http.MethodPost, "/api/backups/now", "", nil); resp.StatusCode != 401 {
		t.Errorf("backup without token: %d, want 401", resp.StatusCode)
	}
	if resp := call(t, srv, http.MethodPost, "/api/backups/now", agentToken, nil); resp.StatusCode != 202 {
		t.Fatalf("backup now: %d, want 202", resp.StatusCode)
	}
	a.Wait()
	list, _ := h.ListBackups()
	if len(list) == 0 {
		t.Fatal("no backup written")
	}
	if resp := call(t, srv, http.MethodPost, "/api/backups/"+list[0].Name+"/restore", agentToken, nil); resp.StatusCode != 201 {
		t.Errorf("restore: %d, want 201", resp.StatusCode)
	}
}
