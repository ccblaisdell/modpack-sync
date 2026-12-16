// Package config loads the Pack Share app's settings from
// os.UserConfigDir()/packshare/config.json, creating the file with defaults the first time.
package config

import (
	"bytes"
	"crypto/rand"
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
	// HostToken is the token for the Minecraft host's API. It is separate from the
	// publish token, so a host can be controlled without publishing rights.
	HostToken   string `json:"host_token,omitempty"`
	PollSeconds int    `json:"poll_seconds"`
	// FallbackServers are tried, in order, when Server cannot be reached, for
	// example a Tailscale address used away from home. Optional.
	FallbackServers []string `json:"fallback_servers,omitempty"`
	// PCID identifies this PC to the server. It is random, made once, and kept.
	PCID string `json:"pc_id"`
	// PCName is the name other PCs show for this one. It defaults to the hostname
	// and can be edited here.
	PCName string `json:"pc_name"`
	// AutoUpdate turns off the automatic update check when set to false. Unset means on.
	AutoUpdate *bool `json:"auto_update,omitempty"`
	// AddHostServers turns off adding the family Minecraft server to each
	// instance's multiplayer list when set to false. Unset means on.
	AddHostServers *bool `json:"add_host_servers,omitempty"`
	// HostURLs pins each Minecraft host's address (host ID -> base URL), trusted
	// on first use. The host token is only sent to the pinned address.
	HostURLs map[string]string `json:"host_urls,omitempty"`
}

// AutoUpdateEnabled reports whether the app should update itself.
func (c Config) AutoUpdateEnabled() bool { return c.AutoUpdate == nil || *c.AutoUpdate }

// AddHostServersEnabled reports whether the app should add the Minecraft hosts to
// each instance's server list.
func (c Config) AddHostServersEnabled() bool { return c.AddHostServers == nil || *c.AddHostServers }

// Defaults returns the settings used when the file is missing. Load fills in
// the PC identity, which Defaults leaves empty.
func Defaults() Config {
	return Config{Server: DefaultServer, PublishToken: "", PollSeconds: DefaultPollSeconds}
}

// pcIDAlphabet is the character set of a PC ID.
const pcIDAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

// newPCID returns a random 8-character PC ID.
func newPCID() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	out := make([]byte, len(buf))
	for i, b := range buf {
		out[i] = pcIDAlphabet[int(b)%len(pcIDAlphabet)]
	}
	return string(out), nil
}

// defaultPCName is the hostname without a ".lan" or ".local" suffix.
func defaultPCName(host string) string {
	name := strings.TrimSuffix(strings.TrimSuffix(host, ".lan"), ".local")
	if name == "" {
		return "This PC"
	}
	return name
}

// fillIdentity gives cfg a PC ID and a PC name where it has none. It reports
// whether anything changed, so Load knows to save the file.
func fillIdentity(cfg *Config, host string) (bool, error) {
	changed := false
	if cfg.PCID == "" {
		id, err := newPCID()
		if err != nil {
			return false, err
		}
		cfg.PCID = id
		changed = true
	}
	if cfg.PCName == "" {
		cfg.PCName = defaultPCName(host)
		changed = true
	}
	return changed, nil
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
	host, _ := os.Hostname()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if _, err := fillIdentity(&cfg, host); err != nil {
			return cfg, err
		}
		if err := Save(path, cfg); err != nil {
			return cfg, fmt.Errorf("creating %s: %w", path, err)
		}
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	// Windows editors such as PowerShell's Set-Content -Encoding UTF8 add a byte-order mark.
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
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
	// Existing configs get a PC ID and name on first load, saved so they stay put.
	changed, err := fillIdentity(&cfg, host)
	if err != nil {
		return cfg, err
	}
	if changed {
		if err := Save(path, cfg); err != nil {
			return cfg, fmt.Errorf("saving %s: %w", path, err)
		}
	}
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
