package update

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"time"
)

const (
	tickEvery  = time.Minute      // how often the loop looks at the clock
	wakeGap    = 3 * time.Minute  // a gap between ticks this long means the machine slept
	wakeDelay  = 2 * time.Minute  // after a wake, give the network time to come back
	retryAfter = 10 * time.Minute // after a failed check, try again sooner than an interval
)

// Loop checks for updates first after start, then every interval, until ctx ends. It
// also checks shortly after the machine wakes from sleep, which it sees as a gap
// between ticks. A failed check is retried after retryAfter. When a check replaces the
// files it calls onUpdated with the new version and returns, so the caller can restart.
func (u *Updater) Loop(ctx context.Context, first, interval time.Duration, log *slog.Logger, onUpdated func(version string)) {
	s := newSchedule(time.Now(), first, interval)
	ticker := time.NewTicker(tickEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if !s.due(now) {
				continue
			}
			res, err := u.Check(ctx)
			s.checked(time.Now(), err == nil)
			switch {
			case err != nil:
				log.Warn("update check failed", "err", err, "retry_in", retryAfter)
			case res.Updated:
				log.Info("updated Pack Share", "from", u.Current, "to", res.Latest)
				onUpdated(res.Latest)
				return
			default:
				log.Info("Pack Share is up to date", "version", u.Current, "latest", res.Latest)
			}
		}
	}
}

// schedule decides when Loop checks. It holds no clock of its own: callers pass the
// time, so the decisions can be tested with made-up times.
type schedule struct {
	interval  time.Duration
	next      time.Time // when the next check is due
	lastTick  time.Time // the previous tick, to notice a sleep
	lastCheck time.Time // when the last check started; zero before the first
}

func newSchedule(now time.Time, first, interval time.Duration) *schedule {
	now = now.Round(0) // drop the monotonic reading: it does not advance during sleep
	return &schedule{interval: interval, next: now.Add(first), lastTick: now}
}

// due records a tick at now and reports whether a check should start.
func (s *schedule) due(now time.Time) bool {
	now = now.Round(0)
	if slept(s.lastTick, now) {
		// Replaces any scheduled check, even an overdue one: the network needs a moment.
		s.next = wakeCheckAt(now, s.lastCheck)
	}
	s.lastTick = now
	return isDue(now, s.next)
}

// checked records a finished check and schedules the one after it.
func (s *schedule) checked(now time.Time, ok bool) {
	now = now.Round(0)
	s.lastCheck = now
	s.next = nextCheck(now, s.interval, ok)
}

// isDue reports whether a check scheduled for next should run at now.
func isDue(now, next time.Time) bool {
	return !now.Before(next)
}

// slept reports whether the time between two ticks means the machine was asleep.
// Both times must carry no monotonic reading, so the difference is wall-clock time.
func slept(lastTick, now time.Time) bool {
	return now.Sub(lastTick) > wakeGap
}

// wakeCheckAt is when to check after a wake at now: wakeDelay later, but never sooner
// than retryAfter after the last check started.
func wakeCheckAt(now, lastCheck time.Time) time.Time {
	at := now.Add(wakeDelay)
	if floor := lastCheck.Add(retryAfter); floor.After(at) {
		at = floor
	}
	return at
}

// nextCheck is one interval after a good check and retryAfter after a failed one.
func nextCheck(now time.Time, interval time.Duration, ok bool) time.Time {
	if !ok {
		return now.Add(retryAfter)
	}
	return now.Add(interval)
}

// supervised reports whether a service manager will restart the program after it
// exits with an error: launchd for the Pack Share agent on macOS, systemd on Linux.
func supervised(goos, launchLabel string, getenv func(string) string) bool {
	switch goos {
	case "darwin":
		return getenv("XPC_SERVICE_NAME") == launchLabel
	case "linux":
		return getenv("INVOCATION_ID") != ""
	}
	return false
}

// Relaunch makes the freshly installed program start and returns the exit code the
// caller should use. Under launchd or systemd that is 1, which the service manager
// treats as a failure and restarts. Otherwise it starts "<exe> run --restarted"
// itself, detached, and returns 0; the new copy waits for this one to free the port.
func Relaunch(exe, launchLabel string, goos string) int {
	if supervised(goos, launchLabel, os.Getenv) {
		return 1
	}
	cmd := exec.Command(exe, "run", "--restarted")
	detach(cmd)
	if err := cmd.Start(); err != nil {
		slog.Error("cannot restart after update", "err", err)
		return 1
	}
	go cmd.Wait()
	return 0
}
