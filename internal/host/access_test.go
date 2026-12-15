package host

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListAccessReadsServerFiles(t *testing.T) {
	h := &Host{Cfg: DefaultConfig(t.TempDir()), Runner: &fakeRunner{}}
	data := h.dataDir()
	os.MkdirAll(data, 0o755)
	os.WriteFile(filepath.Join(data, "whitelist.json"), []byte(`[{"uuid":"1","name":"bob"},{"uuid":"2","name":"Alice"}]`), 0o644)
	os.WriteFile(filepath.Join(data, "ops.json"), []byte(`[{"uuid":"2","name":"Alice","level":4}]`), 0o644)
	acc, err := h.ListAccess()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(acc.Whitelist, ",") != "Alice,bob" || strings.Join(acc.Ops, ",") != "Alice" || len(acc.Banned) != 0 {
		t.Errorf("access = %+v", acc)
	}
}

func TestListAccessMissingFilesAreEmpty(t *testing.T) {
	h := &Host{Cfg: DefaultConfig(t.TempDir()), Runner: &fakeRunner{}}
	acc, err := h.ListAccess()
	if err != nil || len(acc.Whitelist) != 0 || len(acc.Ops) != 0 || len(acc.Banned) != 0 {
		t.Errorf("access = %+v, %v", acc, err)
	}
}

func TestChangeAccessValidatesAndSendsCommand(t *testing.T) {
	h, _ := rconTestHost(t)
	if _, err := h.ChangeAccess(context.Background(), "op", "bad name!"); err == nil {
		t.Error("invalid name accepted")
	}
	if _, err := h.ChangeAccess(context.Background(), "explode", "bob"); err == nil {
		t.Error("unknown action accepted")
	}
	out, err := h.ChangeAccess(context.Background(), "whitelist_add", "bob")
	if err != nil {
		t.Fatal(err)
	}
	if out != "Added bob to the whitelist" {
		t.Errorf("reply = %q", out)
	}
}

func TestAccessEndpoints(t *testing.T) {
	h, _ := rconTestHost(t)
	a := &Agent{Host: h, HostID: "mbp2015", Name: "x", URL: "http://x", Token: agentToken}
	srv := newTestServer(t, a)
	if resp := call(t, srv, http.MethodPost, "/api/access", "", map[string]any{"action": "op", "name": "bob"}); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no token: %d, want 401", resp.StatusCode)
	}
	if resp := call(t, srv, http.MethodPost, "/api/access", agentToken, map[string]any{"action": "op", "name": "bob"}); resp.StatusCode != http.StatusOK {
		t.Errorf("op: %d, want 200", resp.StatusCode)
	}
	if resp := call(t, srv, http.MethodGet, "/api/access", "", nil); resp.StatusCode != http.StatusOK {
		t.Errorf("GET access: %d", resp.StatusCode)
	}
}

// rconTestHost is a host whose fake server answers the access commands.
func rconTestHost(t *testing.T) (*Host, string) {
	t.Helper()
	h := rconHost(t, "secret", map[string][]string{
		"whitelist add bob": {"Added bob to the whitelist"},
		"op bob":            {"Made bob a server operator"},
	})
	return h, ""
}
