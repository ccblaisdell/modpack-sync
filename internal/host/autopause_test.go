package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPausedServerRefusesRCONWithoutWaiting(t *testing.T) {
	h := &Host{Cfg: DefaultConfig(t.TempDir()), Runner: &fakeRunner{}}
	os.MkdirAll(h.dataDir(), 0o755)
	os.WriteFile(filepath.Join(h.dataDir(), ".paused"), nil, 0o644)
	start := time.Now()
	_, err := h.Command(context.Background(), "list")
	if !errors.Is(err, ErrPaused) {
		t.Errorf("err = %v, want ErrPaused", err)
	}
	if time.Since(start) > time.Second {
		t.Error("paused check waited for a timeout")
	}
	if !h.Paused() {
		t.Error("Paused() false with the marker file present")
	}
}

func TestStopWakesAPausedServerFirst(t *testing.T) {
	run := &fakeRunner{}
	h := &Host{Cfg: DefaultConfig(t.TempDir()), Runner: run}
	os.MkdirAll(h.dataDir(), 0o755)
	os.WriteFile(filepath.Join(h.dataDir(), ".paused"), nil, 0o644)
	os.WriteFile(h.composeFile(), []byte("x"), 0o644)
	if err := h.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(run.calls) < 2 || !strings.Contains(run.calls[0], "pkill -CONT java") || !strings.HasSuffix(run.calls[1], " stop") {
		t.Errorf("calls = %v, want wake then stop", run.calls)
	}
	if exists(filepath.Join(h.dataDir(), ".paused")) {
		t.Error("pause marker survived the stop")
	}
}

// markerAtUp records whether the pause marker still exists when the container is started.
type markerAtUp struct {
	fakeRunner
	markerPath string
	markerSeen bool
}

func (r *markerAtUp) Run(ctx context.Context, dir string, name string, args ...string) (string, error) {
	if strings.HasSuffix(name+" "+strings.Join(args, " "), " up -d") {
		r.markerSeen = exists(r.markerPath)
	}
	return r.fakeRunner.Run(ctx, dir, name, args...)
}

func TestStartClearsLeftoverPauseMarker(t *testing.T) {
	run := &markerAtUp{}
	h := &Host{Cfg: DefaultConfig(t.TempDir()), Runner: run}
	run.markerPath = filepath.Join(h.dataDir(), ".paused")
	os.MkdirAll(h.dataDir(), 0o755)
	os.WriteFile(run.markerPath, nil, 0o644)
	os.WriteFile(h.composeFile(), []byte("x"), 0o644)
	if err := h.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if run.markerSeen {
		t.Error("pause marker still present when up -d ran")
	}
	if exists(run.markerPath) {
		t.Error("pause marker not removed by Start")
	}
}

func TestActivateClearsLeftoverPauseMarker(t *testing.T) {
	h, root := running(t, "")
	marker := filepath.Join(root, "data", ".paused")
	writeFile(t, marker, "")
	if err := h.ImportWorld("alt", makeZip(t, worldFiles("")), false); err != nil {
		t.Fatal(err)
	}
	if err := h.Activate(context.Background(), "alt"); err != nil {
		t.Fatal(err)
	}
	if exists(marker) {
		t.Error("pause marker not removed when the server was started")
	}
}

func TestComposeEnablesAutoPause(t *testing.T) {
	out := RenderCompose(DefaultConfig("/x"), map[string]string{"TYPE": "NEOFORGE", "VERSION": "1.21.1"})
	for _, want := range []string{`ENABLE_AUTOPAUSE: "true"`, `AUTOPAUSE_TIMEOUT_EST: "600"`} {
		if !strings.Contains(out, want) {
			t.Errorf("compose missing %s", want)
		}
	}
}
