package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadCreatesDefaultsWhenMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "packshare", "config.json")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "http://homeassistant.local:8765" || cfg.PublishToken != "" || cfg.PollSeconds != 60 || cfg.FallbackServers != nil {
		t.Errorf("defaults = %+v", cfg)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("config not created: %v", err)
	}
}

func TestLoadReadsFileAndFillsGaps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"server":"http://pack.example.test:8765","publish_token":"abc"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "http://pack.example.test:8765" || cfg.PublishToken != "abc" || cfg.PollSeconds != 60 {
		t.Errorf("cfg = %+v", cfg)
	}
}

func TestLoadOldConfigWithoutFallbacks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	old := `{"server":"http://pack.example.test:8765","publish_token":"abc","poll_seconds":30}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "http://pack.example.test:8765" || cfg.PublishToken != "abc" || cfg.PollSeconds != 30 {
		t.Errorf("cfg = %+v", cfg)
	}
	if len(cfg.FallbackServers) != 0 {
		t.Errorf("FallbackServers = %v, want none", cfg.FallbackServers)
	}
}

func TestLoadReadsFallbackServers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	body := `{"server":"http://homeassistant.local:8765","fallback_servers":["http://100.64.0.1:8765"," ","http://pack.example.test:8765"]}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"http://100.64.0.1:8765", "http://pack.example.test:8765"}
	if len(cfg.FallbackServers) != len(want) || cfg.FallbackServers[0] != want[0] || cfg.FallbackServers[1] != want[1] {
		t.Errorf("FallbackServers = %q, want %q", cfg.FallbackServers, want)
	}
}

func TestSaveOmitsEmptyFallbacks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := Save(path, Defaults()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "fallback_servers") {
		t.Errorf("config has fallback_servers although none are set:\n%s", data)
	}
	cfg := Defaults()
	cfg.FallbackServers = []string{"http://100.64.0.1:8765"}
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	back, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(back.FallbackServers) != 1 || back.FallbackServers[0] != "http://100.64.0.1:8765" {
		t.Errorf("round trip FallbackServers = %q", back.FallbackServers)
	}
}

func TestLoadRejectsBadJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"server":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Error("bad JSON accepted")
	}
}
