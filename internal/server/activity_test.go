package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

const (
	actPackID   = "act4k7"
	actPackName = "Act Pack"
	actPCID     = "pcone001"
)

// blobFor uploads content and returns its SHA-256. An upload that already exists is fine.
func blobFor(t *testing.T, e *env, content string) string {
	t.Helper()
	h := sha([]byte(content))
	rec := e.do(http.MethodPost, "/api/blobs/"+h, testToken, []byte(content))
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("upload: status %d: %s", rec.Code, rec.Body)
	}
	return h
}

// actPublish publishes a version of the activity test pack. Each jar name becomes
// a file under mods/.
func actPublish(t *testing.T, e *env, publishedBy, note string, jars ...string) {
	t.Helper()
	files := []manifest.File{}
	for _, j := range jars {
		content := "bytes of " + j
		files = append(files, manifest.File{Path: "mods/" + j, SHA256: blobFor(t, e, content), Size: int64(len(content))})
	}
	m := manifest.Manifest{
		PackID:      actPackID,
		Name:        actPackName,
		Launcher:    manifest.LauncherModrinth,
		Minecraft:   "1.20.1",
		Loader:      manifest.Loader{Type: "fabric", Version: "0.16.9"},
		Note:        note,
		PublishedBy: publishedBy,
		Files:       files,
	}
	if rec := e.do(http.MethodPost, "/api/packs/"+actPackID+"/versions", testToken, manifestJSON(t, m)); rec.Code != http.StatusCreated {
		t.Fatalf("publish: status %d: %s", rec.Code, rec.Body)
	}
}

// unshareAs unshares the activity test pack. A non-empty actor is sent as the
// X-PackShare-PC header, verbatim.
func unshareAs(t *testing.T, e *env, actor string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodDelete, "/api/packs/"+actPackID, nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	if actor != "" {
		req.Header.Set("X-PackShare-PC", actor)
	}
	rec := httptest.NewRecorder()
	e.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("unshare: status %d: %s", rec.Code, rec.Body)
	}
}

// activityList returns GET /api/activity with the given query suffix, such as "?limit=2".
func activityList(t *testing.T, e *env, query string) []Activity {
	t.Helper()
	var list []Activity
	getJSON(t, e, "/api/activity"+query, &list)
	return list
}

func countKind(list []Activity, kind string) int {
	n := 0
	for _, a := range list {
		if a.Kind == kind {
			n++
		}
	}
	return n
}

func sameNames(got, want []string) bool {
	return strings.Join(got, ",") == strings.Join(want, ",")
}

func TestActivityPublishRecordsJarChanges(t *testing.T) {
	e := newEnv(t, 0)
	actPublish(t, e, "builder-pc", "", "a.jar", "b.jar")
	actPublish(t, e, "builder-pc", "swap b for c", "a.jar", "c.jar")

	list := activityList(t, e, "")
	if len(list) != 2 {
		t.Fatalf("got %d entries, want 2: %+v", len(list), list)
	}
	v2, v1 := list[0], list[1]
	if v2.Kind != "published" || v2.Actor != "builder-pc" || v2.PackID != actPackID || v2.PackName != actPackName || v2.Version != 2 {
		t.Errorf("v2 entry = %+v", v2)
	}
	if v2.Text != "builder-pc published Act Pack v2: swap b for c" {
		t.Errorf("v2 text = %q", v2.Text)
	}
	if !sameNames(v2.Added, []string{"c.jar"}) || !sameNames(v2.Removed, []string{"b.jar"}) {
		t.Errorf("v2 added %v removed %v, want [c.jar] and [b.jar]", v2.Added, v2.Removed)
	}
	if v1.Version != 1 || v1.Text != "builder-pc published Act Pack v1" {
		t.Errorf("v1 entry = %+v", v1)
	}
	if !sameNames(v1.Added, []string{"a.jar", "b.jar"}) || len(v1.Removed) != 0 {
		t.Errorf("v1 added %v removed %v, want [a.jar b.jar] and none", v1.Added, v1.Removed)
	}
	if v2.ID <= v1.ID {
		t.Errorf("ids not increasing: v1 %d, v2 %d", v1.ID, v2.ID)
	}
}

