package desktop

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// consoleHost answers the console endpoints and records what it received.
type consoleHost struct {
	mu    sync.Mutex
	calls []string
}

func (c *consoleHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	c.mu.Lock()
	c.calls = append(c.calls, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Authorization")+" "+string(body))
	c.mu.Unlock()
	switch r.URL.Path {
	case "/api/command":
		json.NewEncoder(w).Encode(map[string]string{"output": "Made the server stop"})
	case "/api/console":
		json.NewEncoder(w).Encode(map[string]string{"text": "[INFO] started"})
	case "/api/players":
		json.NewEncoder(w).Encode(map[string]any{"count": 1, "players": []string{"alice"}})
	default:
		http.NotFound(w, r)
	}
}

func TestHostConsoleCommandsAndPlayers(t *testing.T) {
	r := newRig(t)
	ch := &consoleHost{}
	hostSrv := httptest.NewServer(ch)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)

	out, err := r.svc.HostCommand(r.ctx, "mbp2015", "say hi")
	if err != nil || out != "Made the server stop" {
		t.Fatalf("command: %q, %v", out, err)
	}
	text, err := r.svc.HostConsole(r.ctx, "mbp2015", 50, "")
	if err != nil || text != "[INFO] started" {
		t.Fatalf("console: %q, %v", text, err)
	}
	pl, err := r.svc.HostPlayerList(r.ctx, "mbp2015")
	if err != nil || pl.Count != 1 || pl.Players[0] != "alice" {
		t.Fatalf("players: %+v, %v", pl, err)
	}

	ch.mu.Lock()
	defer ch.mu.Unlock()
	if !strings.Contains(ch.calls[0], `POST /api/command Bearer `+testToken+` {"command":"say hi"}`) {
		t.Errorf("command call = %q", ch.calls[0])
	}
	if !strings.HasPrefix(ch.calls[1], "GET /api/console?lines=50&q= Bearer "+testToken) {
		t.Errorf("console call = %q", ch.calls[1])
	}
	if strings.Contains(ch.calls[2], "Bearer") {
		t.Errorf("players should not send the token: %q", ch.calls[2])
	}
}
