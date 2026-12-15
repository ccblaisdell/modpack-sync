package host

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/ccblaisdell/modpack-sync/internal/client"
	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

const agentToken = "family-publish-token"

// fakeReporter records status reports.
type fakeReporter struct {
	mu  sync.Mutex
	saw []client.HostReport
}

func (f *fakeReporter) PutHost(_ context.Context, _ string, rep client.HostReport) (client.HostRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saw = append(f.saw, rep)
	return client.HostRecord{}, nil
}

// blockingRunner holds the "stop" command until released, so a test can overlap requests.
type blockingRunner struct {
	fakeRunner
	gate chan struct{}
}

func (b *blockingRunner) Run(ctx context.Context, dir, name string, args ...string) (string, error) {
	if len(args) > 0 && args[len(args)-1] == "stop" {
		<-b.gate
	}
	return b.fakeRunner.Run(ctx, dir, name, args...)
}

func newAgentEnv(t *testing.T, runner Runner) (*Agent, *fakeSource, *httptest.Server, *fakeReporter) {
	t.Helper()
	root := t.TempDir()
	v1 := map[string][]byte{"mods/a.jar": []byte("a1")}
	src := &fakeSource{manifests: map[int]manifest.Manifest{1: pack(1, v1, "1.21.1")}, latest: 1}
	addBlobs(src, v1)
	rep := &fakeReporter{}
	h := &Host{Cfg: DefaultConfig(root), Source: src, Runner: runner}
	a := &Agent{Host: h, HostID: "mbp2015", Name: "Minecraft (MBP)", URL: "http://x:8766", Token: agentToken, Report: rep}
	srv := httptest.NewServer(a.Handler())
	t.Cleanup(srv.Close)
	t.Cleanup(a.Wait)
	return a, src, srv, rep
}

func call(t *testing.T, srv *httptest.Server, method, path, token string, body any) *http.Response {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		json.NewEncoder(&buf).Encode(body)
	}
	req, _ := http.NewRequest(method, srv.URL+path, &buf)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestAgentRequiresToken(t *testing.T) {
	_, _, srv, _ := newAgentEnv(t, &fakeRunner{})
	for _, path := range []string{"/api/sync", "/api/start", "/api/stop", "/api/restart"} {
		if resp := call(t, srv, http.MethodPost, path, "", map[string]any{"pack_id": "xgcqe8qo"}); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("POST %s without token: %d, want 401", path, resp.StatusCode)
		}
	}
	if resp := call(t, srv, http.MethodPost, "/api/sync", "wrong", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong token: %d, want 401", resp.StatusCode)
	}
	// Status is open to the LAN.
	if resp := call(t, srv, http.MethodGet, "/api/status", "", nil); resp.StatusCode != http.StatusOK {
		t.Errorf("GET status: %d, want 200", resp.StatusCode)
	}
}

func TestAgentSyncRunsInBackgroundAndReports(t *testing.T) {
	a, _, srv, rep := newAgentEnv(t, &fakeRunner{})
	resp := call(t, srv, http.MethodPost, "/api/sync", agentToken, map[string]any{"pack_id": "xgcqe8qo"})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("sync: %d, want 202", resp.StatusCode)
	}
	a.Wait()

	st := call(t, srv, http.MethodGet, "/api/status", "", nil)
	var body statusBody
	json.NewDecoder(st.Body).Decode(&body)
	if body.State.PackID != "xgcqe8qo" || body.State.Version != 1 || body.Busy != "" || body.LastError != "" {
		t.Errorf("status after sync = %+v", body)
	}
	rep.mu.Lock()
	defer rep.mu.Unlock()
	if len(rep.saw) == 0 || rep.saw[len(rep.saw)-1].PackID != "xgcqe8qo" || rep.saw[len(rep.saw)-1].Busy != "" {
		t.Errorf("last report = %+v", rep.saw)
	}
}

func TestAgentRejectsOverlappingOperation(t *testing.T) {
	gate := make(chan struct{})
	runner := &blockingRunner{gate: gate}
	a, _, srv, _ := newAgentEnv(t, runner)
	// Pretend a server exists so Sync takes the stop path.
	if err := os.WriteFile(filepath.Join(a.Host.Cfg.Root, "compose.yaml"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	if resp := call(t, srv, http.MethodPost, "/api/sync", agentToken, map[string]any{"pack_id": "xgcqe8qo"}); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("first sync: %d", resp.StatusCode)
	}
	resp := call(t, srv, http.MethodPost, "/api/start", agentToken, nil)
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("second op while busy: %d, want 409", resp.StatusCode)
	}
	close(gate)
	a.Wait()
	if resp := call(t, srv, http.MethodPost, "/api/start", agentToken, nil); resp.StatusCode != http.StatusAccepted {
		t.Errorf("op after the first finished: %d, want 202", resp.StatusCode)
	}
	a.Wait()
}

func TestAgentRecordsFailure(t *testing.T) {
	a, src, srv, _ := newAgentEnv(t, &fakeRunner{})
	src.manifests[2] = pack(2, map[string][]byte{"mods/x.jar": []byte("x")}, "1.21.1") // blob missing
	if resp := call(t, srv, http.MethodPost, "/api/sync", agentToken, map[string]any{"pack_id": "xgcqe8qo", "version": 2}); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("sync: %d", resp.StatusCode)
	}
	a.Wait()
	st := call(t, srv, http.MethodGet, "/api/status", "", nil)
	var body statusBody
	json.NewDecoder(st.Body).Decode(&body)
	if body.LastError == "" || body.Busy != "" {
		t.Errorf("status after failure = %+v, want last_error set and no busy", body)
	}
}

func TestAgentValidatesSyncRequest(t *testing.T) {
	_, _, srv, _ := newAgentEnv(t, &fakeRunner{})
	for what, body := range map[string]map[string]any{
		"bad pack id": {"pack_id": "../x"},
		"negative":    {"pack_id": "xgcqe8qo", "version": -1},
	} {
		if resp := call(t, srv, http.MethodPost, "/api/sync", agentToken, body); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", what, resp.StatusCode)
		}
	}
}