func TestActivityUnsharedRecordsHeaderActor(t *testing.T) {
	e := newEnv(t, 0)
	actPublish(t, e, "builder-pc", "", "a.jar")
	unshareAs(t, e, "pc-one")
	actPublish(t, e, "builder-pc", "", "a.jar")
	unshareAs(t, e, "")

	list := activityList(t, e, "")
	if countKind(list, "unshared") != 2 {
		t.Fatalf("want two unshared entries: %+v", list)
	}
	if list[0].Actor != "someone" || list[0].Text != "someone unshared Act Pack" {
		t.Errorf("headerless unshare = %+v", list[0])
	}
	if list[2].Actor != "pc-one" || list[2].Text != "pc-one unshared Act Pack" || list[2].PackName != actPackName {
		t.Errorf("unshare with header = %+v", list[2])
	}
}

func TestActivityActorHeaderIsSanitized(t *testing.T) {
	cases := map[string]string{
		"\x01 pc-one\x07 ":       "pc-one",
		"pc\tone":                "pcone",
		"   ":                    "someone",
		strings.Repeat("x", 100): strings.Repeat("x", 60),
	}
	for header, want := range cases {
		e := newEnv(t, 0)
		actPublish(t, e, "builder-pc", "", "a.jar")
		unshareAs(t, e, header)
		list := activityList(t, e, "?limit=1")
		if len(list) != 1 || list[0].Actor != want {
			t.Errorf("header %q: actor %q, want %q", header, list[0].Actor, want)
		}
		for _, c := range list[0].Actor {
			if c < 0x20 || c == 0x7f {
				t.Errorf("header %q: actor %q has a control character", header, list[0].Actor)
			}
		}
	}
}

func TestActivitySyncedOnHigherInstalledVersion(t *testing.T) {
	e := newEnv(t, 0)
	actPublish(t, e, "builder-pc", "", "a.jar")
	report := func(version int) {
		t.Helper()
		inst := oneInstance(actPackID)
		inst.InstalledVersion = version
		rec := e.do(http.MethodPut, "/api/pcs/"+actPCID, testToken, pcReport("pc-one", inst))
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT pc: status %d: %s", rec.Code, rec.Body)
		}
	}

	report(1)
	list := activityList(t, e, "")
	if countKind(list, "synced") != 1 || list[0].Kind != "synced" {
		t.Fatalf("after first report: %+v", list)
	}
	if got := list[0]; got.Version != 1 || got.Text != "Act Pack v1 synced to pc-one" || got.PC != "pc-one" || got.Actor != "pc-one" {
		t.Errorf("synced entry = %+v", got)
	}

	report(1) // identical report: nothing new
	if n := len(activityList(t, e, "")); n != 2 {
		t.Errorf("repeated report added entries: %d total, want 2", n)
	}

	report(2)
	list = activityList(t, e, "")
	if countKind(list, "synced") != 2 || list[0].Version != 2 {
		t.Errorf("after upgrade: %+v", list)
	}

	report(1) // a downgrade is not a sync
	if n := countKind(activityList(t, e, ""), "synced"); n != 2 {
		t.Errorf("downgrade recorded a sync: %d", n)
	}
}

func TestActivityHostStateAndPackChanges(t *testing.T) {
	e := newEnv(t, 0)
	put := func(body string) {
		t.Helper()
		if rec := putHost(t, e, "host-one", body); rec.Code != http.StatusOK {
			t.Fatalf("PUT host: status %d: %s", rec.Code, rec.Body)
		}
	}
	const base = `"name":"host-one","url":"http://host-one.example.test:8766","pack_id":"act4k7","version":1,"pack_name":"Act Pack"`

	put(`{` + base + `,"state":"running","world":"alpha"}`)
	list := activityList(t, e, "")
	if len(list) != 2 || list[0].Kind != "server-pack" || list[1].Kind != "server-state" {
		t.Fatalf("first report: %+v", list)
	}
	if list[0].Text != "host-one is now running Act Pack v1 with world alpha" || list[1].Text != "host-one started" {
		t.Errorf("texts: %q / %q", list[0].Text, list[1].Text)
	}

	put(`{` + base + `,"state":"running","world":"alpha"}`) // identical: nothing new
	if n := len(activityList(t, e, "")); n != 2 {
		t.Fatalf("identical report added entries: %d", n)
	}

	put(`{` + base + `,"state":"running","world":"beta"}`) // new world only
	list = activityList(t, e, "")
	if len(list) != 3 || list[0].Kind != "server-pack" || list[0].Text != "host-one is now running Act Pack v1 with world beta" {
		t.Fatalf("world change: %+v", list)
	}

	put(`{` + base + `,"state":"stopped","world":"beta"}`)
	list = activityList(t, e, "")
	if len(list) != 4 || list[0].Kind != "server-state" || list[0].Text != "host-one stopped" || list[0].Host != "host-one" {
		t.Errorf("stop: %+v", list)
	}
}

