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

func TestLoadAcceptsUTF8BOM(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	body := "\xef\xbb\xbf" + `{"server":"http://pack.example.test:8765","publish_token":"abc"}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "http://pack.example.test:8765" || cfg.PublishToken != "abc" {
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

func TestLoadGeneratesPCIDOnceAndSavesIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "packshare", "config.json")
	first, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !validPCIDForTest(first.PCID) {
		t.Fatalf("pc_id = %q, want 8 characters from a-z and 0-9", first.PCID)
	}
	if first.PCName == "" {
		t.Errorf("pc_name is empty")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"pc_id": "`+first.PCID+`"`) {
		t.Errorf("config.json does not hold pc_id: %s", raw)
	}
	second, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if second.PCID != first.PCID || second.PCName != first.PCName {
		t.Errorf("identity changed between loads: %+v then %+v", first, second)
	}
}

func TestLoadFillsIdentityInOldConfigButKeepsName(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	old := `{"server":"http://pack.example.test:8765","publish_token":"abc","pc_name":"Example Den"}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !validPCIDForTest(cfg.PCID) {
		t.Fatalf("pc_id not filled in: %q", cfg.PCID)
	}
	if cfg.PCName != "Example Den" {
		t.Errorf("pc_name = %q, want the saved name kept", cfg.PCName)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), cfg.PCID) {
		t.Errorf("filled-in pc_id was not saved: %s", raw)
	}
	again, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if again.PCID != cfg.PCID {
		t.Errorf("pc_id changed: %q then %q", cfg.PCID, again.PCID)
	}
}

func TestDefaultPCName(t *testing.T) {
	cases := map[string]string{
		"example-desk.lan":   "example-desk",
		"example-desk.local": "example-desk",
		"example-desk":       "example-desk",
		".lan":               "This PC",
		"":                   "This PC",
	}
	for host, want := range cases {
		if got := defaultPCName(host); got != want {
			t.Errorf("defaultPCName(%q) = %q, want %q", host, got, want)
		}
	}
}

func validPCIDForTest(id string) bool {
	if len(id) != 8 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

func TestAutoUpdateDefaultsOn(t *testing.T) {
	if !Defaults().AutoUpdateEnabled() {
		t.Error("auto-update should be on by default")
	}
	off := false
	if (Config{AutoUpdate: &off}).AutoUpdateEnabled() {
		t.Error("auto_update false should turn it off")
	}
}

func TestAddHostServersDefaultsOn(t *testing.T) {
	if !Defaults().AddHostServersEnabled() {
		t.Error("add_host_servers should be on by default")
	}
	off := false
	if (Config{AddHostServers: &off}).AddHostServersEnabled() {
		t.Error("add_host_servers false should turn it off")
	}
}
