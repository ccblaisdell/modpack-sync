package host

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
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
	// The event file is <Root>/events.jsonl. It is rewritten with the newest
	// logKeep events once it passes logTrimAt lines.
	eventLogName = "events.jsonl"
	logTrimAt    = 1000
	logKeep      = 500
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
	path          string       // event file; empty means memory only
	fileLines     int          // lines in path, to know when to trim it
	log           *slog.Logger // where write errors go; nil means slog.Default
}

// open loads the event file at path and makes later events append to it. A
// missing file is an empty feed. IDs continue from the highest ID in the file,
// so a poller never sees an ID go backwards after a restart. Errors are logged.
func (w *watch) open(path string, log *slog.Logger) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.path, w.log = path, log
	events, lines, err := readEventFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		w.logError("read event file", err)
	}
	w.fileLines = lines
	for _, e := range events {
		if e.ID > w.nextID {
			w.nextID = e.ID
		}
	}
	if len(events) > maxEvents {
		events = events[len(events)-maxEvents:]
	}
	w.events = events
	if w.fileLines > logTrimAt {
		w.trim()
	}
}

// readEventFile returns the events in path, skipping lines that do not parse,
// and the number of lines read.
func readEventFile(path string) ([]Event, int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	var events []Event
	lines := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		lines++
		var e Event
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			events = append(events, e)
		}
	}
	return events, lines, sc.Err()
}

// save appends one event to the event file. Failures are logged and never
// returned, so a bad disk cannot fail the operation that recorded the event.
func (w *watch) save(e Event) {
	if w.path == "" {
		return
	}
	b, err := json.Marshal(e)
	if err != nil {
		w.logError("encode event", err)
		return
	}
	f, err := os.OpenFile(w.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		w.logError("open event file", err)
		return
	}
	_, err = f.Write(append(b, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		w.logError("append event", err)
		return
	}
	w.fileLines++
	if w.fileLines > logTrimAt {
		w.trim()
	}
}

// trim rewrites the event file with its newest logKeep events. The caller holds mu.
func (w *watch) trim() {
	events, _, err := readEventFile(w.path)
	if err != nil {
		w.logError("read event file for trim", err)
		return
	}
	if len(events) > logKeep {
		events = events[len(events)-logKeep:]
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, e := range events {
		if err := enc.Encode(e); err != nil {
			w.logError("encode event for trim", err)
			return
		}
	}
	tmp := w.path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		w.logError("write event file for trim", err)
		return
	}
	if err := os.Rename(tmp, w.path); err != nil {
		w.logError("replace event file", err)
		return
	}
	w.fileLines = len(events)
}

func (w *watch) logError(msg string, err error) {
	l := w.log
	if l == nil {
		l = slog.Default()
	}
	l.Error("host events: "+msg, "file", w.path, "err", err)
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
	w.save(e)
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

// OpenEventLog loads the event feed from <Root>/events.jsonl and keeps
// appending to it. It is safe to call more than once. main calls it before the
// background loops start, so their events continue the saved IDs.
func (a *Agent) OpenEventLog() {
	a.eventOnce.Do(func() {
		if a.Host == nil || a.Host.Cfg.Root == "" {
			return
		}
		a.watch.open(filepath.Join(a.Host.Cfg.Root, eventLogName), a.logger())
	})
}

// MetricsLoop samples the server every interval, keeps the latest sample for
// GET /api/metrics, and records events. It runs until ctx is done.
func (a *Agent) MetricsLoop(ctx context.Context, every time.Duration) {
	a.OpenEventLog()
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
