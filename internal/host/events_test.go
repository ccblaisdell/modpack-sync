package host

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func sample(at time.Time, state string, restarts int) Metrics {
	return Metrics{At: at, Container: state, Restarts: restarts}
}

func TestUnexpectedStopIsAnEvent(t *testing.T) {
	var w watch
	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	w.observe(sample(t0, "running", 0))
	w.observe(sample(t0.Add(time.Minute), "exited", 0))
	ev := w.since(0)
	if len(ev) != 1 || ev[0].Kind != "stopped" {
		t.Fatalf("events = %+v, want one stopped event", ev)
	}
}

func TestStopAfterOperationIsQuiet(t *testing.T) {
	var w watch
	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	w.observe(sample(t0, "running", 0))
	w.noteOp(t0.Add(time.Minute)) // the host just stopped the server itself
	w.observe(sample(t0.Add(time.Minute+30*time.Second), "exited", 0))
	if ev := w.since(0); len(ev) != 0 {
		t.Errorf("expected stop reported as an alert: %+v", ev)
	}
}

func TestRestartLoopIsOneEventUntilItRepeats(t *testing.T) {
	var w watch
	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	w.observe(sample(t0, "running", 1))
	w.observe(sample(t0.Add(1*time.Minute), "running", 2))
	w.observe(sample(t0.Add(2*time.Minute), "running", 3))
	w.observe(sample(t0.Add(3*time.Minute), "running", 4))
	w.observe(sample(t0.Add(4*time.Minute), "running", 5)) // still looping, but already alerted
	var loops int
	for _, e := range w.since(0) {
		if e.Kind == "restart-loop" {
			loops++
		}
	}
	if loops != 1 {
		t.Errorf("restart-loop events = %d, want 1", loops)
	}
}

func TestSinceReturnsOnlyNewEvents(t *testing.T) {
	var w watch
	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	w.observe(sample(t0, "running", 0))
	w.observe(sample(t0.Add(time.Minute), "exited", 0))
	first := w.since(0)
	w.observe(sample(t0.Add(2*time.Minute), "running", 0))
	w.observe(sample(t0.Add(3*time.Minute), "exited", 0))
	later := w.since(first[0].ID)
	if len(later) != 1 || later[0].ID <= first[0].ID {
		t.Errorf("since = %+v", later)
	}
}

// fetchEvents calls GET /api/events?since=id on a running agent.
func fetchEvents(t *testing.T, a *Agent, id int) []Event {
	t.Helper()
	srv := httptest.NewServer(a.Handler())
	defer srv.Close()
	resp, err := http.Get(fmt.Sprintf("%s/api/events?since=%d", srv.URL, id))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out []Event
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// agentOnRoot builds an agent the way main does: load the saved feed before use.
func agentOnRoot(root string) *Agent {
	a := &Agent{Host: &Host{Cfg: DefaultConfig(root)}, Log: slog.New(slog.NewTextHandler(os.Stderr, nil))}
	a.OpenEventLog()
	return a
}

func TestEventsSurviveRestart(t *testing.T) {
	root := t.TempDir()
	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	first := agentOnRoot(root)
	first.watch.note(t0, "restart", "first")
	first.watch.noteAction(t0, "Pat", "Pat stopped the server")

	second := agentOnRoot(root) // a new agent on the same root, as after a deploy
	got := fetchEvents(t, second, 0)
	if len(got) != 2 || got[0].Text != "first" || got[1].Kind != "action" || got[1].Actor != "Pat" {
		t.Fatalf("after restart events = %+v", got)
	}
	if _, err := os.Stat(filepath.Join(root, "events.jsonl")); err != nil {
		t.Fatalf("event file missing: %v", err)
	}
}

func TestIDsContinueAfterRestart(t *testing.T) {
	root := t.TempDir()
	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	first := agentOnRoot(root)
	first.watch.note(t0, "restart", "one")
	first.watch.note(t0, "restart", "two")
	first.watch.note(t0, "restart", "three")

	second := agentOnRoot(root)
	second.watch.note(t0, "restart", "four")
	// A poller that saw ID 3 before the restart must get only the new event, with ID 4.
	if got := fetchEvents(t, second, 3); len(got) != 1 || got[0].ID != 4 || got[0].Text != "four" {
		t.Fatalf("since(3) after restart = %+v, want only ID 4", got)
	}
	if all := fetchEvents(t, second, 0); len(all) != 4 || all[0].ID != 1 {
		t.Fatalf("all events = %+v", all)
	}
}

func TestEventFileTrimmedPastLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), eventLogName)
	var w watch
	w.open(path, nil)
	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	for i := 0; i < logTrimAt; i++ {
		w.note(t0, "restart", "x")
	}
	if events, lines, _ := readEventFile(path); lines != logTrimAt || len(events) != logTrimAt {
		t.Fatalf("before trim: %d lines, want %d", lines, logTrimAt)
	}
	w.note(t0, "restart", "newest")
	events, lines, err := readEventFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if lines != logKeep || len(events) != logKeep {
		t.Fatalf("after trim: %d lines, want %d", lines, logKeep)
	}
	if last := events[len(events)-1]; last.ID != logTrimAt+1 || last.Text != "newest" {
		t.Errorf("newest kept event = %+v", last)
	}
	if first, want := events[0].ID, logTrimAt+1-logKeep+1; first != want {
		t.Errorf("oldest kept ID = %d, want %d", first, want)
	}
	// IDs keep counting after a trim, and the next append goes to the trimmed file.
	w.note(t0, "restart", "after")
	if got := w.since(logTrimAt); len(got) != 2 || got[1].ID != logTrimAt+2 {
		t.Errorf("since after trim = %+v", got)
	}
	if _, lines, _ := readEventFile(path); lines != logKeep+1 {
		t.Errorf("lines after one more append = %d, want %d", lines, logKeep+1)
	}
}

func TestBareWatchWithoutFileStillWorks(t *testing.T) {
	var w watch
	t0 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	w.note(t0, "restart", "memory only")
	w.noteAction(t0, "Pat", "Pat did a thing")
	if got := w.since(0); len(got) != 2 || got[0].ID != 1 || got[1].ID != 2 {
		t.Fatalf("bare watch events = %+v", got)
	}
}

func TestEventWriteErrorDoesNotFailOperation(t *testing.T) {
	// The parent directory does not exist, so every append fails. The event must stay in memory.
	var w watch
	w.open(filepath.Join(t.TempDir(), "missing", eventLogName), nil)
	w.note(time.Now(), "restart", "still recorded")
	if got := w.since(0); len(got) != 1 {
		t.Fatalf("event lost on write error: %+v", got)
	}
}
