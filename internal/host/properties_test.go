package host

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func propsHost(t *testing.T, content string) *Host {
	t.Helper()
	h := &Host{Cfg: DefaultConfig(t.TempDir()), Runner: &fakeRunner{}}
	os.MkdirAll(h.dataDir(), 0o755)
	os.WriteFile(filepath.Join(h.dataDir(), "server.properties"), []byte(content), 0o644)
	return h
}

func TestSetPropertiesKeepsOtherLines(t *testing.T) {
	h := propsHost(t, "# Minecraft server properties\nlevel-name=world\nmotd=A Minecraft Server\ndifficulty=easy\n")
	if err := h.SetProperties(map[string]string{"motd": "Family server", "pvp": "true"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(h.dataDir(), "server.properties"))
	got := string(b)
	for _, want := range []string{"# Minecraft server properties", "level-name=world", "motd=Family server", "difficulty=easy", "pvp=true"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "A Minecraft Server") {
		t.Error("old motd still there")
	}
}

func TestSetPropertiesRejectsBadInput(t *testing.T) {
	h := propsHost(t, "difficulty=easy\n")
	cases := map[string]map[string]string{
		"unknown key":  {"online-mode": "false"},
		"bad choice":   {"difficulty": "nightmare"},
		"bad bool":     {"pvp": "yes"},
		"out of range": {"max-players": "5000"},
		"newline motd": {"motd": "a\nb"},
	}
	for what, changes := range cases {
		if err := h.SetProperties(changes); err == nil {
			t.Errorf("%s: want error", what)
		}
	}
	b, _ := os.ReadFile(filepath.Join(h.dataDir(), "server.properties"))
	if string(b) != "difficulty=easy\n" {
		t.Errorf("file changed after rejected input: %q", b)
	}
}

func TestReadPropertiesMissingFile(t *testing.T) {
	h := &Host{Cfg: DefaultConfig(t.TempDir()), Runner: &fakeRunner{}}
	if _, err := h.ReadProperties(); err == nil {
		t.Error("want error for missing server.properties")
	}
}

func TestPropertiesEndpoints(t *testing.T) {
	h := propsHost(t, "difficulty=easy\n")
	a := &Agent{Host: h, HostID: "mbp2015", Name: "x", URL: "http://x", Token: agentToken}
	srv := newTestServer(t, a)
	if resp := call(t, srv, http.MethodGet, "/api/properties", "", nil); resp.StatusCode != http.StatusOK {
		t.Errorf("GET: %d", resp.StatusCode)
	}
	if resp := call(t, srv, http.MethodPut, "/api/properties", "", map[string]any{"values": map[string]string{"pvp": "true"}}); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("PUT without token: %d, want 401", resp.StatusCode)
	}
	if resp := call(t, srv, http.MethodPut, "/api/properties", agentToken, map[string]any{"values": map[string]string{"pvp": "true"}}); resp.StatusCode != http.StatusOK {
		t.Errorf("PUT: %d, want 200", resp.StatusCode)
	}
}
