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

// newWorldHost answers the new-world endpoints like the host agent.
type newWorldHost struct {
	mu      sync.Mutex
	calls   []string
	bodies  []string
	auths   []string
	status  int    // status for POST /api/worlds; 0 means 202
	errText string // error message sent with a non-2xx status
}

func (nh *newWorldHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	nh.mu.Lock()
	defer nh.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/worlds/new-options":
		nh.calls = append(nh.calls, "GET "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"level_types":[{"id":"minecraft:normal","label":"Default"}],"game_rules":[{"key":"keepInventory","label":"Keep inventory","kind":"bool","default":false}],"difficulty":"normal","gamemode":"survival","max_datapacks":10}`))
	case r.Method == http.MethodPost && r.URL.Path == "/api/worlds":
		body, _ := io.ReadAll(r.Body)
		nh.calls = append(nh.calls, "POST "+r.URL.Path)
		nh.bodies = append(nh.bodies, string(body))
		nh.auths = append(nh.auths, r.Header.Get("Authorization"))
		if nh.status != 0 && nh.status != http.StatusAccepted {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(nh.status)
			json.NewEncoder(w).Encode(map[string]string{"error": nh.errText})
			return
		}
		w.WriteHeader(http.StatusAccepted)
	default:
		nh.calls = append(nh.calls, r.Method+" "+r.URL.Path)
		http.Error(w, "nope", http.StatusNotFound)
	}
}

func testSpec(name string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{
		"name":       name,
		"seed":       "42",
		"level_type": "minecraft:normal",
		"game_rules": map[string]string{"keepInventory": "true"},
		"datapacks":  []string{"https://example.com/a.zip"},
	})
	return b
}

func TestNewWorldOptionsPassThrough(t *testing.T) {
	r := newRig(t)
	nh := &newWorldHost{}
	hostSrv := httptest.NewServer(nh)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)

	raw, err := r.svc.HostNewWorldOptions(r.ctx, "mbp2015")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		LevelTypes []struct{ ID string } `json:"level_types"`
		Gamemode   string                `json:"gamemode"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("options are not JSON: %v", err)
	}
	if len(got.LevelTypes) != 1 || got.LevelTypes[0].ID != "minecraft:normal" || got.Gamemode != "survival" {
		t.Errorf("options = %s", raw)
	}
}

func TestHostCreateWorldSendsSpecWithToken(t *testing.T) {
	r := newRig(t)
	nh := &newWorldHost{}
	hostSrv := httptest.NewServer(nh)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)

	spec := testSpec("Skyblock 2")
	if err := r.svc.HostCreateWorld(r.ctx, "mbp2015", spec); err != nil {
		t.Fatal(err)
	}
	nh.mu.Lock()
	defer nh.mu.Unlock()
	if len(nh.calls) != 1 || nh.calls[0] != "POST /api/worlds" {
		t.Fatalf("calls = %v", nh.calls)
	}
	if nh.auths[0] != "Bearer "+testToken {
		t.Errorf("auth = %q", nh.auths[0])
	}
	if nh.bodies[0] != string(spec) {
		t.Errorf("body = %s, want %s", nh.bodies[0], spec)
	}
}

func TestHostCreateWorldSurfacesHostError(t *testing.T) {
	r := newRig(t)
	nh := &newWorldHost{status: http.StatusConflict, errText: `a world named "Skyblock" already exists`}
	hostSrv := httptest.NewServer(nh)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)

	err := r.svc.HostCreateWorld(r.ctx, "mbp2015", testSpec("Skyblock"))
	if err == nil || !strings.Contains(err.Error(), `already exists`) {
		t.Errorf("err = %v, want the host's 409 message", err)
	}
}

func TestHostCreateWorldRejectsBadNameWithoutCalling(t *testing.T) {
	r := newRig(t)
	nh := &newWorldHost{}
	hostSrv := httptest.NewServer(nh)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)

	long := strings.Repeat("a", 41)
	for name, spec := range map[string]string{
		"missing":     `{"seed":"1"}`,
		"null":        `{"name":null}`,
		"empty":       `{"name":""}`,
		"blank":       `{"name":"   "}`,
		"leading":     `{"name":" Sky"}`,
		"dash start":  `{"name":"-sky"}`,
		"slash":       `{"name":"../sky"}`,
		"too long":    `{"name":"` + long + `"}`,
		"not object":  `["Sky"]`,
		"not json":    `Sky`,
		"empty input": ``,
	} {
		if err := r.svc.HostCreateWorld(r.ctx, "mbp2015", json.RawMessage(spec)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	nh.mu.Lock()
	defer nh.mu.Unlock()
	if len(nh.calls) != 0 {
		t.Errorf("host was called: %v", nh.calls)
	}
}

func TestNewWorldRoutes(t *testing.T) {
	r := newRig(t)
	nh := &newWorldHost{}
	hostSrv := httptest.NewServer(nh)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)
	h := Handler(r.svc, testUIHost)

	get := httptest.NewRequest("GET", "/api/host/new-world-options?host_id=mbp2015", nil)
	get.Host = testUIHost
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, get)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "level_types") {
		t.Errorf("options route: %d %s", rec.Code, rec.Body.String())
	}

	body := `{"host_id":"mbp2015","spec":` + string(testSpec("Skyblock")) + `}`
	post := httptest.NewRequest("POST", "/api/host/new-world", strings.NewReader(body))
	post.Host = testUIHost
	post.Header.Set("X-PackShare", "1")
	post.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, post)
	if rec.Code != http.StatusAccepted {
		t.Errorf("create route: %d %s", rec.Code, rec.Body.String())
	}

	bad := httptest.NewRequest("POST", "/api/host/new-world", strings.NewReader(`{"host_id":"mbp2015","spec":{"name":""}}`))
	bad.Host = testUIHost
	bad.Header.Set("X-PackShare", "1")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, bad)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("bad name route: %d, want 400", rec.Code)
	}
}
