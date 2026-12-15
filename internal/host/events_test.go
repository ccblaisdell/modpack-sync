package host

import (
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
