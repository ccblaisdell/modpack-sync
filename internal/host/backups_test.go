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
	if want := "__xgcqe8qo__scheduled__world.tar.gz"; !strings.HasSuffix(name, want) {
		t.Errorf("backup name = %q, want suffix %q", name, want)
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

func TestBackupNameRoundTrip(t *testing.T) {
	stamp := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	for _, kind := range []string{kindScheduled, kindBeforeSwap} {
		name := backupFileName(stamp, "xgcqe8qo", kind, "my world_2.0")
		gotStamp, pack, gotKind, world, ok := parseBackupName(name)
		if !ok || !gotStamp.Equal(stamp) || pack != "xgcqe8qo" || gotKind != kind || world != "my world_2.0" {
			t.Errorf("%s parsed as %v %q %q %q %v", name, gotStamp, pack, gotKind, world, ok)
		}
	}
}

func TestParseBackupName(t *testing.T) {
	stamp := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name, pack, kind, world string
	}{
		{"20261201-000000-scheduled-world.tar.gz", "", kindScheduled, "world"},
		{"20261201-000000-before-swap-old world.tar.gz", "", kindBeforeSwap, "old world"},
		{"20261201-000000__ab-cd__before-swap__a__b.tar.gz", "ab-cd", kindBeforeSwap, "a__b"},
	}
	for _, c := range cases {
		gotStamp, pack, kind, world, ok := parseBackupName(c.name)
		if !ok || !gotStamp.Equal(stamp) || pack != c.pack || kind != c.kind || world != c.world {
			t.Errorf("%s parsed as %v %q %q %q %v", c.name, gotStamp, pack, kind, world, ok)
		}
	}
	notBackups := []string{
		"notes.txt",
		"scheduled-world.tar.gz",
		"20261201-000000-other-world.tar.gz",
		"20261201-000000-scheduled-.tar.gz",
		"20261201-000000-scheduled-world.zip",
		"20261301-000000__xgcqe8qo__scheduled__world.tar.gz",
		"20261201-000000__xgcqe8qo__hourly__world.tar.gz",
		"20261201-000000__xgcqe8qo__scheduled__.tar.gz",
		"20261201-000000__xgcqe8qo__scheduled.tar.gz",
	}
	for _, name := range notBackups {
		if _, _, _, _, ok := parseBackupName(name); ok {
			t.Errorf("%s parsed as a backup", name)
		}
	}
}

// writeBackupAt writes an empty backup file with the given stamp and pack.
func writeBackupAt(t *testing.T, h *Host, stamp time.Time, pack, kind string) {
	t.Helper()
	writeFile(t, filepath.Join(h.backupsDir(), backupFileName(stamp, pack, kind, "world")), "x")
}

// countBackups tallies the backups left, by pack and kind.
func countBackups(t *testing.T, h *Host) map[string]int {
	t.Helper()
	list, err := h.backupList()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, b := range list {
		out[b.Pack+"/"+b.Kind]++
	}
	return out
}

func TestPruneKeepsScheduledPerPack(t *testing.T) {
	h, _ := backupHost(t)
	now := h.now()
	for i := 0; i < 16; i++ {
		writeBackupAt(t, h, now.Add(-time.Duration(i)*time.Hour), "xgcqe8qo", kindScheduled)
	}
	for i := 0; i < 5; i++ {
		writeBackupAt(t, h, now.Add(-time.Duration(i)*time.Hour), "other-pack", kindScheduled)
	}
	// Old-style names have no pack; they form one group of their own.
	for i := 0; i < 5; i++ {
		name := now.Add(-time.Duration(i)*time.Hour).Format(stampLayout) + "-scheduled-world.tar.gz"
		writeFile(t, filepath.Join(h.backupsDir(), name), "x")
	}
	if err := h.pruneBackups("xgcqe8qo"); err != nil {
		t.Fatal(err)
	}
	got := countBackups(t, h)
	want := map[string]int{
		"xgcqe8qo/" + kindScheduled:   scheduledKeepRunning,
		"other-pack/" + kindScheduled: scheduledKeepOther,
		"/" + kindScheduled:           scheduledKeepOther,
	}
	for k, n := range want {
		if got[k] != n {
			t.Errorf("%s: kept %d, want %d (all: %v)", k, got[k], n, got)
		}
	}
	if len(got) != len(want) {
		t.Errorf("unexpected groups left: %v", got)
	}
}

