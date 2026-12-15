package host

import (
	"context"
	"strconv"
	"sync"
	"time"
)

// Event is something the PC app should tell people about.
type Event struct {
	ID    int       `json:"id"`
	At    time.Time `json:"at"`
	Kind  string    `json:"kind"` // stopped, restart-loop, joined, left, disk-low, action
	Actor string    `json:"actor,omitempty"`
	Text  string    `json:"text"`
}

const (
	maxEvents = 50
	// After the host runs an operation, container changes are expected and are not alerts.
	quietAfterOp = 3 * time.Minute
	// Restarts this many times within restartWindow is a restart loop.
	restartLoopCount  = 3
	restartWindow     = 10 * time.Minute
	restartLoopRepeat = 30 * time.Minute
	// Free space below diskLowBytes is an alert, repeated at most every diskLowRepeat.
	diskLowBytes  = 5e9
	diskLowRepeat = 6 * time.Hour
)

// watch tracks container state and restarts between metric samples, and turns
// unexpected changes into events. It is used only by the agent's metrics loop.
type watch struct {
	mu            sync.Mutex
	events        []Event
	nextID        int
	lastContainer string
	lastRestarts  int
	restartTimes  []time.Time
	quietUntil    time.Time
	lastLoopAlert time.Time
	players       map[string]bool // who was online at the last sample, while running
	lastDiskAlert time.Time
}

// noteOp marks the time an operation finished, so the container changes it caused are not alerts.
func (w *watch) noteOp(at time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.quietUntil = at.Add(quietAfterOp)
}

// observe records one sample and returns any new events.
func (w *watch) observe(m Metrics) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lastContainer == "running" && m.Container != "running" && m.At.After(w.quietUntil) {
		w.add(m.At, "stopped", "The Minecraft server stopped unexpectedly.")
	}
	if m.Restarts > w.lastRestarts && w.lastRestarts > 0 {
		for i := w.lastRestarts; i < m.Restarts; i++ {
			w.restartTimes = append(w.restartTimes, m.At)
		}
	}
	w.lastRestarts = m.Restarts
	var recent []time.Time
	for _, t := range w.restartTimes {
		if m.At.Sub(t) <= restartWindow {
			recent = append(recent, t)
		}
	}
	w.restartTimes = recent
	if len(recent) >= restartLoopCount && m.At.Sub(w.lastLoopAlert) > restartLoopRepeat {
		w.lastLoopAlert = m.At
		w.add(m.At, "restart-loop", "The Minecraft server keeps restarting: "+strconv.Itoa(len(recent))+" restarts in the last 10 minutes. Check the console.")
	}
	w.observePlayers(m)
	if m.DiskTotalBytes > 0 && m.DiskFreeBytes < diskLowBytes && m.At.Sub(w.lastDiskAlert) > diskLowRepeat {
		w.lastDiskAlert = m.At
		w.add(m.At, "disk-low", "The server's disk is nearly full: "+humanGB(m.DiskFreeBytes)+" free.")
	}
	w.lastContainer = m.Container
}

// observePlayers announces joins and leaves. The first sample after the server
// starts only sets the baseline, so players already online are not announced.
func (w *watch) observePlayers(m Metrics) {
	if m.Container != "running" || m.Players == nil {
		w.players = nil
		return
	}
	now := map[string]bool{}
	for _, p := range m.Players {
		now[p] = true
	}
	if w.players != nil {
		for _, p := range m.Players {
			if !w.players[p] {
				w.add(m.At, "joined", p+" joined the server.")
			}
		}
		for p := range w.players {
			if !now[p] {
				w.add(m.At, "left", p+" left the server.")
			}
		}
	}
	w.players = now
}

func humanGB(b int64) string {
	return strconv.FormatFloat(float64(b)/1e9, 'f', 1, 64) + " GB"
}

// note records an event from outside the sample loop, such as a scheduled restart.
func (w *watch) note(at time.Time, kind, text string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.add(at, kind, text)
}

// noteAction records a write a PC asked for. text starts with the actor's name.
func (w *watch) noteAction(at time.Time, actor, text string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.push(Event{At: at, Kind: "action", Actor: actor, Text: text})
}

func (w *watch) add(at time.Time, kind, text string) {
	w.push(Event{At: at, Kind: kind, Text: text})
}

func (w *watch) push(e Event) {
	w.nextID++
	e.ID = w.nextID
	w.events = append(w.events, e)
	if len(w.events) > maxEvents {
		w.events = w.events[len(w.events)-maxEvents:]
	}
}

// since returns the events with an ID above id.
func (w *watch) since(id int) []Event {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := []Event{}
	for _, e := range w.events {
		if e.ID > id {
			out = append(out, e)
		}
	}
	return out
}

// MetricsLoop samples the server every interval, keeps the latest sample for
// GET /api/metrics, and records events. It runs until ctx is done.
func (a *Agent) MetricsLoop(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		m := a.Host.CollectMetrics(ctx)
		a.mu.Lock()
		a.metrics = m
		a.mu.Unlock()
		a.watch.observe(m)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
