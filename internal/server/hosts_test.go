package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func putHost(t *testing.T, e *env, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	return e.do(http.MethodPut, "/api/hosts/"+id, testToken, []byte(body))
}

func TestHostReportRoundTrip(t *testing.T) {
	e := newEnv(t, 0)
	body := `{"name":"Minecraft (MBP)","url":"http://100.109.253.87:8766","state":"running","pack_id":"xgcqe8qo","version":2,"pack_name":"new dificulty"}`
	if rec := putHost(t, e, "mbp2015", body); rec.Code != http.StatusOK {
		t.Fatalf("PUT: status %d: %s", rec.Code, rec.Body)
	}
	rec := e.do(http.MethodGet, "/api/hosts", "", nil)
	var list []HostRecord
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].HostID != "mbp2015" || list[0].PackID != "xgcqe8qo" || list[0].Version != 2 {
		t.Fatalf("list = %+v", list)
	}
	if list[0].LastSeen.IsZero() {
		t.Error("last_seen not set")
	}
}

func TestHostReportRejects(t *testing.T) {
	e := newEnv(t, 0)
	cases := map[string]string{
		"bad url":      `{"name":"x","url":"ftp://x","state":"running"}`,
		"no name":      `{"name":"","url":"http://x"}`,
		"bad pack id":  `{"name":"x","url":"http://x","pack_id":"../etc"}`,
		"negative ver": `{"name":"x","url":"http://x","version":-1}`,
		"not json":     `{"name":`,
	}
	for what, body := range cases {
		if rec := putHost(t, e, "mbp2015", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", what, rec.Code)
		}
	}
	if rec := putHost(t, e, "Bad.ID", `{"name":"x","url":"http://x"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("bad host id: status %d, want 400", rec.Code)
	}
	if rec := e.do(http.MethodPut, "/api/hosts/mbp2015", "wrong", []byte(`{"name":"x","url":"http://x"}`)); rec.Code != http.StatusUnauthorized {
		t.Errorf("wrong token: status %d, want 401", rec.Code)
	}
}

func TestHostErrorIsTruncated(t *testing.T) {
	e := newEnv(t, 0)
	long := strings.Repeat("e", 900)
	body := `{"name":"x","url":"http://x","last_error":"` + long + `"}`
	if rec := putHost(t, e, "mbp2015", body); rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	rec := e.do(http.MethodGet, "/api/hosts", "", nil)
	var list []HostRecord
	json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list[0].LastError) != maxHostError {
		t.Errorf("last_error length %d, want %d", len(list[0].LastError), maxHostError)
	}
}
