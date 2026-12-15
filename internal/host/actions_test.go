package host

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const actorPC = "Kitchen PC"

// sendWithActor is call with the PC header set, when actor is not empty.
func sendWithActor(t *testing.T, srv *httptest.Server, method, path, actor string, body any) *http.Response {
	t.Helper()
	var buf bytes.Buffer
	json.NewEncoder(&buf).Encode(body)
	req, _ := http.NewRequest(method, srv.URL+path, &buf)
	req.Header.Set("Authorization", "Bearer "+agentToken)
	if actor != "" {
		req.Header.Set(actorHeader, actor)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// actionEvents returns the "action" events in the host's feed, as the API serves them.
func actionEvents(t *testing.T, srv *httptest.Server) []Event {
	t.Helper()
	var evs []Event
	resp := call(t, srv, http.MethodGet, "/api/events?since=0", "", nil)
	if err := json.NewDecoder(resp.Body).Decode(&evs); err != nil {
		t.Fatal(err)
	}
	var out []Event
	for _, e := range evs {
		if e.Kind == "action" {
			out = append(out, e)
		}
	}
	return out
}

func TestActionRecordsActorFromHeader(t *testing.T) {
	a, _, srv, _ := newAgentEnv(t, &fakeRunner{})
	if resp := sendWithActor(t, srv, http.MethodPost, "/api/sync", actorPC, map[string]any{"pack_id": "xgcqe8qo"}); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("sync: %d", resp.StatusCode)
	}
	a.Wait()
	acts := actionEvents(t, srv)
	if len(acts) != 1 {
		t.Fatalf("action events = %+v, want 1", acts)
	}
	if acts[0].Actor != actorPC || acts[0].Text != actorPC+" ran test pack v1 on the server" {
		t.Errorf("event = %+v", acts[0])
	}
}

func TestActionWithoutHeaderIsSomeone(t *testing.T) {
	a, _, srv, _ := newAgentEnv(t, &fakeRunner{})
	if resp := sendWithActor(t, srv, http.MethodPost, "/api/sync", "", map[string]any{"pack_id": "xgcqe8qo"}); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("sync: %d", resp.StatusCode)
	}
	a.Wait()
	acts := actionEvents(t, srv)
	if len(acts) != 1 || acts[0].Actor != "someone" || !strings.HasPrefix(acts[0].Text, "someone ran ") {
		t.Errorf("action events = %+v", acts)
	}
}

func TestActorIsCleaned(t *testing.T) {
	cases := map[string]string{
		"  Kitchen PC  ":        "Kitchen PC",
		"Kitchen\x07 PC":        "Kitchen PC",
		"\x01\x02":              "someone",
		"":                      "someone",
		strings.Repeat("a", 70): strings.Repeat("a", 60),
	}
	for in, want := range cases {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.Header.Set(actorHeader, in)
		if got := requestActor(r); got != want {
			t.Errorf("requestActor(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestActorWithTabOverHTTPIsSanitized(t *testing.T) {
	a, _, srv, _ := newAgentEnv(t, &fakeRunner{})
	if resp := sendWithActor(t, srv, http.MethodPost, "/api/sync", "Den\tPC", map[string]any{"pack_id": "xgcqe8qo"}); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("sync: %d", resp.StatusCode)
	}
	a.Wait()
	acts := actionEvents(t, srv)
	if len(acts) != 1 || acts[0].Actor != "DenPC" {
		t.Errorf("action events = %+v, want actor DenPC", acts)
	}
}

func TestFailedActionRecordsError(t *testing.T) {
	a, src, srv, _ := newAgentEnv(t, &fakeRunner{})
	src.manifests[2] = pack(2, map[string][]byte{"mods/x.jar": []byte("x")}, "1.21.1") // blob missing
	sendWithActor(t, srv, http.MethodPost, "/api/sync", actorPC, map[string]any{"pack_id": "xgcqe8qo", "version": 2})
	a.Wait()
	acts := actionEvents(t, srv)
	if len(acts) != 1 {
		t.Fatalf("action events = %+v, want 1", acts)
	}
	if !strings.HasPrefix(acts[0].Text, actorPC+" ran xgcqe8qo on the server (failed: ") || !strings.HasSuffix(acts[0].Text, ")") {
		t.Errorf("failed text = %q", acts[0].Text)
	}
}

// Synchronous writes record their wording too. With no server or pack in place,
// the ones that need one fail, which shows the failure form as well.
func TestSynchronousActionsRecordWording(t *testing.T) {
	_, _, srv, _ := newAgentEnv(t, &fakeRunner{})
	sendWithActor(t, srv, http.MethodPut, "/api/schedule", actorPC, map[string]any{"enabled": true, "at": "03:30"})
	sendWithActor(t, srv, http.MethodPut, "/api/schedule", actorPC, map[string]any{"enabled": false})
	sendWithActor(t, srv, http.MethodPost, "/api/access", actorPC, map[string]any{"action": "ban", "name": "example_player"})
	sendWithActor(t, srv, http.MethodPost, "/api/mods/exclude", actorPC, map[string]any{"path": "mods/a.jar", "excluded": true})

	acts := actionEvents(t, srv)
	expect := []string{
		actorPC + " turned the daily restart on at 03:30",
		actorPC + " turned the daily restart off",
		actorPC + " banned example_player (failed: ",
		actorPC + " excluded a.jar from the server (failed: ",
	}
	if len(acts) != len(expect) {
		t.Fatalf("got %d action events, want %d: %+v", len(acts), len(expect), acts)
	}
	for i, want := range expect {
		if !strings.HasPrefix(acts[i].Text, want) {
			t.Errorf("event %d = %q, want prefix %q", i, acts[i].Text, want)
		}
	}
}

func TestRejectedRequestsRecordNothing(t *testing.T) {
	_, _, srv, _ := newAgentEnv(t, &fakeRunner{})
	sendWithActor(t, srv, http.MethodPost, "/api/sync", actorPC, map[string]any{"pack_id": "../x"})
	sendWithActor(t, srv, http.MethodPut, "/api/follow", actorPC, map[string]any{"follow": true}) // no pack yet
	if acts := actionEvents(t, srv); len(acts) != 0 {
		t.Errorf("rejected requests recorded %+v", acts)
	}
}
