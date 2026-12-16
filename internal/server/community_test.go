package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/ccblaisdell/modpack-sync/internal/client"
	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

const commPackID = "comm-pack"

// testFile is one file of a test version. Content is uploaded as a blob.
type testFile struct {
	path    string
	content string
	src     *manifest.Source
}

func modrinthSrc(project string) *manifest.Source {
	return &manifest.Source{Modrinth: &manifest.ModrinthSource{Project: project, Version: "1"}}
}

// publishCommPack publishes a version of commPackID with the given files and note.
func publishCommPack(t *testing.T, e *env, note string, files ...testFile) {
	t.Helper()
	mf := []manifest.File{}
	for _, f := range files {
		mf = append(mf, manifest.File{Path: f.path, SHA256: blobFor(t, e, f.content), Size: int64(len(f.content)), Source: f.src})
	}
	m := manifest.Manifest{
		PackID:      commPackID,
		Name:        "Community Pack",
		Launcher:    manifest.LauncherModrinth,
		Minecraft:   "1.20.1",
		Loader:      manifest.Loader{Type: "fabric", Version: "0.16.9"},
		Note:        note,
		PublishedBy: "builder-pc",
		Files:       mf,
	}
	if rec := e.do(http.MethodPost, "/api/packs/"+commPackID+"/versions", testToken, manifestJSON(t, m)); rec.Code != http.StatusCreated {
		t.Fatalf("publish: status %d: %s", rec.Code, rec.Body)
	}
}

// commDo sends a request with an optional JSON body and extra headers.
func commDo(e *env, method, path, token string, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.srv.ServeHTTP(rec, req)
	return rec
}

func getCommunity(t *testing.T, e *env, id string) Community {
	t.Helper()
	var c Community
	getJSON(t, e, "/api/packs/"+id+"/community", &c)
	return c
}

