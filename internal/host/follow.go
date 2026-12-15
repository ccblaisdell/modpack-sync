package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// healthWait is how long a new version has to come up healthy before it is rolled back.
const healthWait = 10 * time.Minute

// FollowEvery is how often the host looks for a newer version of its pack.
const FollowEvery = 2 * time.Minute

func (h *Host) followFile() string { return filepath.Join(h.Cfg.Root, "follow.json") }

// PinnedPacks returns the packs that are pinned (not followed). Packs follow by default.
func (h *Host) PinnedPacks() (map[string]bool, error) {
	pinned := map[string]bool{}
	b, err := os.ReadFile(h.followFile())
	if errors.Is(err, fs.ErrNotExist) {
		return pinned, nil
	}
	if err != nil {
		return nil, err
	}
	return pinned, json.Unmarshal(b, &pinned)
}

// FollowEnabled reports whether a pack follows new versions.
func (h *Host) FollowEnabled(pack string) bool {
	pinned, err := h.PinnedPacks()
	return err == nil && !pinned[pack]
}

// SetFollow pins or unpins a pack.
func (h *Host) SetFollow(pack string, follow bool) error {
	if !manifest.ValidPackID(pack) {
		return errors.New("pack ID is not valid")
	}
	pinned, err := h.PinnedPacks()
	if err != nil {
		return err
	}
	if follow {
		delete(pinned, pack)
	} else {
		pinned[pack] = true
	}
	b, err := json.MarshalIndent(pinned, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomicHost(h.followFile(), append(b, '\n'))
}

// nextWindow returns the first daily window (the scheduled restart time) after t.
func nextWindow(at string, t time.Time) (time.Time, error) {
	if !clockRE.MatchString(at) {
		return time.Time{}, fmt.Errorf("bad window time %q", at)
	}
	w, err := time.ParseInLocation("2006-01-02 15:04", t.Format("2006-01-02")+" "+at, t.Location())
	if err != nil {
		return time.Time{}, err
	}
	if !w.After(t) {
		w = w.AddDate(0, 0, 1)
	}
	return w, nil
}

// applyNow is the rule for when a pending update goes on. It applies once the
// server is empty, or when the daily window comes around, whichever is first.
func applyNow(now, window time.Time, players int) bool {
	return players == 0 || !now.Before(window)
}

// healthStatus returns docker's health state for the server container, or "absent".
func (h *Host) healthStatus(ctx context.Context) string {
	out, err := h.Runner.Run(ctx, h.Cfg.Root, "docker", "inspect", "-f", "{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}", h.Cfg.ContainerName)
	if err != nil {
		return "absent"
	}
	return strings.TrimSpace(out)
}

// waitHealthy waits until the server container is healthy, or reports why it is not.
func (h *Host) waitHealthy(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		switch st := h.healthStatus(ctx); st {
		case "healthy":
			return nil
		case "unhealthy", "exited", "dead", "absent":
			return fmt.Errorf("the server did not come up (%s)", st)
		}
		if time.Now().After(deadline) {
			return errors.New("the server did not become healthy in time")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Second):
		}
	}
}
