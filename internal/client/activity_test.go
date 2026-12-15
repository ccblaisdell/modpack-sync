package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPCNameHeaderSentWhenSet(t *testing.T) {
	seen := make(chan string, 8)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Get(PCHeader) + " " + r.URL.RequestURI()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	}))
	t.Cleanup(ts.Close)
	ctx := context.Background()

	c := New(ts.URL, "")
	c.PCName = "pc-one"
	if _, err := c.ListPacks(ctx); err != nil {
		t.Fatal(err)
	}
	if got := <-seen; got != "pc-one /api/packs" {
		t.Errorf("header with name: got %q", got)
	}
	if _, err := c.ListActivity(ctx, 5); err != nil {
		t.Fatal(err)
	}
	if got := <-seen; got != "pc-one /api/activity?limit=5" {
		t.Errorf("activity request: got %q", got)
	}

	c.PCName = ""
	if _, err := c.ListPacks(ctx); err != nil {
		t.Fatal(err)
	}
	if got := <-seen; got != " /api/packs" {
		t.Errorf("header without name: got %q", got)
	}

	pool := NewPool([]string{ts.URL}, "")
	pool.SetPCName("pc-two")
	if _, err := pool.ListActivity(ctx, 0); err != nil {
		t.Fatal(err)
	}
	// The pool first probes GET /api/packs to choose a server, then makes the call.
	for _, want := range []string{"pc-two /api/packs", "pc-two /api/activity"} {
		if got := <-seen; got != want {
			t.Errorf("pool request: got %q, want %q", got, want)
		}
	}
}

func TestCleanName(t *testing.T) {
	if got := CleanName("\x01 pc\tone\x7f "); got != "pcone" {
		t.Errorf("control characters: got %q", got)
	}
	if got := CleanName(strings.Repeat("y", 100)); len([]rune(got)) != MaxNameLen {
		t.Errorf("long name: got %d characters", len([]rune(got)))
	}
	if got := CleanName("Den PC"); got != "Den PC" {
		t.Errorf("plain name: got %q", got)
	}
}
