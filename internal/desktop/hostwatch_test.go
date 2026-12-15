package desktop

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// alertHost serves metrics and a growing list of alerts, like the host agent.
type alertHost struct {
	mu     sync.Mutex
	events []HostEvent
}

func (a *alertHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch r.URL.Path {
	case "/api/metrics":
		json.NewEncoder(w).Encode(HostMetrics{Container: "running", TPS: 19.8, MemTotalBytes: 16 << 30, MemAvailBytes: 8 << 30, TempC: 66})
	case "/api/events":
		since, _ := strconv.Atoi(r.URL.Query().Get("since"))
		out := []HostEvent{}
		for _, e := range a.events {
			if e.ID > since {
				out = append(out, e)
			}
		}
		json.NewEncoder(w).Encode(out)
	default:
		http.NotFound(w, r)
	}
}

func TestHostAlertsAnnounceOnceAndMetricsReachState(t *testing.T) {
	r := newRig(t)
	ah := &alertHost{events: []HostEvent{{ID: 1, Kind: "stopped", Text: "old alert"}}}
	hostSrv := httptest.NewServer(ah)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)

	// First poll: the existing alert is recorded, not announced.
	r.svc.pollHosts(r.ctx)
	if len(r.notes) != 0 {
		t.Fatalf("first poll announced old alerts: %q", r.notes)
	}

	ah.mu.Lock()
	ah.events = append(ah.events, HostEvent{ID: 2, Kind: "stopped", Text: "The Minecraft server stopped unexpectedly."})
	ah.mu.Unlock()
	r.svc.pollHosts(r.ctx)
	r.svc.pollHosts(r.ctx) // the same alert again must not repeat
	if len(r.notes) != 1 || !strings.Contains(r.notes[0], "stopped unexpectedly") {
		t.Fatalf("notes = %q, want one alert", r.notes)
	}

	st := r.svc.State(r.ctx)
	if len(st.Hosts) != 1 || st.Hosts[0].Metrics == nil || st.Hosts[0].Metrics.TPS != 19.8 {
		t.Errorf("state host metrics = %+v", st.Hosts)
	}
}

func TestHostGoingSilentIsAnnouncedOnce(t *testing.T) {
	r := newRig(t)
	ah := &alertHost{}
	hostSrv := httptest.NewServer(ah)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)

	r.svc.pollHosts(r.ctx) // online
	if len(r.notes) != 0 {
		t.Fatalf("online host announced: %q", r.notes)
	}
	// The host stops reporting: its record is now an hour old.
	rec := `{"host_id":"mbp2015","last_seen":"` + time.Now().Add(-time.Hour).UTC().Format(time.RFC3339) + `","name":"Minecraft (MBP)","url":"` + hostSrv.URL + `","state":"running"}`
	if err := os.WriteFile(filepath.Join(r.dataDir, "hosts", "mbp2015.json"), []byte(rec), 0o644); err != nil {
		t.Fatal(err)
	}
	r.svc.pollHosts(r.ctx)
	r.svc.pollHosts(r.ctx)
	if len(r.notes) != 1 || !strings.Contains(r.notes[0], "stopped reporting") {
		t.Errorf("notes = %q, want one offline notice", r.notes)
	}
}