func putDescription(t *testing.T, e *env, text, author string) Description {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"text": text, "author": author})
	rec := commDo(e, http.MethodPut, "/api/packs/"+commPackID+"/description", testToken, string(body), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT description: status %d: %s", rec.Code, rec.Body)
	}
	var d Description
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func postComment(t *testing.T, e *env, text, author string) Comment {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"text": text, "author": author})
	rec := commDo(e, http.MethodPost, "/api/packs/"+commPackID+"/comments", testToken, string(body), nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST comment: status %d: %s", rec.Code, rec.Body)
	}
	var c Comment
	if err := json.Unmarshal(rec.Body.Bytes(), &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCommunityReadDefaults(t *testing.T) {
	e := newEnv(t, 0)
	publishCommPack(t, e, "", testFile{path: "mods/a-1.0.jar", content: "a"})

	rec := e.do(http.MethodGet, "/api/packs/"+commPackID+"/community", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET: status %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"comments":[]`) {
		t.Fatalf("empty comments should be [], got %s", rec.Body)
	}
	c := getCommunity(t, e, commPackID)
	if c.Description.Text != "" || c.Description.By != "" || c.Description.At != nil || len(c.Comments) != 0 {
		t.Fatalf("new pack community = %+v, want empty", c)
	}

	for _, id := range []string{"no-such-pack", "BAD!", "a"} {
		if rec := e.do(http.MethodGet, "/api/packs/"+id+"/community", "", nil); rec.Code != http.StatusNotFound {
			t.Fatalf("GET community of %q: status %d, want 404", id, rec.Code)
		}
	}
}

func TestDescriptionSetAndClear(t *testing.T) {
	e := newEnv(t, 0)
	publishCommPack(t, e, "", testFile{path: "mods/a-1.0.jar", content: "a"})

	d := putDescription(t, e, "  A pack for  \n", "Sam PC")
	if d.Text != "A pack for" || d.By != "Sam PC" || d.At == nil {
		t.Fatalf("description = %+v", d)
	}
	if got := getCommunity(t, e, commPackID).Description; !reflect.DeepEqual(got.Text, d.Text) || got.By != "Sam PC" || got.At == nil {
		t.Fatalf("GET description = %+v, want the one just set", got)
	}

	// The limit counts characters, not bytes: 4000 "é" is 8000 bytes but allowed.
	long := strings.Repeat("é", maxDescriptionLen)
	putDescription(t, e, long, "Sam PC")
	if got := getCommunity(t, e, commPackID).Description.Text; got != long {
		t.Fatalf("4000-character description was not stored")
	}
	tooLong, _ := json.Marshal(map[string]string{"text": long + "x", "author": "Sam"})
	if rec := commDo(e, http.MethodPut, "/api/packs/"+commPackID+"/description", testToken, string(tooLong), nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("4001-character description: status %d, want 400", rec.Code)
	}

	// Blank text clears the description.
	cleared := putDescription(t, e, "   ", "Sam PC")
	if cleared.Text != "" || cleared.By != "" || cleared.At != nil {
		t.Fatalf("cleared description = %+v, want empty", cleared)
	}
	if got := getCommunity(t, e, commPackID).Description; got.Text != "" || got.At != nil {
		t.Fatalf("GET after clear = %+v", got)
	}

	// Without an author in the body, the PC name header is used.
	body := `{"text":"from header"}`
	rec := commDo(e, http.MethodPut, "/api/packs/"+commPackID+"/description", testToken, body, map[string]string{client.PCHeader: "Alex's PC"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"by":"Alex's PC"`) {
		t.Fatalf("PUT with header author: status %d body %s", rec.Code, rec.Body)
	}
}

func TestCommentAddDelete(t *testing.T) {
	e := newEnv(t, 0)
	publishCommPack(t, e, "", testFile{path: "mods/a-1.0.jar", content: "a"})

	c1 := postComment(t, e, "First", "Sam")
	if c1.ID != 1 || c1.Author != "Sam" || c1.Text != "First" || c1.At.IsZero() {
		t.Fatalf("comment 1 = %+v", c1)
	}
	// No author in the body: the PC name header is used.
	rec := commDo(e, http.MethodPost, "/api/packs/"+commPackID+"/comments", testToken, `{"text":" Second "}`, map[string]string{client.PCHeader: "Alex PC"})
	var c2 Comment
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &c2) != nil {
		t.Fatalf("POST with header author: status %d body %s", rec.Code, rec.Body)
	}
	if c2.ID != 2 || c2.Author != "Alex PC" || c2.Text != "Second" {
		t.Fatalf("comment 2 = %+v", c2)
	}

	for _, bad := range []string{`{"text":"   ","author":"x"}`, `{"text":"` + strings.Repeat("y", maxCommentLen+1) + `","author":"x"}`} {
		if rec := commDo(e, http.MethodPost, "/api/packs/"+commPackID+"/comments", testToken, bad, nil); rec.Code != http.StatusBadRequest {
			t.Fatalf("bad comment: status %d, want 400", rec.Code)
		}
	}
	postComment(t, e, strings.Repeat("z", maxCommentLen), "Sam")

	ids := func() []int64 {
		var out []int64
		for _, c := range getCommunity(t, e, commPackID).Comments {
			out = append(out, c.ID)
		}
		return out
	}
	if got := ids(); !reflect.DeepEqual(got, []int64{1, 2, 3}) {
		t.Fatalf("comment ids = %v, want [1 2 3] oldest first", got)
	}

	del := func(cid string) int {
		return commDo(e, http.MethodDelete, "/api/packs/"+commPackID+"/comments/"+cid, testToken, "", nil).Code
	}
	if code := del("1"); code != http.StatusNoContent {
		t.Fatalf("DELETE comment 1: status %d, want 204", code)
	}
	if code := del("1"); code != http.StatusNotFound {
		t.Fatalf("DELETE comment 1 again: status %d, want 404", code)
	}
	if code := del("abc"); code != http.StatusNotFound {
		t.Fatalf("DELETE comment abc: status %d, want 404", code)
	}
	if code := commDo(e, http.MethodDelete, "/api/packs/no-such-pack/comments/2", testToken, "", nil).Code; code != http.StatusNotFound {
		t.Fatalf("DELETE on unknown pack: status %d, want 404", code)
	}
	if got := ids(); !reflect.DeepEqual(got, []int64{2, 3}) {
		t.Fatalf("after delete ids = %v, want [2 3]", got)
	}
	// Ids are not reused after a delete.
	if c := postComment(t, e, "Fourth", "Sam"); c.ID != 4 {
		t.Fatalf("new comment id = %d, want 4", c.ID)
	}
}

func TestCommunityWritesRequireToken(t *testing.T) {
	e := newEnv(t, 0)
	publishCommPack(t, e, "", testFile{path: "mods/a-1.0.jar", content: "a"})
	c := postComment(t, e, "kept", "Sam")

	writes := []struct {
		name, method, path, body string
	}{
		{"description", http.MethodPut, "/api/packs/" + commPackID + "/description", `{"text":"hacked","author":"x"}`},
		{"comment", http.MethodPost, "/api/packs/" + commPackID + "/comments", `{"text":"hacked","author":"x"}`},
		{"delete comment", http.MethodDelete, "/api/packs/" + commPackID + "/comments/" + strconv.FormatInt(c.ID, 10), ""},
	}
	for _, w := range writes {
		for _, token := range []string{"", "wrong-token"} {
			if rec := commDo(e, w.method, w.path, token, w.body, nil); rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s (token %q): status %d, want 401", w.name, token, rec.Code)
			}
		}
	}
	got := getCommunity(t, e, commPackID)
	if got.Description.Text != "" || len(got.Comments) != 1 || got.Comments[0].Text != "kept" {
		t.Fatalf("community changed by unauthorized writes: %+v", got)
	}
}

