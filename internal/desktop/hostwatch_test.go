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
	// full makes /api/events return every event, ignoring since, to test duplicates.
	full bool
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
			if a.full || e.ID > since {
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
	r.svc.notifyWG.Wait()
	if len(r.notesSnapshot()) != 0 {
		t.Fatalf("first poll announced old alerts: %q", r.notesSnapshot())
	}

	ah.mu.Lock()
	ah.events = append(ah.events, HostEvent{ID: 2, Kind: "stopped", Text: "The Minecraft server stopped unexpectedly."})
	ah.mu.Unlock()
	r.svc.pollHosts(r.ctx)
	r.svc.notifyWG.Wait()
	r.svc.pollHosts(r.ctx) // the same alert again must not repeat
	r.svc.notifyWG.Wait()
	if len(r.notesSnapshot()) != 1 || !strings.Contains(r.notesSnapshot()[0], "stopped unexpectedly") {
		t.Fatalf("notes = %q, want one alert", r.notesSnapshot())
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
	r.svc.notifyWG.Wait()
	if len(r.notesSnapshot()) != 0 {
		t.Fatalf("online host announced: %q", r.notesSnapshot())
	}
	// The host stops reporting: its record is now an hour old.
	rec := `{"host_id":"mbp2015","last_seen":"` + time.Now().Add(-time.Hour).UTC().Format(time.RFC3339) + `","name":"Minecraft (MBP)","url":"` + hostSrv.URL + `","state":"running"}`
	if err := os.WriteFile(filepath.Join(r.dataDir, "hosts", "mbp2015.json"), []byte(rec), 0o644); err != nil {
		t.Fatal(err)
	}
	r.svc.pollHosts(r.ctx)
	r.svc.notifyWG.Wait()
	r.svc.pollHosts(r.ctx)
	r.svc.notifyWG.Wait()
	if len(r.notesSnapshot()) != 1 || !strings.Contains(r.notesSnapshot()[0], "stopped reporting") {
		t.Errorf("notes = %q, want one offline notice", r.notesSnapshot())
	}
}

func TestHostEventFeedNewestFirstAndAnnouncesNewOnce(t *testing.T) {
	r := newRig(t)
	ah := &alertHost{events: []HostEvent{
		{ID: 1, Kind: "joined", Text: "Pat joined"},
		{ID: 2, Kind: "left", Text: "Pat left"},
		{ID: 3, Kind: "restart", Text: "Restarted"},
	}}
	hostSrv := httptest.NewServer(ah)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)

	// First poll fills the feed with the existing events and announces none.
	r.svc.pollHosts(r.ctx)
	r.svc.notifyWG.Wait()
	if len(r.notesSnapshot()) != 0 {
		t.Fatalf("first poll announced old events: %q", r.notesSnapshot())
	}
	st := r.svc.State(r.ctx)
	if len(st.Hosts) != 1 {
		t.Fatalf("hosts = %+v", st.Hosts)
	}
	if got := eventIDs(st.Hosts[0].Events); !equalInts(got, []int{3, 2, 1}) {
		t.Fatalf("feed IDs = %v, want [3 2 1]", got)
	}

	// A new event goes to the front of the feed and is announced once.
	ah.mu.Lock()
	ah.events = append(ah.events, HostEvent{ID: 4, Kind: "left", Text: "Sam left"})
	ah.mu.Unlock()
	r.svc.pollHosts(r.ctx)
	r.svc.notifyWG.Wait()
	r.svc.pollHosts(r.ctx)
	r.svc.notifyWG.Wait()
	if len(r.notesSnapshot()) != 1 || !strings.Contains(r.notesSnapshot()[0], "Sam left") {
		t.Fatalf("notes = %q, want one notice for the new event", r.notesSnapshot())
	}
	st = r.svc.State(r.ctx)
	if got := eventIDs(st.Hosts[0].Events); !equalInts(got, []int{4, 3, 2, 1}) {
		t.Errorf("feed IDs = %v, want [4 3 2 1]", got)
	}
}

