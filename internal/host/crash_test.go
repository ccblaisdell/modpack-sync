package host

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCrashReportsListAndRead(t *testing.T) {
	h := &Host{Cfg: DefaultConfig(t.TempDir()), Runner: &fakeRunner{}}
	dir := h.crashDir()
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "crash-2026-12-15_10.00.00-server.txt"), []byte("boom"), 0o644)
	os.WriteFile(filepath.Join(dir, "notes.md"), []byte("not a report"), 0o644)

	list, err := h.ListCrashReports()
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	text, err := h.ReadCrashReport(list[0].Name)
	if err != nil || text != "boom" {
		t.Errorf("read = %q, %v", text, err)
	}
	for _, bad := range []string{"../secret.txt", "notes.md", "a/b.txt"} {
		if _, err := h.ReadCrashReport(bad); err == nil {
			t.Errorf("ReadCrashReport(%q): want error", bad)
		}
	}
}

func TestCrashEndpoints(t *testing.T) {
	h := &Host{Cfg: DefaultConfig(t.TempDir()), Runner: &fakeRunner{}}
	a := &Agent{Host: h, HostID: "mbp2015", Name: "x", URL: "http://x", Token: agentToken}
	srv := newTestServer(t, a)
	if resp := call(t, srv, http.MethodGet, "/api/crash-reports", "", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no token: %d, want 401", resp.StatusCode)
	}
	if resp := call(t, srv, http.MethodGet, "/api/crash-reports", agentToken, nil); resp.StatusCode != http.StatusOK {
		t.Errorf("list: %d", resp.StatusCode)
	}
	if resp := call(t, srv, http.MethodGet, "/api/crash-reports/missing.txt", agentToken, nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("missing: %d, want 404", resp.StatusCode)
	}
}

func TestJoinLeaveAndDiskEvents(t *testing.T) {
	var w watch
	t0 := mustTime()
	w.observe(Metrics{At: t0, Container: "running", Players: []string{}})
	w.observe(Metrics{At: t0.Add(1e9 * 60), Container: "running", Players: []string{"alice"}})
	w.observe(Metrics{At: t0.Add(2e9 * 60), Container: "running", Players: []string{}})
	kinds := []string{}
	for _, e := range w.since(0) {
		kinds = append(kinds, e.Kind+":"+e.Text)
	}
	if len(kinds) != 2 || kinds[0] != "joined:alice joined the server." || kinds[1] != "left:alice left the server." {
		t.Errorf("events = %v", kinds)
	}

	var d watch
	d.observe(Metrics{At: t0, Container: "running", DiskTotalBytes: 100e9, DiskFreeBytes: 2e9})
	if ev := d.since(0); len(ev) != 1 || ev[0].Kind != "disk-low" {
		t.Errorf("disk events = %+v", ev)
	}
}

func mustTime() time.Time { return time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC) }