func TestCommunityWritesUnknownPack(t *testing.T) {
	e := newEnv(t, 0)
	for _, id := range []string{"no-such-pack", "BAD!"} {
		checks := []struct {
			method, path, body string
		}{
			{http.MethodPut, "/api/packs/" + id + "/description", `{"text":"x","author":"x"}`},
			{http.MethodPost, "/api/packs/" + id + "/comments", `{"text":"x","author":"x"}`},
			{http.MethodDelete, "/api/packs/" + id + "/comments/1", ""},
		}
		for _, c := range checks {
			if rec := commDo(e, c.method, c.path, testToken, c.body, nil); rec.Code != http.StatusNotFound {
				t.Fatalf("%s %s: status %d, want 404", c.method, c.path, rec.Code)
			}
		}
	}
	if _, err := os.Stat(e.srv.communityPath("no-such-pack")); !os.IsNotExist(err) {
		t.Fatalf("a community file was created for an unknown pack: %v", err)
	}
}

func TestCommunityActivity(t *testing.T) {
	e := newEnv(t, 0)
	publishCommPack(t, e, "", testFile{path: "mods/a-1.0.jar", content: "a"})
	putDescription(t, e, "Hello", "Sam")
	postComment(t, e, "Nice", "Alex PC")

	list := activityList(t, e, "")
	if countKind(list, kindDescribed) != 1 || countKind(list, kindCommented) != 1 {
		t.Fatalf("activity kinds: %+v", list)
	}
	for _, a := range list {
		switch a.Kind {
		case kindDescribed:
			if a.Actor != "Sam" || a.Text != "Sam updated the description of Community Pack" || a.PackID != commPackID {
				t.Fatalf("described entry = %+v", a)
			}
		case kindCommented:
			if a.Actor != "Alex PC" || a.Text != "Alex PC commented on Community Pack" {
				t.Fatalf("commented entry = %+v", a)
			}
		}
	}
}

func TestCommunityReplicaMirrors(t *testing.T) {
	p := newPrimaryFixture(t)
	publishCommPack(t, p.env, "", testFile{path: "mods/a-1.0.jar", content: "a"})
	r := newReplicaEnv(t, p.ts.URL)
	syncReplica(t, r)

	putDescription(t, p.env, "Mirror me", "Sam")
	postComment(t, p.env, "one", "Sam")
	postComment(t, p.env, "two", "Alex")
	if rec := commDo(p.env, http.MethodDelete, "/api/packs/"+commPackID+"/comments/1", testToken, "", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete on primary: status %d", rec.Code)
	}
	syncReplica(t, r)

	want := p.env.do(http.MethodGet, "/api/packs/"+commPackID+"/community", "", nil).Body.String()
	got := r.do(http.MethodGet, "/api/packs/"+commPackID+"/community", "", nil).Body.String()
	if got != want {
		t.Fatalf("replica community =\n%s\nwant\n%s", got, want)
	}
	if !strings.Contains(got, "Mirror me") || strings.Contains(got, `"one"`) {
		t.Fatalf("replica community has wrong content: %s", got)
	}

	// Unsharing on the primary removes the replica's copy with the pack folder.
	if rec := p.env.do(http.MethodDelete, "/api/packs/"+commPackID, testToken, nil); rec.Code != http.StatusOK {
		t.Fatalf("unshare on primary: status %d", rec.Code)
	}
	syncReplica(t, r)
	if rec := r.do(http.MethodGet, "/api/packs/"+commPackID+"/community", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("replica community after unshare: status %d, want 404", rec.Code)
	}
	if _, err := os.Stat(r.srv.communityPath(commPackID)); !os.IsNotExist(err) {
		t.Fatalf("replica still has community.json after unshare: %v", err)
	}
}

