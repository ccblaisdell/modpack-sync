package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// fakeServer answers GET /api/packs with an empty list while up, and with 503 while down.
type fakeServer struct {
	*httptest.Server
	up   atomic.Bool
	hits atomic.Int32
}

func newFake(up bool) *fakeServer {
	f := &fakeServer{}
	f.up.Store(up)
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		if !f.up.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == "/api/packs" {
			w.Write([]byte("[]"))
			return
		}
		http.NotFound(w, r)
	}))
	return f
}

// clock is a fake time source for a Pool.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newTestPool(servers ...string) (*Pool, *clock) {
	ck := &clock{t: time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)}
	p := NewPool(servers, "tok")
	p.Now = ck.now
	return p, ck
}

func TestPoolPicksPrimaryWhenUp(t *testing.T) {
	primary, backup := newFake(true), newFake(true)
	defer primary.Close()
	defer backup.Close()
	p, _ := newTestPool(primary.URL, backup.URL)

	if _, err := p.ListPacks(context.Background()); err != nil {
		t.Fatal(err)
	}
	if url, fallback := p.Active(); url != primary.URL || fallback {
		t.Errorf("active = %q fallback=%v, want the primary", url, fallback)
	}
	if backup.hits.Load() != 0 {
		t.Errorf("backup was used or probed %d times while the primary was up", backup.hits.Load())
	}
}

func TestPoolFallsBackWhenPrimaryDown(t *testing.T) {
	primary := newFake(false) // answers 503
	backup := newFake(true)
	defer primary.Close()
	defer backup.Close()
	p, _ := newTestPool(primary.URL, backup.URL)

	if _, err := p.ListPacks(context.Background()); err != nil {
		t.Fatal(err)
	}
	if url, fallback := p.Active(); url != backup.URL || !fallback {
		t.Errorf("active = %q fallback=%v, want the backup", url, fallback)
	}
}

func TestPoolNoServerAnswers(t *testing.T) {
	primary, backup := newFake(false), newFake(false)
	defer primary.Close()
	defer backup.Close()
	p, _ := newTestPool(primary.URL, backup.URL)

	if _, err := p.ListPacks(context.Background()); err == nil {
		t.Fatal("ListPacks succeeded with no server up")
	}
	if url, fallback := p.Active(); url != primary.URL || fallback {
		t.Errorf("active = %q fallback=%v, want the primary", url, fallback)
	}
}

func TestPoolSwitchesBackAfterRecheck(t *testing.T) {
	primary := newFake(false)
	backup := newFake(true)
	defer primary.Close()
	defer backup.Close()
	p, ck := newTestPool(primary.URL, backup.URL)
	ctx := context.Background()

	if _, err := p.ListPacks(ctx); err != nil {
		t.Fatal(err)
	}
	if _, fallback := p.Active(); !fallback {
		t.Fatal("not on the backup while the primary is down")
	}

	// The primary comes back, but the pool waits out the re-check interval.
	primary.up.Store(true)
	ck.t = ck.t.Add(DefaultRecheckEvery - time.Second)
	before := primary.hits.Load()
	if _, err := p.ListPacks(ctx); err != nil {
		t.Fatal(err)
	}
	if _, fallback := p.Active(); !fallback {
		t.Error("switched back before the re-check interval")
	}
	if primary.hits.Load() != before {
		t.Error("primary was probed before the re-check interval")
	}

	// At the interval the primary is probed and used again.
	ck.t = ck.t.Add(time.Second)
	if _, err := p.ListPacks(ctx); err != nil {
		t.Fatal(err)
	}
	if url, fallback := p.Active(); url != primary.URL || fallback {
		t.Errorf("active = %q fallback=%v, want the primary after the re-check", url, fallback)
	}
}

func TestPoolStaysOnBackupWhenPrimaryStillDownAtRecheck(t *testing.T) {
	primary := newFake(false)
	backup := newFake(true)
	defer primary.Close()
	defer backup.Close()
	p, ck := newTestPool(primary.URL, backup.URL)
	ctx := context.Background()

	if _, err := p.ListPacks(ctx); err != nil {
		t.Fatal(err)
	}
	ck.t = ck.t.Add(DefaultRecheckEvery)
	if _, err := p.ListPacks(ctx); err != nil {
		t.Fatal(err)
	}
	if _, fallback := p.Active(); !fallback {
		t.Error("left the backup while the primary was still down")
	}
}

func TestPoolReprobesAfterFailure(t *testing.T) {
	primary := newFake(true)
	backup := newFake(true)
	defer backup.Close()
	p, _ := newTestPool(primary.URL, backup.URL)
	ctx := context.Background()

	if _, err := p.ListPacks(ctx); err != nil {
		t.Fatal(err)
	}
	if url, _ := p.Active(); url != primary.URL {
		t.Fatalf("active = %q, want the primary", url)
	}

	// The primary goes away mid-use. The failed call re-probes and retries on the backup.
	primary.Close()
	if _, err := p.ListPacks(ctx); err != nil {
		t.Fatalf("call after the primary vanished: %v", err)
	}
	if url, fallback := p.Active(); url != backup.URL || !fallback {
		t.Errorf("active = %q fallback=%v, want the backup", url, fallback)
	}
}

func TestPoolProbeTimeoutCountsAsDown(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
		w.Write([]byte("[]"))
	}))
	defer slow.Close()
	backup := newFake(true)
	defer backup.Close()
	p, _ := newTestPool(slow.URL, backup.URL)
	p.ProbeTimeout = 50 * time.Millisecond

	if _, err := p.ListPacks(context.Background()); err != nil {
		t.Fatal(err)
	}
	if url, fallback := p.Active(); url != backup.URL || !fallback {
		t.Errorf("active = %q fallback=%v, want the backup when the primary is too slow", url, fallback)
	}
}

func TestPoolErrorStatusDoesNotFailOver(t *testing.T) {
	primary := newFake(true)
	backup := newFake(true)
	defer primary.Close()
	defer backup.Close()
	p, _ := newTestPool(primary.URL, backup.URL)

	// The primary answers, but has no such pack: that is an answer, not an outage.
	_, err := p.LatestManifest(context.Background(), "missing")
	if err == nil {
		t.Fatal("expected a 404 error")
	}
	if _, ok := err.(*Error); !ok {
		t.Fatalf("error = %T %v, want *Error", err, err)
	}
	if url, fallback := p.Active(); url != primary.URL || fallback {
		t.Errorf("active = %q fallback=%v, want the primary", url, fallback)
	}
}
