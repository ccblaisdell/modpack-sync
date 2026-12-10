package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestPoolSharingCallsFallBack checks that the PC and request calls go through
// the Pool, so they reach the backup server when the primary is down.
func TestPoolSharingCallsFallBack(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()

	var puts, patches int
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/packs", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("[]"))
	})
	mux.HandleFunc("PUT /api/pcs/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		puts++
		w.Write([]byte("{}"))
	})
	mux.HandleFunc("GET /api/pcs", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"pc_id":"pcaaaa01","pc_name":"Example Desk","last_seen":"2026-12-07T09:00:00Z","app_version":"0.3.0","instances":[]}]`))
	})
	mux.HandleFunc("POST /api/requests", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"id":"0123456789abcdef","pc_id":"pcaaaa01","instance":"curseforge/Skyblock","status":"pending"}`))
	})
	mux.HandleFunc("GET /api/requests", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("pc_id") != "pcaaaa01" {
			t.Errorf("pc_id filter = %q", r.URL.Query().Get("pc_id"))
		}
		w.Write([]byte("[]"))
	})
	mux.HandleFunc("PATCH /api/requests/{id}", func(w http.ResponseWriter, r *http.Request) {
		var body RequestPatch
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Status != RequestDone || body.PackID != "k3x9q2" || body.Version != 2 {
			t.Errorf("patch body = %+v, err %v", body, err)
		}
		patches++
		w.Write([]byte(`{"id":"0123456789abcdef","status":"done"}`))
	})
	live := httptest.NewServer(mux)
	t.Cleanup(live.Close)

	p := NewPool([]string{deadURL, live.URL}, "tok")
	p.ProbeTimeout = time.Second
	ctx := context.Background()

	if _, err := p.PutPC(ctx, "pcaaaa01", PCInventory{PCName: "Example Desk", Instances: []PCInstance{}}); err != nil {
		t.Fatalf("PutPC: %v", err)
	}
	pcs, err := p.ListPCs(ctx)
	if err != nil || len(pcs) != 1 || pcs[0].PCName != "Example Desk" {
		t.Fatalf("ListPCs = %+v, %v", pcs, err)
	}
	if _, err := p.CreateRequest(ctx, NewShareRequest{PCID: "pcaaaa01", Instance: "curseforge/Skyblock", Note: "x", RequestedBy: "Example Laptop"}); err != nil {
		t.Fatalf("CreateRequest: %v", err)
	}
	if reqs, err := p.ListRequests(ctx, "pcaaaa01"); err != nil || len(reqs) != 0 {
		t.Fatalf("ListRequests = %+v, %v", reqs, err)
	}
	if _, err := p.PatchRequest(ctx, "0123456789abcdef", RequestPatch{Status: RequestDone, PackID: "k3x9q2", Version: 2}); err != nil {
		t.Fatalf("PatchRequest: %v", err)
	}
	if puts != 1 || patches != 1 {
		t.Errorf("puts = %d, patches = %d", puts, patches)
	}
	if url, fallback := p.Active(); url != live.URL || !fallback {
		t.Errorf("active = %s fallback %v, want the backup", url, fallback)
	}
}
