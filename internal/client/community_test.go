package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeCommunity implements the community part of the server API in memory, so
// the client can be tested without internal/server.
type fakeCommunity struct {
	mu       sync.Mutex
	desc     Description
	comments []Comment
	nextID   int64
	lastAuth string
	lastPC   string
	lastBody string
	// down answers 503 to everything, as a replica or an unreachable server would.
	down bool
}

func newFakeCommunity(t *testing.T) (*fakeCommunity, *httptest.Server) {
	t.Helper()
	f := &fakeCommunity{nextID: 1}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeCommunity) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastAuth = r.Header.Get("Authorization")
	f.lastPC = r.Header.Get(PCHeader)
	if f.down {
		writeErr(w, http.StatusServiceUnavailable, "down")
		return
	}
	if r.URL.Path == "/api/packs" {
		w.Write([]byte("[]"))
		return
	}
	body, _ := io.ReadAll(r.Body)
	f.lastBody = string(body)

	if r.URL.Path == "/api/packs/missing/community" {
		writeErr(w, http.StatusNotFound, "no such pack")
		return
	}
	const prefix = "/api/packs/abc/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		http.NotFound(w, r)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, prefix)
	switch {
	case r.Method == http.MethodGet && rest == "community":
		json.NewEncoder(w).Encode(map[string]any{"description": f.desc, "comments": f.comments})
	case r.Method == http.MethodPut && rest == "description":
		var in struct{ Text, Author string }
		json.Unmarshal(body, &in)
		f.desc = Description{Text: in.Text, By: in.Author, At: ptrTime(time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC))}
		if in.Text == "" {
			f.desc = Description{}
		}
		json.NewEncoder(w).Encode(f.desc)
	case r.Method == http.MethodPost && rest == "comments":
		var in struct{ Text, Author string }
		json.Unmarshal(body, &in)
		c := Comment{ID: f.nextID, Author: in.Author, Text: in.Text, At: time.Date(2026, 12, 14, 11, 0, 0, 0, time.UTC)}
		f.nextID++
		f.comments = append(f.comments, c)
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(c)
	case r.Method == http.MethodDelete && strings.HasPrefix(rest, "comments/"):
		want := strings.TrimPrefix(rest, "comments/")
		kept := f.comments[:0]
		found := false
		for _, c := range f.comments {
			if strconv.FormatInt(c.ID, 10) == want {
				found = true
				continue
			}
			kept = append(kept, c)
		}
		if !found {
			writeErr(w, http.StatusNotFound, "no such comment")
			return
		}
		f.comments = kept
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && rest == "changelog":
		json.NewEncoder(w).Encode([]ChangelogEntry{{
			Version: 2, PublishedBy: "Sam", Note: "more", TotalFiles: 3,
			Added:        []ChangeItem{{Name: "Create", Version: "6.0"}},
			Removed:      []ChangeItem{},
			Updated:      []ChangeUpdate{{Name: "JEI", From: "1", To: "2"}},
			OtherChanged: 2,
		}})
	default:
		http.NotFound(w, r)
	}
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func ptrTime(t time.Time) *time.Time { return &t }

