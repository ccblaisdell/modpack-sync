package host

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// healthRunner answers "docker inspect" with the next health value in order.
type healthRunner struct {
	fakeRunner
	health []string
}

func (r *healthRunner) Run(ctx context.Context, dir, name string, args ...string) (string, error) {
	if len(args) > 0 && args[0] == "inspect" {
		r.calls = append(r.calls, name+" inspect")
		if len(r.health) == 0 {
			return "healthy", nil
		}
		v := r.health[0]
		if len(r.health) > 1 {
			r.health = r.health[1:]
		}
		return v, nil
	}
	return r.fakeRunner.Run(ctx, dir, name, args...)
}

// followSetup installs version 1 of the test pack and makes version 2 the latest.
func followSetup(t *testing.T, runner Runner) (*Agent, *fakeSource) {
	t.Helper()
	v1 := map[string][]byte{"mods/a.jar": []byte("a1")}
	v2 := map[string][]byte{"mods/a.jar": []byte("a2")}
	src := &fakeSource{manifests: map[int]manifest.Manifest{1: pack(1, v1, "1.21.1"), 2: pack(2, v2, "1.21.1")}, latest: 1}
	addBlobs(src, v1)
	addBlobs(src, v2)
	h := &Host{Cfg: DefaultConfig(t.TempDir()), Source: src, Runner: runner}
	if _, err := h.Sync(context.Background(), "xgcqe8qo", 1); err != nil {
		t.Fatal(err)
	}
	src.latest = 2
	return &Agent{Host: h, HostID: "mbp2015", Name: "x", URL: "http://x", Token: agentToken}, src
}

func TestApplyRule(t *testing.T) {
	window := time.Date(2026, 12, 16, 4, 0, 0, 0, time.Local)
	if !applyNow(window.Add(-3*time.Hour), window, 0) {
		t.Error("empty server: want apply")
	}
	if applyNow(window.Add(-3*time.Hour), window, 2) {
		t.Error("players online before the window: want wait")
	}
	if !applyNow(window, window, 2) {
		t.Error("players online at the window: want apply")
	}
	w, err := nextWindow("04:00", time.Date(2026, 12, 15, 5, 0, 0, 0, time.Local))
	if err != nil || !w.Equal(time.Date(2026, 12, 16, 4, 0, 0, 0, time.Local)) {
		t.Errorf("next window = %v, %v", w, err)
	}
}

func TestPinStopsFollowing(t *testing.T) {
	a, _ := followSetup(t, &healthRunner{})
	if err := a.Host.SetFollow("xgcqe8qo", false); err != nil {
		t.Fatal(err)
	}
	a.checkFollow(context.Background())
	if s, _ := LoadState(a.Host.stateFile()); s.Version != 1 {
		t.Errorf("pinned pack moved to v%d", s.Version)
	}
	if err := a.Host.SetFollow("xgcqe8qo", true); err != nil {
		t.Fatal(err)
	}
	if !a.Host.FollowEnabled("xgcqe8qo") {
		t.Error("unpinned pack not following")
	}
}

func TestFollowUpdatesWhenHealthy(t *testing.T) {
	a, _ := followSetup(t, &healthRunner{health: []string{"healthy"}})
	a.checkFollow(context.Background())
	s, _ := LoadState(a.Host.stateFile())
	if s.Version != 2 {
		t.Fatalf("version = %d, want 2", s.Version)
	}
	ev := a.watch.since(0)
	if len(ev) != 1 || ev[0].Kind != "update" || !strings.Contains(ev[0].Text, "v2") {
		t.Errorf("events = %+v", ev)
	}
}

func TestFollowRollsBackWhenNewVersionIsUnhealthy(t *testing.T) {
	a, _ := followSetup(t, &healthRunner{health: []string{"unhealthy"}})
	a.checkFollow(context.Background())
	s, _ := LoadState(a.Host.stateFile())
	if s.Version != 1 || s.FailedVersion != 2 {
		t.Fatalf("state = version %d, failed %d; want version 1, failed 2", s.Version, s.FailedVersion)
	}
	var rolled bool
	for _, e := range a.watch.since(0) {
		if e.Kind == "rollback" {
			rolled = true
		}
	}
	if !rolled {
		t.Errorf("no rollback event: %+v", a.watch.since(0))
	}
	// The bad version is not retried.
	a.checkFollow(context.Background())
	if s2, _ := LoadState(a.Host.stateFile()); s2.Version != 1 {
		t.Errorf("failed version retried: now v%d", s2.Version)
	}
}

func TestFollowEndpoints(t *testing.T) {
	a, _ := followSetup(t, &healthRunner{})
	srv := newTestServer(t, a)
	if resp := call(t, srv, "PUT", "/api/follow", "", map[string]any{"follow": false}); resp.StatusCode != 401 {
		t.Errorf("no token: %d", resp.StatusCode)
	}
	if resp := call(t, srv, "PUT", "/api/follow", agentToken, map[string]any{"follow": false}); resp.StatusCode != 200 {
		t.Errorf("pin: %d", resp.StatusCode)
	}
	if a.Host.FollowEnabled("xgcqe8qo") {
		t.Error("pin not saved")
	}
}
