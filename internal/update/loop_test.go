package update

import (
	"testing"
	"time"
)

var t0 = time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)

// tickMinutes feeds the schedule a tick every minute from from to to (inclusive) and
// reports whether any tick was due.
func tickMinutes(s *schedule, from, to time.Time) bool {
	any := false
	for at := from; !at.After(to); at = at.Add(time.Minute) {
		if s.due(at) {
			any = true
		}
	}
	return any
}

func TestFirstCheckThenInterval(t *testing.T) {
	s := newSchedule(t0, 2*time.Minute, time.Hour)
	if tickMinutes(s, t0.Add(time.Minute), t0.Add(time.Minute)) {
		t.Error("due before the first delay")
	}
	if !s.due(t0.Add(2 * time.Minute)) {
		t.Error("not due at the first delay")
	}
	s.checked(t0.Add(2*time.Minute), true) // next at t0+62m
	if tickMinutes(s, t0.Add(3*time.Minute), t0.Add(61*time.Minute)) {
		t.Error("due before the interval")
	}
	if !s.due(t0.Add(62 * time.Minute)) {
		t.Error("not due after the interval")
	}
}

func TestFailedCheckRetriesAfterTenMinutes(t *testing.T) {
	early := newSchedule(t0, 0, time.Hour)
	early.checked(t0, false)
	if tickMinutes(early, t0.Add(time.Minute), t0.Add(9*time.Minute)) {
		t.Error("retried before retryAfter")
	}
	s := newSchedule(t0, 0, time.Hour)
	s.checked(t0, false)
	if !tickMinutes(s, t0.Add(time.Minute), t0.Add(10*time.Minute)) {
		t.Error("not retried at retryAfter")
	}
}

func TestSleepDetection(t *testing.T) {
	if slept(t0, t0.Add(time.Minute)) {
		t.Error("a normal tick counted as sleep")
	}
	if slept(t0, t0.Add(3*time.Minute)) {
		t.Error("a gap equal to wakeGap counted as sleep")
	}
	if !slept(t0, t0.Add(20*time.Minute)) {
		t.Error("a 20 minute gap not detected")
	}
}

func TestWakeSchedulesCheckTwoMinutesLater(t *testing.T) {
	s := newSchedule(t0, 0, time.Hour)
	s.checked(t0, true) // next check at t0+1h
	// Ticks run until t0+5m, then the machine sleeps until t0+3h.
	if tickMinutes(s, t0.Add(time.Minute), t0.Add(5*time.Minute)) {
		t.Fatal("unexpected check before sleep")
	}
	wake := t0.Add(3 * time.Hour)
	if s.due(wake) {
		t.Error("due at the wake tick itself; should wait wakeDelay")
	}
	if s.due(wake.Add(time.Minute)) {
		t.Error("due a minute after wake; should wait wakeDelay")
	}
	if !s.due(wake.Add(2 * time.Minute)) {
		t.Error("not due wakeDelay after wake")
	}
}

func TestWakeCheckReplacesOverdueSchedule(t *testing.T) {
	s := newSchedule(t0, 0, time.Hour)
	s.checked(t0, true) // next at t0+1h, but the machine sleeps across it
	s.due(t0.Add(time.Minute))
	wake := t0.Add(5 * time.Hour)
	if s.due(wake) {
		t.Error("overdue check ran at wake instead of wakeDelay later")
	}
	if !s.due(wake.Add(2 * time.Minute)) {
		t.Error("not due wakeDelay after wake")
	}
}

func TestWakeCheckNeverSoonerThanRetryAfterLastAttempt(t *testing.T) {
	s := newSchedule(t0, 0, time.Hour)
	s.checked(t0, false) // failed at t0; next at t0+10m
	s.due(t0.Add(time.Minute))
	// Sleep from t0+1m to t0+5m30s: wakeDelay after wake would be t0+7m30s,
	// but the floor is retryAfter after the failed attempt, t0+10m.
	if s.due(t0.Add(5*time.Minute + 30*time.Second)) {
		t.Error("woke into a check sooner than retryAfter after the last attempt")
	}
	if !tickMinutes(s, t0.Add(6*time.Minute), t0.Add(10*time.Minute)) {
		t.Error("not due at the retry floor")
	}
}

func TestWakeCheckTiming(t *testing.T) {
	at := wakeCheckAt(t0.Add(time.Hour), t0.Add(time.Hour-4*time.Minute))
	if want := t0.Add(time.Hour + 6*time.Minute); !at.Equal(want) {
		t.Errorf("recent failed attempt: wakeCheckAt = %v, want %v", at, want)
	}
	at = wakeCheckAt(t0.Add(time.Hour), t0)
	if want := t0.Add(time.Hour + 2*time.Minute); !at.Equal(want) {
		t.Errorf("old attempt: wakeCheckAt = %v, want %v", at, want)
	}
}

func TestNothingDueBeforeSchedule(t *testing.T) {
	if isDue(t0, t0.Add(time.Second)) {
		t.Error("due before next")
	}
	if !isDue(t0, t0) {
		t.Error("not due at next")
	}
}

func TestNextCheck(t *testing.T) {
	if got := nextCheck(t0, time.Hour, true); !got.Equal(t0.Add(time.Hour)) {
		t.Errorf("after success: %v", got)
	}
	if got := nextCheck(t0, time.Hour, false); !got.Equal(t0.Add(10 * time.Minute)) {
		t.Errorf("after failure: %v", got)
	}
}
