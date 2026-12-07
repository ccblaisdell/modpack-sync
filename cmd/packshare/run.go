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
	"syscall"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/config"
	"github.com/ccblaisdell/modpack-sync/internal/desktop"
)

// cmdRun starts the Pack Share app: the background sync loop and the local UI.
// If the UI port is already taken by another copy, it opens that copy and exits.
func cmdRun(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	openUI := fs.Bool("open", false, "open the default browser to the Pack Share window")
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

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	svc := desktop.New(desktop.Options{Config: cfg, ImportsDir: imports, Logger: slog.Default()})
	go svc.Run(ctx)

	srv := &http.Server{
		Handler:           desktop.Handler(svc, desktop.DefaultHosts()...),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		srv.Shutdown(context.Background())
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
