package host

import (
	"context"
	"fmt"
	"time"
)

// pendingUpdate is a newer version seen but not yet applied, and when it was first seen.
type pendingUpdate struct {
	version int
	since   time.Time
}

// FollowLoop checks every interval for a newer version of the running pack, and
// applies it with rollback when it fails. It runs until ctx is done.
func (a *Agent) FollowLoop(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		a.checkFollow(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *Agent) checkFollow(ctx context.Context) {
	s, err := LoadState(a.Host.stateFile())
	if err != nil || s.PackID == "" || !a.Host.FollowEnabled(s.PackID) {
		return
	}
	latest, err := a.Host.Source.LatestManifest(ctx, s.PackID)
	if err != nil || latest.Version <= s.Version || latest.Version == s.FailedVersion {
		a.mu.Lock()
		a.pending = nil
		a.mu.Unlock()
		return
	}
	now := a.now().In(timeLocal())
	a.mu.Lock()
	if a.pending == nil || a.pending.version != latest.Version {
		a.pending = &pendingUpdate{version: latest.Version, since: now}
	}
	since := a.pending.since
	a.mu.Unlock()

	sched, err := a.Host.LoadSchedule()
	if err != nil {
		return
	}
	window, err := nextWindow(sched.At, since)
	if err != nil {
		return
	}
	players := 0
	if names, err := a.Host.Players(ctx); err == nil {
		players = len(names)
	}
	if !applyNow(now, window, players) {
		return
	}
	op := fmt.Sprintf("update to v%d", latest.Version)
	if !a.claim(op) {
		return
	}
	a.applyUpdate(ctx, s, latest.Version, op)
	a.mu.Lock()
	a.pending = nil
	a.mu.Unlock()
}

// applyUpdate syncs the new version, waits for it to come up, and rolls back to
// the previous version if it does not.
func (a *Agent) applyUpdate(ctx context.Context, prev State, version int, op string) {
	name := prev.Name
	if name == "" {
		name = prev.PackID
	}
	_, err := a.Host.Sync(ctx, prev.PackID, version)
	if err == nil {
		err = a.Host.waitHealthy(ctx, healthWait)
	}
	if err == nil {
		a.watch.note(a.now(), "update", fmt.Sprintf("Updated the server to v%d of %s.", version, name))
		a.watch.noteOp(a.now())
		a.finish(op, nil)
		return
	}

	cur, lerr := LoadState(a.Host.stateFile())
	if lerr != nil || cur.Version != version {
		// The download failed before anything changed; the next check tries again.
		a.watch.note(a.now(), "update-failed", fmt.Sprintf("Update to v%d of %s did not start: %v", version, name, err))
		a.finish(op, err)
		return
	}

	// The new version was in place but did not come up: put the old one back.
	_, rerr := a.Host.Sync(ctx, prev.PackID, prev.Version)
	cur, _ = LoadState(a.Host.stateFile())
	cur.FailedVersion = version
	_ = SaveState(a.Host.stateFile(), cur)
	a.watch.noteOp(a.now())
	if rerr != nil {
		a.watch.note(a.now(), "rollback-failed", fmt.Sprintf("Update to v%d failed (%v), and rolling back to v%d also failed: %v. The server needs attention.", version, err, prev.Version, rerr))
		a.finish(op, rerr)
		return
	}
	a.watch.note(a.now(), "rollback", fmt.Sprintf("Update to v%d of %s failed (%v). Rolled back to v%d. It will not be retried until a newer version is published.", version, name, err, prev.Version))
	a.finish(op, err)
}

// timeLocal is the local zone, which the daily window is measured in.
func timeLocal() *time.Location { return time.Local }
