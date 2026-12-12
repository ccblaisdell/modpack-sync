package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/install"
	"github.com/ccblaisdell/modpack-sync/internal/update"
	"github.com/ccblaisdell/modpack-sync/internal/version"
)

// restartRequested is set when an update replaced the program and run should exit
// so the new copy can start.
var restartRequested atomic.Bool

// startExe is this program's path, read at startup. Reading it later is unsafe: after
// an update renames or replaces the running file, the OS may report the old name
// (Windows: packshare.exe.old) or "(deleted)" (Linux).
var startExe, _ = os.Executable()

// newUpdater builds an updater for the running program.
func newUpdater() (*update.Updater, error) {
	if startExe == "" {
		return nil, errors.New("cannot tell where the program is installed")
	}
	base := update.DefaultBaseURL
	if v := os.Getenv("PACKSHARE_UPDATE_URL"); v != "" {
		base = v // for testing; downloads still need the release key's signature
	}
	return &update.Updater{
		BaseURL:   base,
		PublicKey: update.ReleaseKey(),
		Current:   version.Version,
		GOOS:      runtime.GOOS,
		GOARCH:    runtime.GOARCH,
		ExePath:   startExe,
	}, nil
}

// relaunch starts the updated program and returns the exit code to use.
func relaunch() int {
	if startExe == "" {
		return 1
	}
	return update.Relaunch(startExe, install.LaunchLabel, runtime.GOOS)
}

// cmdUpdate checks now. It installs the new files but does not restart a running
// app: that copy picks the update up at its next scheduled check or restart.
func cmdUpdate(stdout io.Writer) error {
	if version.Version == "dev" {
		fmt.Fprintln(stdout, "this is a development build; it does not update itself")
		return nil
	}
	u, err := newUpdater()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	res, err := u.Check(ctx)
	if err != nil {
		return err
	}
	if res.Updated {
		fmt.Fprintf(stdout, "updated %s to %s; restart Pack Share to use it\n", version.Version, res.Latest)
	} else {
		fmt.Fprintf(stdout, "Pack Share %s is up to date (latest release: %s)\n", version.Version, res.Latest)
	}
	return nil
}
