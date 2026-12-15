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

// modsHost serves a mod list and records exclude changes.
type modsHost struct {
	mu       sync.Mutex
	excludes []string
}

func (m *modsHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	m.mu.Lock()
	defer m.mu.Unlock()
	switch r.URL.Path {
	case "/api/mods":
		json.NewEncoder(w).Encode(map[string]any{"pack_id": "xgcqe8qo", "version": 2, "mods": []HostMod{
			{Path: "mods/a.jar", Name: "a.jar"}, {Path: "mods/b.jar", Name: "b.jar", Excluded: true}}})
	case "/api/mods/exclude":
		m.excludes = append(m.excludes, r.Header.Get("Authorization")+" "+string(body))
		w.Write([]byte(`{"ok":true}`))
	default:
		http.NotFound(w, r)
	}
}

func TestHostModsAndExclude(t *testing.T) {
	r := newRig(t)
	mh := &modsHost{}
	hostSrv := httptest.NewServer(mh)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)

	list, err := r.svc.HostMods(r.ctx, "mbp2015")
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Mods) != 2 || list.Mods[1].Excluded != true || list.Mods[0].Excluded {
		t.Errorf("mods = %+v", list.Mods)
	}
	if err := r.svc.HostSetExcluded(r.ctx, "mbp2015", "mods/a.jar", true); err != nil {
		t.Fatal(err)
	}
	mh.mu.Lock()
	defer mh.mu.Unlock()
	if len(mh.excludes) != 1 || !strings.HasPrefix(mh.excludes[0], "Bearer "+testToken+" ") || !strings.Contains(mh.excludes[0], `"excluded":true`) {
		t.Errorf("exclude calls = %v", mh.excludes)
	}
}
