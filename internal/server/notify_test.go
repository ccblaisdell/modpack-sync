package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type recordedRequest struct {
	Path string
	Auth string
	Body map[string]any
}

func TestHANotifierPosts(t *testing.T) {
	var mu sync.Mutex
	var reqs []recordedRequest
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		reqs = append(reqs, recordedRequest{Path: r.URL.Path, Auth: r.Header.Get("Authorization"), Body: body})
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	n := &HANotifier{BaseURL: ts.URL, Token: "sup-token", Target: "notify", Client: &http.Client{Timeout: time.Second}}
	err := n.Published(context.Background(), PackSummary{
		PackID: "k3x9q2", Name: "Skyblock Adventure", LatestVersion: 7, Note: "added Create",
	})
	if err != nil {
		t.Fatalf("Published: %v", err)
	}

	if len(reqs) != 2 {
		t.Fatalf("got %d requests, want 2", len(reqs))
	}
	if reqs[0].Path != "/core/api/services/notify/notify" {
		t.Errorf("notify path = %q", reqs[0].Path)
	}
	if reqs[0].Auth != "Bearer sup-token" {
		t.Errorf("auth header = %q", reqs[0].Auth)
	}
	if reqs[0].Body["message"] != "Skyblock Adventure v7: added Create" {
		t.Errorf("message = %v", reqs[0].Body["message"])
	}
	if reqs[1].Path != "/core/api/events/packshare_published" {
		t.Errorf("event path = %q", reqs[1].Path)
	}
	if reqs[1].Body["pack_id"] != "k3x9q2" {
		t.Errorf("event body = %v", reqs[1].Body)
	}
}

func TestHANotifierNoTokenIsNoop(t *testing.T) {
	hit := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = true
	}))
	defer ts.Close()

	n := &HANotifier{BaseURL: ts.URL, Target: "notify", Client: &http.Client{Timeout: time.Second}}
	if err := n.Published(context.Background(), PackSummary{}); err != nil {
		t.Fatalf("Published: %v", err)
	}
	if hit {
		t.Fatal("made a request without a Supervisor token")
	}
}

func TestHANotifierReportsErrors(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer ts.Close()

	n := &HANotifier{BaseURL: ts.URL, Token: "t", Target: "notify", Client: &http.Client{Timeout: time.Second}}
	err := n.Published(context.Background(), PackSummary{Name: "x"})
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("Published error = %v, want HTTP 500", err)
	}
}

func TestHANotifierUnsharedEvent(t *testing.T) {
	var reqs []recordedRequest
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		reqs = append(reqs, recordedRequest{Path: r.URL.Path, Auth: r.Header.Get("Authorization"), Body: body})
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	n := &HANotifier{BaseURL: ts.URL, Token: "sup-token", Client: &http.Client{Timeout: time.Second}}
	if err := n.Unshared(context.Background(), UnsharedPack{PackID: "k3x9q2", Name: "Skyblock Adventure"}); err != nil {
		t.Fatalf("Unshared: %v", err)
	}
	if len(reqs) != 1 || reqs[0].Path != "/core/api/events/packshare_unshared" {
		t.Fatalf("requests = %+v, want one packshare_unshared event", reqs)
	}
	if reqs[0].Body["pack_id"] != "k3x9q2" || reqs[0].Body["name"] != "Skyblock Adventure" {
		t.Errorf("event body = %v", reqs[0].Body)
	}
}
