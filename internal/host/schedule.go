package host

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// Schedule restarts the server once a day at a set local time. If players are
// online, it waits for them to leave, for up to scheduleGrace after the set time.
type Schedule struct {
	Enabled bool   `json:"enabled"`
	At      string `json:"at"`       // local time, HH:MM
	LastRun string `json:"last_run"` // local date of the last restart, YYYY-MM-DD
}

const scheduleGrace = 2 * time.Hour

var clockRE = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

func (h *Host) scheduleFile() string { return filepath.Join(h.Cfg.Root, "schedule.json") }

// LoadSchedule reads the restart schedule. A missing file means no schedule.
func (h *Host) LoadSchedule() (Schedule, error) {
	var s Schedule
	b, err := os.ReadFile(h.scheduleFile())
	if errors.Is(err, fs.ErrNotExist) {
		return Schedule{At: "04:00"}, nil
	}
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(b, &s)
}

// SaveSchedule validates and writes the restart schedule.
func (h *Host) SaveSchedule(s Schedule) error {
	if !clockRE.MatchString(s.At) {
		return errors.New("the restart time must be HH:MM, for example 04:00")
	}
	prev, err := h.LoadSchedule()
	if err != nil {
		return err
	}
	s.LastRun = prev.LastRun // set only by the restart itself
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomicHost(h.scheduleFile(), append(b, '\n'))
}

// restartAction says what to do at a given moment.
type restartAction int

const (
	restartNone restartAction = iota // not time yet, or already done today
	restartWait                      // time has come, but players are online
	restartNow                       // restart now
)

// scheduleDecision is the rule behind the scheduled restart. now and the set time are local.
func scheduleDecision(s Schedule, now time.Time, playersOnline int) restartAction {
	if !s.Enabled {
		return restartNone
	}
	today := now.Format("2006-01-02")
	if s.LastRun == today {
		return restartNone
	}
	at, err := time.ParseInLocation("2006-01-02 15:04", today+" "+s.At, now.Location())
	if err != nil || now.Before(at) {
		return restartNone
	}
	if playersOnline > 0 && now.Sub(at) < scheduleGrace {
		return restartWait
	}
	return restartNow
}

// ScheduleLoop checks the schedule every interval and restarts the server when it is due.
func (a *Agent) ScheduleLoop(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		a.checkSchedule(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *Agent) checkSchedule(ctx context.Context) {
	s, err := a.Host.LoadSchedule()
	if err != nil || !s.Enabled {
		return
	}
	now := a.now().In(time.Local)
	a.mu.Lock()
	idle := a.busy == ""
	a.mu.Unlock()
	if !idle {
		return
	}
	players := 0
	if names, err := a.Host.Players(ctx); err == nil {
		players = len(names)
	}
	switch scheduleDecision(s, now, players) {
	case restartNone, restartWait:
		return
	}
	op := "scheduled restart"
	if !a.claim(op) {
		return
	}
	// Mark the day done before restarting, so a failure does not retry all day.
	if err := a.Host.markScheduleRun(now.Format("2006-01-02")); err != nil {
		a.finish(op, err)
		return
	}
	err = a.restart(ctx)
	a.watch.noteOp(a.now())
	a.finish(op, err)
	if err == nil {
		a.watch.note(a.now(), "restart", "The server restarted on its daily schedule.")
	}
}

// markScheduleRun records the day of the last scheduled restart.
func (h *Host) markScheduleRun(day string) error {
	s, err := h.LoadSchedule()
	if err != nil {
		return err
	}
	s.LastRun = day
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomicHost(h.scheduleFile(), append(b, '\n'))
}
