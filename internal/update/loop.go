package update

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"time"
)

// Loop checks for updates after first, then every interval, until ctx ends. When a
// check replaces the files it calls onUpdated with the new version and returns, so
// the caller can restart. Failures are logged and retried at the next interval.
func (u *Updater) Loop(ctx context.Context, first, interval time.Duration, log *slog.Logger, onUpdated func(version string)) {
	timer := time.NewTimer(first)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		res, err := u.Check(ctx)
		switch {
		case err != nil:
			log.Warn("update check failed", "err", err)
		case res.Updated:
			log.Info("updated Pack Share", "from", u.Current, "to", res.Latest)
			onUpdated(res.Latest)
			return
		default:
			log.Info("Pack Share is up to date", "version", u.Current, "latest", res.Latest)
		}
		timer.Reset(interval)
	}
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