func TestChangelogIdentityKeys(t *testing.T) {
	cases := []struct {
		name string
		file manifest.File
		key  string
		disp string
		ver  string
	}{
		{"stem and version", manifest.File{Path: "mods/sodium-fabric-0.5.3+mc1.20.1.jar"}, "sodium-fabric", "sodium-fabric", "0.5.3+mc1.20.1"},
		{"disabled, no version", manifest.File{Path: "mods/Foo.jar.disabled"}, "foo", "Foo", ""},
		{"version with dashes", manifest.File{Path: "mods/jei-1.20.1-forge-15.0.0.jar"}, "jei", "jei", "1.20.1-forge-15.0.0"},
		{"modrinth project wins", manifest.File{Path: "mods/x-1.0.jar", Source: modrinthSrc("abc")}, "modrinth:abc", "x", "1.0"},
		{"curseforge project wins", manifest.File{Path: "mods/x.zip", Source: &manifest.Source{CurseForge: &manifest.CurseForgeSource{Project: 123}}}, "curseforge:123", "x", ""},
	}
	for _, c := range cases {
		key, name, ver := fileIdentity(c.file)
		if key != c.key || name != c.disp || ver != c.ver {
			t.Errorf("%s: got (%q, %q, %q), want (%q, %q, %q)", c.name, key, name, ver, c.key, c.disp, c.ver)
		}
	}
}

func TestChangelogDiffsVersions(t *testing.T) {
	e := newEnv(t, 0)
	publishCommPack(t, e, "First build",
		testFile{path: "mods/sodium-fabric-0.5.2.jar", content: "sodium 0.5.2", src: modrinthSrc("sodium")},
		testFile{path: "mods/lithium-0.11.jar", content: "lithium 0.11"},
		testFile{path: "mods/oldmod-1.0.jar", content: "oldmod"},
		testFile{path: "mods/iris-1.6.jar", content: "iris 1.6", src: modrinthSrc("iris")},
		testFile{path: "config/sodium.json", content: "cfg a"},
		testFile{path: "config/keep.toml", content: "keep"},
	)
	publishCommPack(t, e, "Bumps",
		testFile{path: "mods/sodium-fabric-0.5.3.jar", content: "sodium 0.5.3", src: modrinthSrc("sodium")},
		testFile{path: "mods/lithium-0.11.jar", content: "lithium 0.11"},
		testFile{path: "mods/newmod-2.0.jar", content: "newmod"},
		// Same Modrinth project under a new file name: an update, not a removal and an addition.
		testFile{path: "mods/irisfabric-1.7.jar", content: "iris 1.7", src: modrinthSrc("iris")},
		testFile{path: "config/sodium.json", content: "cfg b"},
		testFile{path: "config/keep.toml", content: "keep"},
		testFile{path: "config/new.cfg", content: "new"},
	)

	var log []ChangelogEntry
	getJSON(t, e, "/api/packs/"+commPackID+"/changelog", &log)
	if len(log) != 2 || log[0].Version != 2 || log[1].Version != 1 {
		t.Fatalf("changelog versions = %+v, want v2 then v1", log)
	}

	v2 := log[0]
	if v2.Note != "Bumps" || v2.Initial || v2.TotalFiles != 7 || v2.PublishedBy != "builder-pc" {
		t.Fatalf("v2 header = %+v", v2)
	}
	if !reflect.DeepEqual(v2.Added, []ChangeItem{{Name: "newmod", Version: "2.0"}}) {
		t.Fatalf("v2 added = %+v", v2.Added)
	}
	if !reflect.DeepEqual(v2.Removed, []ChangeItem{{Name: "oldmod", Version: "1.0"}}) {
		t.Fatalf("v2 removed = %+v", v2.Removed)
	}
	wantUpdated := []ChangeUpdate{
		{Name: "irisfabric", From: "1.6", To: "1.7"},
		{Name: "sodium-fabric", From: "0.5.2", To: "0.5.3"},
	}
	if !reflect.DeepEqual(v2.Updated, wantUpdated) {
		t.Fatalf("v2 updated = %+v, want %+v", v2.Updated, wantUpdated)
	}
	if v2.OtherChanged != 2 { // sodium.json changed, new.cfg added
		t.Fatalf("v2 other_changed = %d, want 2", v2.OtherChanged)
	}

	v1 := log[1]
	if !v1.Initial || v1.TotalFiles != 6 || v1.Note != "First build" || v1.OtherChanged != 0 {
		t.Fatalf("v1 = %+v, want initial with 6 files", v1)
	}
	if len(v1.Added)+len(v1.Removed)+len(v1.Updated) != 0 {
		t.Fatalf("initial version lists changes: %+v", v1)
	}
	raw := e.do(http.MethodGet, "/api/packs/"+commPackID+"/changelog", "", nil).Body.String()
	if !strings.Contains(raw, `"added":[]`) || !strings.Contains(raw, `"updated":[]`) {
		t.Fatalf("empty change lists should be [], got %s", raw)
	}

	if rec := e.do(http.MethodGet, "/api/packs/no-such-pack/changelog", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("changelog of unknown pack: status %d, want 404", rec.Code)
	}
}
