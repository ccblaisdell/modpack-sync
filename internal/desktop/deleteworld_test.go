package desktop

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// deleteWorldHost answers DELETE /api/worlds/{name} like the host agent.
type deleteWorldHost struct {
	mu      sync.Mutex
	calls   []string
	auths   []string
	status  int    // status for the delete; 0 means 200
	errText string // error message sent with a non-2xx status
}

func (dh *deleteWorldHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	dh.mu.Lock()
	defer dh.mu.Unlock()
	if r.Method != http.MethodDelete || !strings.HasPrefix(r.URL.Path, "/api/worlds/") {
		dh.calls = append(dh.calls, r.Method+" "+r.URL.Path)
		http.Error(w, "nope", http.StatusNotFound)
		return
	}
	dh.calls = append(dh.calls, "DELETE "+r.URL.EscapedPath())
	dh.auths = append(dh.auths, r.Header.Get("Authorization"))
	w.Header().Set("Content-Type", "application/json")
	if dh.status != 0 && dh.status != http.StatusOK {
		w.WriteHeader(dh.status)
		json.NewEncoder(w).Encode(map[string]string{"error": dh.errText})
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"deleted": strings.TrimPrefix(r.URL.Path, "/api/worlds/")})
}

func TestHostDeleteWorldSendsDeleteWithToken(t *testing.T) {
	r := newRig(t)
	dh := &deleteWorldHost{}
	hostSrv := httptest.NewServer(dh)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)

	if err := r.svc.HostDeleteWorld(r.ctx, "mbp2015", "Skyblock Adventure"); err != nil {
		t.Fatal(err)
	}
	dh.mu.Lock()
	defer dh.mu.Unlock()
	if len(dh.calls) != 1 || dh.calls[0] != "DELETE /api/worlds/Skyblock%20Adventure" {
		t.Fatalf("calls = %v", dh.calls)
	}
	if dh.auths[0] != "Bearer "+testToken {
		t.Errorf("auth = %q", dh.auths[0])
	}
}

func TestHostDeleteWorldSurfacesHostError(t *testing.T) {
	r := newRig(t)
	dh := &deleteWorldHost{status: http.StatusConflict, errText: "the world is running; switch away first"}
	hostSrv := httptest.NewServer(dh)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)

	err := r.svc.HostDeleteWorld(r.ctx, "mbp2015", "Skyblock")
	if err == nil || !strings.Contains(err.Error(), "the world is running") {
		t.Errorf("err = %v, want the host's 409 message", err)
	}
}

func TestHostDeleteWorldRejectsBadNameWithoutCalling(t *testing.T) {
	r := newRig(t)
	dh := &deleteWorldHost{}
	hostSrv := httptest.NewServer(dh)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)

	for _, name := range []string{"", "   ", " Sky", "-sky", "../sky", "a/b", strings.Repeat("a", 41)} {
		if err := r.svc.HostDeleteWorld(r.ctx, "mbp2015", name); err == nil {
			t.Errorf("%q: no error", name)
		}
	}
	dh.mu.Lock()
	defer dh.mu.Unlock()
	if len(dh.calls) != 0 {
		t.Errorf("host was called: %v", dh.calls)
	}
}

func TestDeleteWorldRoute(t *testing.T) {
	r := newRig(t)
	dh := &deleteWorldHost{status: http.StatusConflict, errText: "the world is running"}
	hostSrv := httptest.NewServer(dh)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)
	h := Handler(r.svc, testUIHost)

	// The host refuses with 409; the route reports it as a 400 with the message.
	body := `{"host_id":"mbp2015","world":"Skyblock"}`
	post := httptest.NewRequest("POST", "/api/host/delete-world", strings.NewReader(body))
	post.Host = testUIHost
	post.Header.Set("X-PackShare", "1")
	post.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, post)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "the world is running") {
		t.Errorf("409 route: %d %s", rec.Code, rec.Body.String())
	}

	dh.mu.Lock()
	dh.status = 0
	dh.mu.Unlock()
	post = httptest.NewRequest("POST", "/api/host/delete-world", strings.NewReader(body))
	post.Host = testUIHost
	post.Header.Set("X-PackShare", "1")
	post.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, post)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Errorf("delete route: %d %s", rec.Code, rec.Body.String())
	}

	bad := httptest.NewRequest("POST", "/api/host/delete-world", strings.NewReader(`{"host_id":"mbp2015","world":"../sky"}`))
	bad.Host = testUIHost
	bad.Header.Set("X-PackShare", "1")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, bad)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("bad name route: %d, want 400", rec.Code)
	}
}
