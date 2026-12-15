package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/config"
	"github.com/ccblaisdell/modpack-sync/internal/desktop"
	"github.com/ccblaisdell/modpack-sync/internal/tray"
)

// cmdRun starts the Pack Share app: the background sync loop and the local UI.
// If the UI port is already taken by another copy, it opens that copy and exits.
func cmdRun(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	openUI := fs.Bool("open", false, "open the default browser to the Pack Share window")
	restarted := fs.Bool("restarted", false, "started by an update: wait for the old copy to release the port")
	cfgFlag := fs.String("config", "", "config file (default: the user config folder)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfgPath := *cfgFlag
	if cfgPath == "" {
		p, err := config.DefaultPath()
		if err != nil {
			return err
		}
		cfgPath = p
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	imports, err := desktop.DefaultImportsDir()
	if err != nil {
		return err
	}

	url := "http://" + desktop.Addr
	ln, err := net.Listen("tcp", desktop.Addr)
	for wait := 0; err != nil && *restarted && wait < 30; wait++ {
		time.Sleep(500 * time.Millisecond) // the copy that updated us is still exiting
		ln, err = net.Listen("tcp", desktop.Addr)
	}
	if err != nil {
		if desktop.UIRunning(url) {
			// Autostart runs "run" at every login, so a second copy must not open a
			// browser. Only --open, or the desktop shortcut, shows the window.
			fmt.Fprintln(stdout, "Pack Share is already running at", url)
			if *openUI {
				return desktop.OpenURL(url)
			}
			return nil
		}
		return fmt.Errorf("cannot serve the UI on %s: %w", desktop.Addr, err)
	}

	// Log to a file next to the program as well as stderr: the background copy
	// has no console on Windows, and launchd output is easy to lose on macOS.
	if exe, err := os.Executable(); err == nil {
		logPath := filepath.Join(filepath.Dir(exe), "packshare.log")
		if st, err := os.Stat(logPath); err == nil && st.Size() > 5<<20 {
			_ = os.Rename(logPath, logPath+".old")
		}
		if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			defer f.Close()
			slog.SetDefault(slog.New(slog.NewTextHandler(bestEffortWriter{f, os.Stderr}, nil)))
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	svc := desktop.New(desktop.Options{
		Config:     cfg,
		ImportsDir: imports,
		Logger:     slog.Default(),
		SaveConfig: func(c config.Config) error { return config.Save(cfgPath, c) },
	})
	go svc.Run(ctx)

	srv := &http.Server{
		Handler:           desktop.Handler(svc, desktop.DefaultHosts()...),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		srv.Shutdown(context.Background())
	}()

	if cfg.AutoUpdateEnabled() {
		if u, err := newUpdater(); err == nil && u != nil {
			go u.Loop(ctx, 2*time.Minute, 6*time.Hour, slog.Default(), func(v string) {
				svc.Notify("Updated to version " + v + ". Restarting.")
				restartRequested.Store(true)
				stop()
			})
		}
	}

	// Windows notification-area icon. It stops with ctx; wait briefly for it to
	// remove its icon so a ghost does not linger until the pointer passes over it.
	trayDone := make(chan struct{})
	go func() {
		defer close(trayDone)
		err := tray.Run(ctx, tray.Menu{
			Open:    func() { _ = desktop.OpenURL(url) },
			SyncNow: svc.SyncNow,
			Quit:    stop,
		})
		if err != nil {
			slog.Warn("no tray icon", "err", err)
		}
	}()
	defer func() {
		stop()
		select {
		case <-trayDone:
		case <-time.After(2 * time.Second):
		}
	}()
	if *openUI {
		if err := desktop.OpenURL(url); err != nil {
			slog.Warn("cannot open the browser", "err", err)
		}
	}
	fmt.Fprintln(stdout, "Pack Share is running at", url)
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// bestEffortWriter writes to every writer and ignores their errors. The
// windowless Windows build has no valid stderr, and io.MultiWriter would stop
// at that error before reaching the log file.
type bestEffortWriter []io.Writer

func (w bestEffortWriter) Write(p []byte) (int, error) {
	for _, x := range w {
		_, _ = x.Write(p)
	}
	return len(p), nil
}
