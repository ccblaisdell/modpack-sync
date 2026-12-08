// Package config loads the Pack Share app's settings from
// os.UserConfigDir()/packshare/config.json, creating the file with defaults the first time.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// DefaultServer is the Pack Share server on the home network.
const DefaultServer = "http://homeassistant.local:8765"

// DefaultPollSeconds is how often the background loop syncs.
const DefaultPollSeconds = 60

// Config is the content of config.json.
type Config struct {
	Server       string `json:"server"`
	PublishToken string `json:"publish_token"`
	PollSeconds  int    `json:"poll_seconds"`
	// FallbackServers are tried, in order, when Server cannot be reached, for
	// example a Tailscale address used away from home. Optional.
	FallbackServers []string `json:"fallback_servers,omitempty"`
}

// Defaults returns the settings used when the file is missing.
func Defaults() Config {
	return Config{Server: DefaultServer, PublishToken: "", PollSeconds: DefaultPollSeconds}
}

// DefaultPath is the config file for this user, e.g. ~/Library/Application Support/packshare/config.json.
func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "packshare", "config.json"), nil
}

// Load reads the config at path. If the file does not exist, it writes the
// defaults there and returns them. Missing fields take their defaults.
func Load(path string) (Config, error) {
	cfg := Defaults()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if err := Save(path, cfg); err != nil {
			return cfg, fmt.Errorf("creating %s: %w", path, err)
		}
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("parsing %s: %w", path, err)
	}
	if cfg.Server == "" {
		cfg.Server = DefaultServer
	}
	if cfg.PollSeconds <= 0 {
		cfg.PollSeconds = DefaultPollSeconds
	}
	cfg.FallbackServers = cleanServers(cfg.FallbackServers)
	return cfg, nil
}

// cleanServers trims each URL and drops blank ones. It returns nil when none are left.
func cleanServers(urls []string) []string {
	var out []string
	for _, u := range urls {
		if u = strings.TrimSpace(u); u != "" {
			out = append(out, u)
		}
	}
	return out
}

// Save writes cfg to path, creating the folder if needed.
func Save(path string, cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}
