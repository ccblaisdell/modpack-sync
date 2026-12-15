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

// accessHost serves the access lists and records changes.
type accessHost struct {
	mu      sync.Mutex
	changes []string
}

func (a *accessHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	a.mu.Lock()
	defer a.mu.Unlock()
	switch r.Method + " " + r.URL.Path {
	case "GET /api/access":
		json.NewEncoder(w).Encode(map[string]any{"whitelist": []string{"bob"}, "ops": []string{}, "banned": []string{"troll"}})
	case "POST /api/access":
		a.changes = append(a.changes, r.Header.Get("Authorization")+" "+string(body))
		w.Write([]byte(`{"output":"ok"}`))
	default:
		http.NotFound(w, r)
	}
}

func TestHostAccessListAndChange(t *testing.T) {
	r := newRig(t)
	ah := &accessHost{}
	hostSrv := httptest.NewServer(ah)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)

	list, err := r.svc.HostAccess(r.ctx, "mbp2015")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(list.Whitelist, ",") != "bob" || strings.Join(list.Banned, ",") != "troll" {
		t.Errorf("access = %+v", list)
	}
	if err := r.svc.HostAccessChange(r.ctx, "mbp2015", "ban", "troll2"); err != nil {
		t.Fatal(err)
	}
	ah.mu.Lock()
	defer ah.mu.Unlock()
	if len(ah.changes) != 1 || !strings.HasPrefix(ah.changes[0], "Bearer "+testToken+" ") || !strings.Contains(ah.changes[0], `"action":"ban"`) {
		t.Errorf("changes = %v", ah.changes)
	}
}
