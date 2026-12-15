package desktop

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ccblaisdell/modpack-sync/internal/client"
)

// fakeHost records what the PC app sends it and answers with a canned status.
type fakeHost struct {
	mu     sync.Mutex
	status int
	calls  []string // "METHOD path auth body"
}

func (f *fakeHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(body))
	status := f.status
	f.mu.Unlock()
	if status == 0 {
		status = http.StatusAccepted
	}
	if status != http.StatusAccepted {
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]string{"error": "busy: stop xgcqe8qo"})
		return
	}
	w.WriteHeader(status)
	w.Write([]byte(`{"started":"x"}`))
}

// registerHost reports a host to the rig's Pack Share server.
func registerHost(t *testing.T, r *rig, id, url string) {
	t.Helper()
	cli := client.New(r.server, testToken)
	if _, err := cli.PutHost(context.Background(), id, client.HostReport{Name: "Minecraft (MBP)", URL: url, State: "running", PackID: "xgcqe8qo", Version: 2, PackName: "new dificulty"}); err != nil {
		t.Fatal(err)
	}
}

func TestHostActionForwardsWithToken(t *testing.T) {
	r := newRig(t)
	fh := &fakeHost{}
	hostSrv := httptest.NewServer(fh)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)

	if err := r.svc.HostAction(r.ctx, "mbp2015", "sync", "xgcqe8qo", 2); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.HostAction(r.ctx, "mbp2015", "restart", "", 0); err != nil {
		t.Fatal(err)
	}
	fh.mu.Lock()
	defer fh.mu.Unlock()
	if len(fh.calls) != 2 {
		t.Fatalf("host got %d calls, want 2: %v", len(fh.calls), fh.calls)
	}
	if !strings.HasPrefix(fh.calls[0], "POST /api/sync Bearer "+testToken+" ") || !strings.Contains(fh.calls[0], `"pack_id":"xgcqe8qo"`) {
		t.Errorf("sync call = %q", fh.calls[0])
	}
	if !strings.HasPrefix(fh.calls[1], "POST /api/restart Bearer "+testToken) {
		t.Errorf("restart call = %q", fh.calls[1])
	}
}

func TestHostActionReportsBusyAndBadInput(t *testing.T) {
	r := newRig(t)
	fh := &fakeHost{status: http.StatusConflict}
	hostSrv := httptest.NewServer(fh)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)

	err := r.svc.HostAction(r.ctx, "mbp2015", "stop", "", 0)
	if err == nil || !strings.Contains(err.Error(), "busy") {
		t.Errorf("busy host: err = %v, want the host's busy message", err)
	}
	for what, call := range map[string]func() error{
		"unknown host": func() error { return r.svc.HostAction(r.ctx, "nobody", "start", "", 0) },
		"unknown op":   func() error { return r.svc.HostAction(r.ctx, "mbp2015", "format", "", 0) },
		"bad pack id":  func() error { return r.svc.HostAction(r.ctx, "mbp2015", "sync", "../x", 0) },
		"bad host id":  func() error { return r.svc.HostAction(r.ctx, "../x", "start", "", 0) },
		"negative ver": func() error { return r.svc.HostAction(r.ctx, "mbp2015", "sync", "xgcqe8qo", -1) },
	} {
		if err := call(); err == nil {
			t.Errorf("%s: want error", what)
		}
	}
	if len(fh.calls) != 1 {
		t.Errorf("only the busy stop should reach the host, got %v", fh.calls)
	}
}

func TestStateListsHosts(t *testing.T) {
	r := newRig(t)
	hostSrv := httptest.NewServer(&fakeHost{})
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)

	st := r.svc.State(r.ctx)
	if len(st.Hosts) != 1 {
		t.Fatalf("hosts = %+v, want one", st.Hosts)
	}
	h := st.Hosts[0]
	if h.HostID != "mbp2015" || !h.Online || h.PackName != "new dificulty" || h.State != "running" {
		t.Errorf("host view = %+v", h)
	}
}

func TestHostActionNeedsPublishToken(t *testing.T) {
	r := newRig(t)
	r.svc.opts.Config.PublishToken = ""
	if err := r.svc.HostAction(r.ctx, "mbp2015", "start", "", 0); err == nil {
		t.Error("want error without a publish token")
	}
}