func TestActivityNewestFirstAndLimit(t *testing.T) {
	e := newEnv(t, 0)
	for i := 1; i <= 5; i++ {
		actPublish(t, e, "builder-pc", "", fmt.Sprintf("v%d.jar", i))
	}
	versions := func(list []Activity) string {
		var out []string
		for _, a := range list {
			out = append(out, fmt.Sprint(a.Version))
		}
		return strings.Join(out, ",")
	}
	if got := versions(activityList(t, e, "?limit=3")); got != "5,4,3" {
		t.Errorf("limit=3 versions = %s, want 5,4,3", got)
	}
	if got := versions(activityList(t, e, "")); got != "5,4,3,2,1" {
		t.Errorf("default versions = %s, want 5,4,3,2,1", got)
	}
	for _, bad := range []string{"?limit=0", "?limit=-2", "?limit=many"} {
		if rec := e.do(http.MethodGet, "/api/activity"+bad, "", nil); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", bad, rec.Code)
		}
	}
	if rec := e.do(http.MethodGet, "/api/activity?limit=5000", "", nil); rec.Code != http.StatusOK {
		t.Errorf("limit=5000: status %d, want 200", rec.Code)
	}
}

func TestActivityLogIsTrimmed(t *testing.T) {
	e := newEnv(t, 0)
	record := func(n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			if err := e.srv.recordActivity(Activity{Kind: "test", Text: fmt.Sprint(i)}); err != nil {
				t.Fatal(err)
			}
		}
	}
	lines := func() []string {
		t.Helper()
		data, err := os.ReadFile(e.srv.activityPath())
		if err != nil {
			t.Fatal(err)
		}
		return splitLines(data)
	}

	record(2500)
	if n := len(lines()); n != 2500 {
		t.Fatalf("at 2500 entries the file has %d lines, want 2500", n)
	}
	record(1) // 2501 passes the limit: keep the newest 2000
	kept := lines()
	if len(kept) != 2000 {
		t.Fatalf("after trimming the file has %d lines, want 2000", len(kept))
	}
	var first, last Activity
	if err := json.Unmarshal([]byte(kept[0]), &first); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(kept[len(kept)-1]), &last); err != nil {
		t.Fatal(err)
	}
	if first.ID != 502 || last.ID != 2501 {
		t.Errorf("kept ids %d..%d, want 502..2501", first.ID, last.ID)
	}

	record(1) // ids continue after the trim
	if list := activityList(t, e, "?limit=1"); list[0].ID != 2502 {
		t.Errorf("newest id after trim = %d, want 2502", list[0].ID)
	}
}

func TestActivityIDsContinueAfterRestart(t *testing.T) {
	e := newEnv(t, 0)
	actPublish(t, e, "builder-pc", "", "a.jar")
	next, lines, err := scanActivity(e.srv.activityPath())
	if err != nil {
		t.Fatal(err)
	}
	if next != 2 || lines != 1 {
		t.Errorf("scan after one entry: next %d lines %d, want 2 and 1", next, lines)
	}
}

func TestActivityReplicaMirrorsLog(t *testing.T) {
	p := newPrimaryFixture(t)
	if rec := putHost(t, p.env, "host-one", `{"name":"host-one","url":"http://host-one.example.test:8766","state":"running"}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT host: status %d", rec.Code)
	}
	actPublish(t, p.env, "builder-pc", "", "a.jar")
	want := activityList(t, p.env, "")

	r := newReplicaEnv(t, p.ts.URL)
	syncReplica(t, r)
	got := activityList(t, r, "")
	if len(got) != len(want) || len(got) == 0 {
		t.Fatalf("replica has %d entries, primary %d", len(got), len(want))
	}
	for i := range want {
		if got[i].ID != want[i].ID || got[i].Text != want[i].Text || got[i].Kind != want[i].Kind {
			t.Errorf("entry %d: replica %+v, primary %+v", i, got[i], want[i])
		}
	}

	// A replica records nothing of its own, even when asked to.
	if err := r.srv.recordActivity(Activity{Kind: "test", Text: "local"}); err != nil {
		t.Fatal(err)
	}
	if n := len(activityList(t, r, "")); n != len(want) {
		t.Errorf("replica recorded a local entry: %d entries, want %d", n, len(want))
	}
}
