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

// propsHostFake serves settings and records writes.
type propsHostFake struct {
	mu     sync.Mutex
	writes []string
}

func (p *propsHostFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	p.mu.Lock()
	defer p.mu.Unlock()
	switch r.Method {
	case http.MethodGet:
		json.NewEncoder(w).Encode(map[string]any{
			"specs":  []map[string]any{{"key": "pvp", "label": "PvP", "kind": "bool"}},
			"values": map[string]string{"pvp": "false"},
		})
	case http.MethodPut:
		p.writes = append(p.writes, r.Header.Get("Authorization")+" "+string(body))
		w.Write([]byte(`{"ok":true}`))
	}
}

func TestHostPropertiesGetAndSet(t *testing.T) {
	r := newRig(t)
	ph := &propsHostFake{}
	hostSrv := httptest.NewServer(ph)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)

	props, err := r.svc.HostPropertiesGet(r.ctx, "mbp2015")
	if err != nil {
		t.Fatal(err)
	}
	if len(props.Specs) != 1 || props.Values["pvp"] != "false" {
		t.Errorf("props = %+v", props)
	}
	if err := r.svc.HostPropertiesSet(r.ctx, "mbp2015", map[string]string{"pvp": "true"}); err != nil {
		t.Fatal(err)
	}
	ph.mu.Lock()
	defer ph.mu.Unlock()
	if len(ph.writes) != 1 || !strings.HasPrefix(ph.writes[0], "Bearer "+testToken+" ") || !strings.Contains(ph.writes[0], `"pvp":"true"`) {
		t.Errorf("writes = %v", ph.writes)
	}
}