func TestPruneBeforeSwapByAgeAndCount(t *testing.T) {
	h, root := backupHost(t)
	now := h.now()
	old := now.Add(-40 * 24 * time.Hour)
	// Pack A: a 40-day-old backup with six newer ones is the seventh, so it goes.
	for i := 0; i < 6; i++ {
		writeBackupAt(t, h, now.Add(-time.Duration(i+1)*time.Hour), "pack-a", kindBeforeSwap)
	}
	oldA := backupFileName(old, "pack-a", kindBeforeSwap, "world")
	writeBackupAt(t, h, old, "pack-a", kindBeforeSwap)
	// Pack B: the same old backup with four newer ones is among the newest five, so it stays.
	for i := 0; i < 4; i++ {
		writeBackupAt(t, h, now.Add(-time.Duration(i+1)*time.Hour), "pack-b", kindBeforeSwap)
	}
	oldB := backupFileName(old, "pack-b", kindBeforeSwap, "world")
	writeBackupAt(t, h, old, "pack-b", kindBeforeSwap)
	// Scheduled backups are never removed by the before-swap rule.
	writeBackupAt(t, h, old, "pack-b", kindScheduled)

	if err := h.pruneBackups("pack-a"); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(root, "backups", oldA)) {
		t.Error("40-day-old before-swap backup beyond the newest 5 was kept")
	}
	if !exists(filepath.Join(root, "backups", oldB)) {
		t.Error("40-day-old before-swap backup among the newest 5 was deleted")
	}
	if got := countBackups(t, h)["pack-b/"+kindScheduled]; got != 1 {
		t.Errorf("scheduled backup of pack-b: %d left, want 1", got)
	}
}

// lockBackupDir makes the backups folder read-only for the rest of the test. A file
// that already exists there can still be written, but none can be removed.
func lockBackupDir(t *testing.T, h *Host) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := h.backupsDir()
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
}

// A backup over a read-only folder rewrites its own file, so the prune that
// follows cannot delete the old ones. The backup must still succeed.
func TestPruneFailureDoesNotFailScheduledBackup(t *testing.T) {
	h, _ := backupHost(t)
	now := h.now()
	// The file the backup will write, then 15 older ones: the last two are beyond the keep count.
	writeBackupAt(t, h, now, "xgcqe8qo", kindScheduled)
	for i := 1; i < 16; i++ {
		writeBackupAt(t, h, now.Add(-time.Duration(i)*time.Hour), "xgcqe8qo", kindScheduled)
	}
	lockBackupDir(t, h)
	name, err := h.ScheduledBackup(context.Background())
	if err != nil {
		t.Fatalf("prune failure failed the backup: %v", err)
	}
	if !exists(filepath.Join(h.backupsDir(), name)) {
		t.Error("backup not written")
	}
}

func TestPruneFailureDoesNotFailSwitch(t *testing.T) {
	h, root := backupHost(t)
	s, err := LoadState(h.stateFile())
	if err != nil {
		t.Fatal(err)
	}
	now := h.now()
	old := now.Add(-40 * 24 * time.Hour)
	// The file the swap will write, then six old before-swap backups. The last two
	// are past the keep count and too old, so their deletion fails.
	writeBackupAt(t, h, now, "xgcqe8qo", kindBeforeSwap)
	for i := 0; i < 6; i++ {
		writeBackupAt(t, h, old.Add(-time.Duration(i)*time.Hour), "xgcqe8qo", kindBeforeSwap)
	}
	lockBackupDir(t, h)
	if err := h.retire(s); err != nil {
		t.Fatalf("prune failure failed the switch: %v", err)
	}
	if exists(filepath.Join(root, "data", "world")) {
		t.Error("running world still in data after retire")
	}
}

func TestRestoreOldStyleArchive(t *testing.T) {
	h, root := backupHost(t)
	dir := filepath.Join(root, "backups")
	os.MkdirAll(dir, 0o755)
	tarGz(t, filepath.Join(dir, "20261201-000000-scheduled-world.tar.gz"), map[string]string{"world/level.dat": "x"})
	if _, err := h.RestoreBackup("20261201-000000-scheduled-world.tar.gz"); err != nil {
		t.Errorf("restore of old-style name: %v", err)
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
