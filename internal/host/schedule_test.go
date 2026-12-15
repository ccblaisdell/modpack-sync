package host

import (
	"net/http"
	"testing"
	"time"
)

func at(h, m int) time.Time {
	return time.Date(2026, 12, 15, h, m, 0, 0, time.Local)
}

func TestScheduleDecision(t *testing.T) {
	on := Schedule{Enabled: true, At: "04:00"}
	cases := []struct {
		name    string
		s       Schedule
		now     time.Time
		players int
		want    restartAction
	}{
		{"disabled", Schedule{At: "04:00"}, at(4, 30), 0, restartNone},
		{"before the time", on, at(3, 59), 0, restartNone},
		{"at the time, empty", on, at(4, 0), 0, restartNow},
		{"players online, within grace", on, at(4, 30), 2, restartWait},
		{"players online, grace over", on, at(6, 30), 2, restartNow},
		{"already done today", Schedule{Enabled: true, At: "04:00", LastRun: "2026-12-15"}, at(4, 30), 0, restartNone},
		{"done yesterday, due today", Schedule{Enabled: true, At: "04:00", LastRun: "2026-12-14"}, at(4, 30), 0, restartNow},
	}
	for _, c := range cases {
		if got := scheduleDecision(c.s, c.now, c.players); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSaveScheduleValidatesAndKeepsLastRun(t *testing.T) {
	h := &Host{Cfg: DefaultConfig(t.TempDir()), Runner: &fakeRunner{}}
	if err := h.SaveSchedule(Schedule{Enabled: true, At: "25:00"}); err == nil {
		t.Error("bad time accepted")
	}
	if err := h.SaveSchedule(Schedule{Enabled: true, At: "04:30"}); err != nil {
		t.Fatal(err)
	}
	if err := h.markScheduleRun("2026-12-15"); err != nil {
		t.Fatal(err)
	}
	if err := h.SaveSchedule(Schedule{Enabled: false, At: "05:00"}); err != nil {
		t.Fatal(err)
	}
	s, _ := h.LoadSchedule()
	if s.Enabled || s.At != "05:00" || s.LastRun != "2026-12-15" {
		t.Errorf("schedule = %+v", s)
	}
}

func TestScheduleEndpoints(t *testing.T) {
	h := &Host{Cfg: DefaultConfig(t.TempDir()), Runner: &fakeRunner{}}
	a := &Agent{Host: h, HostID: "mbp2015", Name: "x", URL: "http://x", Token: agentToken}
	srv := newTestServer(t, a)
	if resp := call(t, srv, http.MethodPut, "/api/schedule", "", map[string]any{"enabled": true, "at": "04:00"}); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no token: %d", resp.StatusCode)
	}
	if resp := call(t, srv, http.MethodPut, "/api/schedule", agentToken, map[string]any{"enabled": true, "at": "04:00"}); resp.StatusCode != http.StatusOK {
		t.Errorf("put: %d", resp.StatusCode)
	}
}
