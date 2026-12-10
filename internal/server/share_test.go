package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	pcA = "pcaaaa01"
	pcB = "pcbbbb02"
)

// pcReport returns an inventory body with one instance.
func pcReport(name string, instances ...PCInstance) []byte {
	rep := PCReport{PCName: name, AppVersion: "0.3.0", Instances: instances}
	b, _ := json.Marshal(rep)
	return b
}

func oneInstance(pack string) PCInstance {
	return PCInstance{Launcher: "curseforge", Name: "Skyblock", Minecraft: "1.20.1", Loader: "fabric",
		LoaderVersion: "0.16.9", PackID: pack, ModsCount: 3, Modified: time.Unix(1700000000, 0).UTC()}
}

// listPCs returns GET /api/pcs.
func listPCs(t *testing.T, e *env) []PCRecord {
	t.Helper()
	rec := e.do(http.MethodGet, "/api/pcs", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/pcs: status %d: %s", rec.Code, rec.Body)
	}
	var list []PCRecord
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	return list
}

// listRequests returns GET /api/requests with an optional query string.
func listRequests(t *testing.T, e *env, query string) []ShareRequest {
	t.Helper()
	rec := e.do(http.MethodGet, "/api/requests"+query, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/requests%s: status %d: %s", query, rec.Code, rec.Body)
	}
	var list []ShareRequest
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	return list
}

// createRequest posts a request and returns the status code and body.
func createRequest(t *testing.T, e *env, pcID, instance string) (int, ShareRequest) {
	t.Helper()
	body, _ := json.Marshal(NewShareRequest{PCID: pcID, Instance: instance, Note: "added Create", RequestedBy: "Example Laptop"})
	rec := e.do(http.MethodPost, "/api/requests", testToken, body)
	var out ShareRequest
	if rec.Code == http.StatusOK || rec.Code == http.StatusCreated {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, out
}

func TestPutPCAndList(t *testing.T) {
	e := newEnv(t, 0)
	rec := e.do(http.MethodPut, "/api/pcs/"+pcA, testToken, pcReport("Example Desk", oneInstance("k3x9q2")))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT: status %d: %s", rec.Code, rec.Body)
	}
	list := listPCs(t, e)
	if len(list) != 1 {
		t.Fatalf("pcs = %d, want 1", len(list))
	}
	pc := list[0]
	if pc.PCID != pcA || pc.PCName != "Example Desk" || pc.AppVersion != "0.3.0" {
		t.Errorf("pc = %+v", pc)
	}
	if pc.LastSeen.IsZero() {
		t.Errorf("last_seen not set")
	}
	if len(pc.Instances) != 1 || pc.Instances[0].PackID != "k3x9q2" || pc.Instances[0].ModsCount != 3 {
		t.Errorf("instances = %+v", pc.Instances)
	}
	if _, err := os.Stat(filepath.Join(e.srv.dir, "pcs", pcA+".json")); err != nil {
		t.Errorf("record not stored: %v", err)
	}
}

func TestPutPCRejects(t *testing.T) {
	e := newEnv(t, 0)
	good := pcReport("Example Desk", oneInstance(""))
	tooMany := make([]PCInstance, maxPCInstances+1)
	for i := range tooMany {
		tooMany[i] = oneInstance("")
	}
	huge := []byte(`{"pc_name":"Example Desk","app_version":"` + strings.Repeat("x", 3<<20) + `"}`)
	cases := []struct {
		name  string
		path  string
		token string
		body  []byte
		want  int
	}{
		{"no token", "/api/pcs/" + pcA, "", good, http.StatusUnauthorized},
		{"wrong token", "/api/pcs/" + pcA, "nope", good, http.StatusUnauthorized},
		{"bad pc id", "/api/pcs/BAD-ID", testToken, good, http.StatusBadRequest},
		{"short pc id", "/api/pcs/pc1", testToken, good, http.StatusBadRequest},
		{"bad json", "/api/pcs/" + pcA, testToken, []byte("{"), http.StatusBadRequest},
		{"no name", "/api/pcs/" + pcA, testToken, pcReport("  "), http.StatusBadRequest},
		{"too many instances", "/api/pcs/" + pcA, testToken, pcReport("Example Desk", tooMany...), http.StatusBadRequest},
		{"bad pack id", "/api/pcs/" + pcA, testToken, pcReport("Example Desk", PCInstance{Launcher: "curseforge", Name: "x", PackID: "NO"}), http.StatusBadRequest},
		{"no launcher", "/api/pcs/" + pcA, testToken, pcReport("Example Desk", PCInstance{Name: "x"}), http.StatusBadRequest},
		{"body over 2 MiB", "/api/pcs/" + pcA, testToken, huge, http.StatusRequestEntityTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := e.do(http.MethodPut, tc.path, tc.token, tc.body)
			if rec.Code != tc.want {
				t.Errorf("status = %d, want %d: %s", rec.Code, tc.want, rec.Body)
			}
		})
	}
	if list := listPCs(t, e); len(list) != 0 {
		t.Errorf("rejected inventories were stored: %+v", list)
	}
}