func TestCommunityRoundTrip(t *testing.T) {
	f, srv := newFakeCommunity(t)
	c := New(srv.URL, "tok")
	c.PCName = "Colby's PC"
	ctx := context.Background()

	got, err := c.Community(ctx, "abc")
	if err != nil {
		t.Fatal(err)
	}
	if got.Description.Text != "" || got.Description.At != nil || len(got.Comments) != 0 {
		t.Errorf("empty pack community = %+v", got)
	}
	if f.lastAuth != "Bearer tok" || f.lastPC != "Colby's PC" {
		t.Errorf("headers auth=%q pc=%q", f.lastAuth, f.lastPC)
	}

	d, err := c.SetDescription(ctx, "abc", "A cozy pack", "Colby")
	if err != nil {
		t.Fatal(err)
	}
	if d.Text != "A cozy pack" || d.By != "Colby" || d.At == nil {
		t.Errorf("SetDescription = %+v", d)
	}
	if !strings.Contains(f.lastBody, `"author":"Colby"`) || !strings.Contains(f.lastBody, `"text":"A cozy pack"`) {
		t.Errorf("description body = %s", f.lastBody)
	}

	cm, err := c.AddComment(ctx, "abc", "nice", "Sam")
	if err != nil {
		t.Fatal(err)
	}
	if cm.ID != 1 || cm.Author != "Sam" || cm.Text != "nice" || cm.At.IsZero() {
		t.Errorf("AddComment = %+v", cm)
	}

	got, err = c.Community(ctx, "abc")
	if err != nil {
		t.Fatal(err)
	}
	if got.Description.Text != "A cozy pack" || len(got.Comments) != 1 || got.Comments[0].ID != 1 {
		t.Errorf("Community after writes = %+v", got)
	}

	if err := c.DeleteComment(ctx, "abc", 1); err != nil {
		t.Fatalf("DeleteComment: %v", err)
	}
	err = c.DeleteComment(ctx, "abc", 1)
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
		t.Errorf("deleting a missing comment: err = %v, want 404", err)
	}

	if _, err := c.SetDescription(ctx, "abc", "", "Colby"); err != nil {
		t.Fatal(err)
	}
	if got, _ := c.Community(ctx, "abc"); got.Description.Text != "" {
		t.Errorf("empty text should clear the description, got %q", got.Description.Text)
	}
}

func TestChangelogDecodes(t *testing.T) {
	_, srv := newFakeCommunity(t)
	entries, err := New(srv.URL, "").Changelog(context.Background(), "abc")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}
	e := entries[0]
	if e.Version != 2 || e.PublishedBy != "Sam" || e.TotalFiles != 3 || e.OtherChanged != 2 {
		t.Errorf("entry = %+v", e)
	}
	if len(e.Added) != 1 || e.Added[0] != (ChangeItem{Name: "Create", Version: "6.0"}) {
		t.Errorf("added = %+v", e.Added)
	}
	if len(e.Updated) != 1 || e.Updated[0] != (ChangeUpdate{Name: "JEI", From: "1", To: "2"}) {
		t.Errorf("updated = %+v", e.Updated)
	}
}

func TestCommunityErrorsCarryServerMessage(t *testing.T) {
	_, srv := newFakeCommunity(t)
	_, err := New(srv.URL, "").Community(context.Background(), "missing")
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound || apiErr.Msg != "no such pack" {
		t.Errorf("err = %v, want 404 with the server's message", err)
	}
}

func TestPoolCommunityFallsBackToReplica(t *testing.T) {
	primary, primarySrv := newFakeCommunity(t)
	primary.down = true
	_, backupSrv := newFakeCommunity(t)
	p, _ := newTestPool(primarySrv.URL, backupSrv.URL)
	ctx := context.Background()

	if _, err := p.Community(ctx, "abc"); err != nil {
		t.Fatalf("Community through pool: %v", err)
	}
	if url, fallback := p.Active(); url != backupSrv.URL || !fallback {
		t.Errorf("active = %q fallback=%v, want the backup", url, fallback)
	}
	if _, err := p.Changelog(ctx, "abc"); err != nil {
		t.Fatalf("Changelog through pool: %v", err)
	}
	if _, err := p.SetDescription(ctx, "abc", "hi", "Colby"); err != nil {
		t.Fatalf("SetDescription through pool: %v", err)
	}
	if _, err := p.AddComment(ctx, "abc", "hi", "Colby"); err != nil {
		t.Fatalf("AddComment through pool: %v", err)
	}
	if err := p.DeleteComment(ctx, "abc", 1); err != nil {
		t.Fatalf("DeleteComment through pool: %v", err)
	}
}

// TestPoolAddCommentNotRetried checks that a comment whose request got no answer
// is not sent a second time, since the first attempt may have stored it.
func TestPoolAddCommentNotRetried(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/packs" {
			w.Write([]byte("[]"))
			return
		}
		posts.Add(1)
		// Drop the connection without answering, which the pool reads as unreachable.
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("response writer cannot hijack")
			return
		}
		conn, _, err := hj.Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	defer srv.Close()
	p, _ := newTestPool(srv.URL)
	if _, err := p.AddComment(context.Background(), "abc", "hi", "Colby"); err == nil {
		t.Fatal("expected an error when the server drops the request")
	}
	if n := posts.Load(); n != 1 {
		t.Errorf("comment POST sent %d times, want 1", n)
	}
}
