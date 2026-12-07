// Command packshare-server serves the Pack Share API. It runs as a Home
// Assistant add-on, or standalone with flags.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/server"
)

// addonOptionsPath is where Home Assistant writes the add-on's options.
const addonOptionsPath = "/data/options.json"

type addonOptions struct {
	PublishToken string `json:"publish_token"`
	NotifyTarget string `json:"notify_target"`
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))

	opts, err := readAddonOptions(addonOptionsPath)
	if err != nil {
		log.Error("reading add-on options failed", "err", err)
		os.Exit(1)
	}

	// Precedence, highest first: flag, environment variable, add-on option, default.
	dataDir := flag.String("data", envOr("PACKSHARE_DATA", "/share/packshare"), "data directory")
	listen := flag.String("listen", envOr("PACKSHARE_LISTEN", ":8765"), "listen address")
	notifyTarget := flag.String("notify-target", firstNonEmpty(os.Getenv("PACKSHARE_NOTIFY_TARGET"), opts.NotifyTarget, "notify"),
		"Home Assistant notify service name")
	flag.Parse()

	token := firstNonEmpty(os.Getenv("PACKSHARE_PUBLISH_TOKEN"), opts.PublishToken)

	srv, err := server.New(server.Config{
		DataDir:      *dataDir,
		PublishToken: token,
		Notifier:     server.NewHANotifier(*notifyTarget),
		Logger:       log,
	})
	if err != nil {
		log.Error("starting server failed", "err", err)
		os.Exit(1)
	}

	httpServer := &http.Server{
		Addr:              *listen,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Info("pack share server listening", "addr", *listen, "data", *dataDir)
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("server stopped", "err", err)
		os.Exit(1)
	}
}

// readAddonOptions returns the add-on options, or zero values if the file is
// absent (the program is running outside Home Assistant).
func readAddonOptions(path string) (addonOptions, error) {
	var o addonOptions
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return o, nil
	}
	if err != nil {
		return o, err
	}
	return o, json.Unmarshal(data, &o)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