func TestPutPCAcceptsExactlyTheInstanceCap(t *testing.T) {
	e := newEnv(t, 0)
	insts := make([]PCInstance, maxPCInstances)
	for i := range insts {
		insts[i] = PCInstance{Launcher: "modrinth", Name: fmt.Sprintf("p%04d", i)}
	}
	if rec := e.do(http.MethodPut, "/api/pcs/"+pcA, testToken, pcReport("Example Desk", insts...)); rec.Code != http.StatusOK {
		t.Fatalf("status %d at the cap: %s", rec.Code, rec.Body)
	}
}

func TestPCListSortedAndRefreshed(t *testing.T) {
	e := newEnv(t, 0)
	fixed := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	e.srv.now = func() time.Time { return fixed }
	e.do(http.MethodPut, "/api/pcs/"+pcB, testToken, pcReport("Zed Box"))
	e.do(http.MethodPut, "/api/pcs/"+pcA, testToken, pcReport("Alpha Box"))
	list := listPCs(t, e)
	if len(list) != 2 || list[0].PCID != pcA || list[1].PCID != pcB {
		t.Fatalf("order = %+v", list)
	}
	if !list[0].LastSeen.Equal(fixed) {
		t.Errorf("last_seen = %v, want %v", list[0].LastSeen, fixed)
	}

	later := fixed.Add(5 * time.Minute)
	e.srv.now = func() time.Time { return later }
	e.do(http.MethodPut, "/api/pcs/"+pcA, testToken, pcReport("Alpha Box", oneInstance("")))
	list = listPCs(t, e)
	if !list[0].LastSeen.Equal(later) || len(list[0].Instances) != 1 {
		t.Errorf("refresh did not update: %+v", list[0])
	}
}

func TestCreateRequestDedupesAndLists(t *testing.T) {
	e := newEnv(t, 0)
	e.do(http.MethodPut, "/api/pcs/"+pcA, testToken, pcReport("Alpha Box", oneInstance("")))
	e.do(http.MethodPut, "/api/pcs/"+pcB, testToken, pcReport("Zed Box", oneInstance("")))

	code, first := createRequest(t, e, pcA, "curseforge/Skyblock")
	if code != http.StatusCreated || first.Status != "pending" || first.ID == "" || first.CreatedAt.IsZero() {
		t.Fatalf("create: status %d, %+v", code, first)
	}
	code, dup := createRequest(t, e, pcA, "curseforge/Skyblock")
	if code != http.StatusOK || dup.ID != first.ID {
		t.Fatalf("duplicate: status %d, id %q want %q", code, dup.ID, first.ID)
	}
	code, other := createRequest(t, e, pcA, "modrinth/Other")
	if code != http.StatusCreated || other.ID == first.ID {
		t.Fatalf("other instance: status %d, %+v", code, other)
	}
	_, onB := createRequest(t, e, pcB, "curseforge/Skyblock")

	// Once the first request is done, the same instance can be asked for again.
	e.do(http.MethodPatch, "/api/requests/"+first.ID, testToken, []byte(`{"status":"done","pack_id":"k3x9q2","version":1}`))
	if code, again := createRequest(t, e, pcA, "curseforge/Skyblock"); code != http.StatusCreated || again.ID == first.ID {
		t.Fatalf("after done: status %d, id %q", code, again.ID)
	}

	all := listRequests(t, e, "")
	if len(all) != 4 {
		t.Fatalf("all requests = %d, want 4", len(all))
	}
	mine := listRequests(t, e, "?pc_id="+pcA)
	if len(mine) != 3 {
		t.Fatalf("pc A requests = %d, want 3", len(mine))
	}
	for i := 1; i < len(mine); i++ {
		if mine[i].CreatedAt.After(mine[i-1].CreatedAt) {
			t.Errorf("not newest first at %d", i)
		}
	}
	if theirs := listRequests(t, e, "?pc_id="+pcB); len(theirs) != 1 || theirs[0].ID != onB.ID {
		t.Errorf("pc B requests = %+v", theirs)
	}
	if rec := e.do(http.MethodGet, "/api/requests?pc_id=BAD", "", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("bad pc_id filter: status %d", rec.Code)
	}
}