func TestHostEventFeedCappedAndNoDuplicates(t *testing.T) {
	r := newRig(t)
	ah := &alertHost{}
	for i := 1; i <= 60; i++ {
		ah.events = append(ah.events, HostEvent{ID: i, Kind: "update", Text: "update"})
	}
	hostSrv := httptest.NewServer(ah)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)

	r.svc.pollHosts(r.ctx)
	r.svc.notifyWG.Wait()
	st := r.svc.State(r.ctx)
	feed := st.Hosts[0].Events
	if len(feed) != hostFeedMax {
		t.Fatalf("feed has %d events, want %d", len(feed), hostFeedMax)
	}
	if feed[0].ID != 60 || feed[len(feed)-1].ID != 11 {
		t.Errorf("feed runs %d..%d, want 60..11", feed[0].ID, feed[len(feed)-1].ID)
	}

	// The host sends everything again, plus new events: still capped, no repeats.
	ah.mu.Lock()
	ah.full = true
	for i := 61; i <= 65; i++ {
		ah.events = append(ah.events, HostEvent{ID: i, Kind: "update", Text: "update"})
	}
	ah.mu.Unlock()
	r.svc.pollHosts(r.ctx)
	r.svc.notifyWG.Wait()
	r.svc.pollHosts(r.ctx)
	r.svc.notifyWG.Wait()
	st = r.svc.State(r.ctx)
	feed = st.Hosts[0].Events
	if len(feed) != hostFeedMax {
		t.Fatalf("feed has %d events after repeats, want %d", len(feed), hostFeedMax)
	}
	seen := map[int]bool{}
	for i, e := range feed {
		if seen[e.ID] {
			t.Fatalf("duplicate event ID %d in feed", e.ID)
		}
		seen[e.ID] = true
		if i > 0 && feed[i-1].ID <= e.ID {
			t.Fatalf("feed not newest first at %d: %d then %d", i, feed[i-1].ID, e.ID)
		}
	}
	if feed[0].ID != 65 || feed[len(feed)-1].ID != 16 {
		t.Errorf("feed runs %d..%d, want 65..16", feed[0].ID, feed[len(feed)-1].ID)
	}
	if len(r.notesSnapshot()) != 5 {
		t.Errorf("notes = %d, want 5 (one per new event)", len(r.notesSnapshot()))
	}
}

func eventIDs(evs []HostEvent) []int {
	out := []int{}
	for _, e := range evs {
		out = append(out, e.ID)
	}
	return out
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestHostActionsAreFedButNotAnnounced(t *testing.T) {
	r := newRig(t)
	ah := &alertHost{events: []HostEvent{{ID: 1, Kind: "joined", Text: "Pat joined"}}}
	hostSrv := httptest.NewServer(ah)
	t.Cleanup(hostSrv.Close)
	registerHost(t, r, "mbp2015", hostSrv.URL)
	r.svc.pollHosts(r.ctx)
	r.svc.notifyWG.Wait()

	ah.mu.Lock()
	ah.events = append(ah.events,
		HostEvent{ID: 2, Kind: "action", Actor: "Kitchen PC", Text: "Kitchen PC started the server"},
		HostEvent{ID: 3, Kind: "stopped", Text: "The Minecraft server stopped unexpectedly."},
	)
	ah.mu.Unlock()
	r.svc.pollHosts(r.ctx)
	r.svc.notifyWG.Wait()
	r.svc.pollHosts(r.ctx)
	r.svc.notifyWG.Wait()

	if len(r.notesSnapshot()) != 1 || !strings.Contains(r.notesSnapshot()[0], "stopped unexpectedly") {
		t.Fatalf("notes = %q, want only the stopped notice", r.notesSnapshot())
	}
	st := r.svc.State(r.ctx)
	feed := st.Hosts[0].Events
	if len(feed) != 3 || feed[1].Kind != "action" || feed[1].Actor != "Kitchen PC" {
		t.Errorf("feed = %+v, want the action kept with its actor", feed)
	}
}