func TestCreateRequestRejects(t *testing.T) {
	e := newEnv(t, 0)
	e.do(http.MethodPut, "/api/pcs/"+pcA, testToken, pcReport("Alpha Box"))
	cases := []struct {
		name  string
		token string
		body  NewShareRequest
		want  int
	}{
		{"no token", "", NewShareRequest{PCID: pcA, Instance: "curseforge/x"}, http.StatusUnauthorized},
		{"bad pc id", testToken, NewShareRequest{PCID: "nope", Instance: "curseforge/x"}, http.StatusBadRequest},
		{"unknown pc", testToken, NewShareRequest{PCID: pcB, Instance: "curseforge/x"}, http.StatusNotFound},
		{"no slash", testToken, NewShareRequest{PCID: pcA, Instance: "curseforge"}, http.StatusBadRequest},
		{"empty name", testToken, NewShareRequest{PCID: pcA, Instance: "curseforge/"}, http.StatusBadRequest},
		{"long note", testToken, NewShareRequest{PCID: pcA, Instance: "curseforge/x", Note: strings.Repeat("n", maxRequestNote+1)}, http.StatusBadRequest},
		{"long requester", testToken, NewShareRequest{PCID: pcA, Instance: "curseforge/x", RequestedBy: strings.Repeat("r", maxRequestBy+1)}, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, _ := json.Marshal(tc.body)
			rec := e.do(http.MethodPost, "/api/requests", tc.token, body)
			if rec.Code != tc.want {
				t.Errorf("status = %d, want %d: %s", rec.Code, tc.want, rec.Body)
			}
		})
	}
}

func TestPatchRequest(t *testing.T) {
	e := newEnv(t, 0)
	e.do(http.MethodPut, "/api/pcs/"+pcA, testToken, pcReport("Alpha Box"))
	_, req := createRequest(t, e, pcA, "curseforge/Skyblock")

	patch := func(id, token, body string) *httptest.ResponseRecorder {
		return e.do(http.MethodPatch, "/api/requests/"+id, token, []byte(body))
	}
	if rec := patch(req.ID, "", `{"status":"publishing"}`); rec.Code != http.StatusUnauthorized {
		t.Errorf("no token: status %d", rec.Code)
	}
	if rec := patch(req.ID, testToken, `{"status":"pending"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("status pending: status %d", rec.Code)
	}
	if rec := patch(req.ID, testToken, `{"status":"done","pack_id":"NOT VALID"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("bad pack_id: status %d", rec.Code)
	}
	if rec := patch("0123456789abcdef", testToken, `{"status":"done"}`); rec.Code != http.StatusNotFound {
		t.Errorf("unknown id: status %d", rec.Code)
	}

	if rec := patch(req.ID, testToken, `{"status":"publishing"}`); rec.Code != http.StatusOK {
		t.Fatalf("publishing: status %d: %s", rec.Code, rec.Body)
	}
	rec := patch(req.ID, testToken, `{"status":"done","pack_id":"k3x9q2","version":4}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("done: status %d: %s", rec.Code, rec.Body)
	}
	got := listRequests(t, e, "?pc_id="+pcA)[0]
	if got.Status != "done" || got.PackID != "k3x9q2" || got.Version != 4 || got.Note != "added Create" || got.RequestedBy != "Example Laptop" {
		t.Errorf("stored request = %+v", got)
	}

	_, failing := createRequest(t, e, pcA, "modrinth/Other")
	if rec := patch(failing.ID, testToken, `{"status":"failed","message":"no such instance"}`); rec.Code != http.StatusOK {
		t.Fatalf("failed: status %d", rec.Code)
	}
	for _, r := range listRequests(t, e, "") {
		if r.ID == failing.ID && (r.Status != "failed" || r.Message != "no such instance") {
			t.Errorf("failed request = %+v", r)
		}
	}
}

func TestRequestsPruneAfterSevenDays(t *testing.T) {
	e := newEnv(t, 0)
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	e.srv.now = func() time.Time { return start }
	e.do(http.MethodPut, "/api/pcs/"+pcA, testToken, pcReport("Alpha Box"))
	_, old := createRequest(t, e, pcA, "curseforge/Old")

	// Eight days later, nothing from before should still be listed or stored.
	e.srv.now = func() time.Time { return start.Add(8 * 24 * time.Hour) }
	if got := listRequests(t, e, ""); len(got) != 0 {
		t.Errorf("listed an expired request: %+v", got)
	}
	_, fresh := createRequest(t, e, pcA, "curseforge/New")
	if _, err := os.Stat(e.srv.requestPath(old.ID)); !os.IsNotExist(err) {
		t.Errorf("old request file still there: %v", err)
	}
	got := listRequests(t, e, "")
	if len(got) != 1 || got[0].ID != fresh.ID {
		t.Errorf("requests after prune = %+v", got)
	}
}
