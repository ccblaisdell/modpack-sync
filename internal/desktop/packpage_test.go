package desktop

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/client"
	"github.com/ccblaisdell/modpack-sync/internal/config"
	"github.com/ccblaisdell/modpack-sync/internal/notify"
)

const packPageTestPC = "Colby's PC"

// fakePackServer implements the community and changelog endpoints for one pack, "abc".
type fakePackServer struct {
	mu       sync.Mutex
	desc     client.Description
	comments []client.Comment
	nextID   int64
	// failChangelog makes GET changelog answer 500, as a broken server would.
	failChangelog bool
	// lastAuthor and lastText record the most recent write, for assertions.
	lastAuthor string
	lastText   string
	lastPC     string
	lastToken  string
}

func (f *fakePackServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastPC = r.Header.Get(client.PCHeader)
	f.lastToken = r.Header.Get("Authorization")
	if r.URL.Path == "/api/packs" {
		w.Write([]byte("[]"))
		return
	}
	const prefix = "/api/packs/abc/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		fakeErr(w, http.StatusNotFound, "no such pack")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, prefix)
	body, _ := io.ReadAll(r.Body)
	switch {
	case r.Method == http.MethodGet && rest == "community":
		json.NewEncoder(w).Encode(map[string]any{"description": f.desc, "comments": f.comments})
	case r.Method == http.MethodGet && rest == "changelog":
		if f.failChangelog {
			fakeErr(w, http.StatusInternalServerError, "changelog broke")
			return
		}
		json.NewEncoder(w).Encode([]client.ChangelogEntry{{Version: 1, PublishedBy: "Sam", Initial: true, TotalFiles: 4}})
	case r.Method == http.MethodPut && rest == "description":
		var in struct{ Text, Author string }
		json.Unmarshal(body, &in)
		f.lastAuthor, f.lastText = in.Author, in.Text
		f.desc = client.Description{Text: in.Text, By: in.Author, At: &time.Time{}}
		if in.Text == "" {
			f.desc = client.Description{}
		}
		json.NewEncoder(w).Encode(f.desc)
	case r.Method == http.MethodPost && rest == "comments":
		var in struct{ Text, Author string }
		json.Unmarshal(body, &in)
		f.lastAuthor, f.lastText = in.Author, in.Text
		f.nextID++
		c := client.Comment{ID: f.nextID, Author: in.Author, Text: in.Text, At: time.Now()}
		f.comments = append(f.comments, c)
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(c)
	case r.Method == http.MethodDelete && strings.HasPrefix(rest, "comments/"):
		want := strings.TrimPrefix(rest, "comments/")
		for i, c := range f.comments {
			if strconv.FormatInt(c.ID, 10) == want {
				f.comments = append(f.comments[:i], f.comments[i+1:]...)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		fakeErr(w, http.StatusNotFound, "no such comment")
	default:
		http.NotFound(w, r)
	}
}

func fakeErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// packPageRig is a desktop service on a fake pack server, with its UI handler.
type packPageRig struct {
	fake *fakePackServer
	svc  *Service
	ui   string // UI URL
	host string // the UI's own host, which its origin check accepts
}

func newPackPageRig(t *testing.T, token string) *packPageRig {
	t.Helper()
	fake := &fakePackServer{}
	packHTTP := httptest.NewServer(fake)
	t.Cleanup(packHTTP.Close)
	svc := New(Options{
		Config: config.Config{
			Server: packHTTP.URL, PublishToken: token, PCName: packPageTestPC, PCID: testPCID,
		},
		Notifier: notify.Func(func(string, string) error { return nil }),
		Logger:   quietLogger(),
	})
	ui := httptest.NewUnstartedServer(nil)
	host := ui.Listener.Addr().String()
	ui.Config.Handler = Handler(svc, host)
	ui.Start()
	t.Cleanup(ui.Close)
	return &packPageRig{fake: fake, svc: svc, ui: ui.URL, host: host}
}

// postUI sends a guarded POST the way the page does, with the header and own origin.
func (r *packPageRig) postUI(t *testing.T, path string, body any) *http.Response {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, r.ui+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-PackShare", "1")
	req.Header.Set("Origin", "http://"+r.host)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPackPageLoadsCommunityAndChangelog(t *testing.T) {
	r := newPackPageRig(t, "tok")
	r.fake.desc = client.Description{Text: "Cozy", By: "Sam"}
	r.fake.comments = []client.Comment{{ID: 1, Author: "Sam", Text: "hi"}}

	resp, err := http.Get(r.ui + "/api/pack-page?pack_id=abc")
	if err != nil {
		t.Fatal(err)
	}
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body %s", resp.StatusCode, body)
	}
	var page PackPage
	if err := json.Unmarshal([]byte(body), &page); err != nil {
		t.Fatal(err)
	}
	if page.Author != packPageTestPC {
		t.Errorf("author = %q, want %q", page.Author, packPageTestPC)
	}
	if page.Community.Description.Text != "Cozy" || len(page.Community.Comments) != 1 || page.Community.Comments[0].Text != "hi" {
		t.Errorf("community = %+v", page.Community)
	}
	if len(page.Changelog) != 1 || page.Changelog[0].Version != 1 || !page.Changelog[0].Initial {
		t.Errorf("changelog = %+v", page.Changelog)
	}
	if r.fake.lastPC != packPageTestPC {
		t.Errorf("server saw PC header %q, want %q", r.fake.lastPC, packPageTestPC)
	}
}

func TestPackPageEmptyListsAreArrays(t *testing.T) {
	r := newPackPageRig(t, "tok")
	resp, err := http.Get(r.ui + "/api/pack-page?pack_id=abc")
	if err != nil {
		t.Fatal(err)
	}
	body := readBody(t, resp)
	if !strings.Contains(body, `"comments":[]`) {
		t.Errorf("comments should be [] when empty: %s", body)
	}
	if !strings.Contains(body, `"description":{"text":"","by":"","at":null}`) {
		t.Errorf("empty description shape: %s", body)
	}
}

func TestPackPageErrors(t *testing.T) {
	r := newPackPageRig(t, "tok")
	if resp, _ := http.Get(r.ui + "/api/pack-page"); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("no pack_id: status = %d, want 400", resp.StatusCode)
	}
	resp, _ := http.Get(r.ui + "/api/pack-page?pack_id=missing")
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(body, "no such pack") {
		t.Errorf("unknown pack: status = %d body %s, want 502 with the server message", resp.StatusCode, body)
	}

	r.fake.failChangelog = true
	resp, _ = http.Get(r.ui + "/api/pack-page?pack_id=abc")
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(body, "changelog broke") {
		t.Errorf("changelog failure: status = %d body %s, want 502", resp.StatusCode, body)
	}
}

func TestPackDescriptionSavesWithThisPCsName(t *testing.T) {
	r := newPackPageRig(t, "tok")
	resp := r.postUI(t, "/api/pack-description", map[string]string{"pack_id": "abc", "text": "  A modded world  "})
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body %s", resp.StatusCode, body)
	}
	var d client.Description
	if err := json.Unmarshal([]byte(body), &d); err != nil {
		t.Fatal(err)
	}
	if d.Text != "A modded world" || d.By != packPageTestPC {
		t.Errorf("description = %+v", d)
	}
	if r.fake.lastAuthor != packPageTestPC || r.fake.lastToken != "Bearer tok" {
		t.Errorf("server got author %q auth %q", r.fake.lastAuthor, r.fake.lastToken)
	}

	// Empty text clears it.
	resp = r.postUI(t, "/api/pack-description", map[string]string{"pack_id": "abc", "text": "   "})
	if resp.StatusCode != http.StatusOK || r.fake.desc.Text != "" {
		t.Errorf("clearing: status %d desc %+v", resp.StatusCode, r.fake.desc)
	}
}

func TestPackDescriptionLengthLimit(t *testing.T) {
	r := newPackPageRig(t, "tok")
	long := strings.Repeat("é", maxDescriptionChars)
	if resp := r.postUI(t, "/api/pack-description", map[string]string{"pack_id": "abc", "text": long}); resp.StatusCode != http.StatusOK {
		t.Errorf("%d characters: status = %d, want 200", maxDescriptionChars, resp.StatusCode)
	}
	resp := r.postUI(t, "/api/pack-description", map[string]string{"pack_id": "abc", "text": long + "x"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("too long: status = %d, want 400", resp.StatusCode)
	}
}

func TestPackCommentAddAndDelete(t *testing.T) {
	r := newPackPageRig(t, "tok")

	resp := r.postUI(t, "/api/pack-comment", map[string]string{"pack_id": "abc", "text": " looks fun "})
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status = %d, body %s", resp.StatusCode, body)
	}
	var c client.Comment
	if err := json.Unmarshal([]byte(body), &c); err != nil {
		t.Fatal(err)
	}
	if c.ID == 0 || c.Text != "looks fun" || c.Author != packPageTestPC {
		t.Errorf("comment = %+v", c)
	}

	resp = r.postUI(t, "/api/pack-comment-delete", map[string]any{"pack_id": "abc", "id": c.ID})
	if body := readBody(t, resp); resp.StatusCode != http.StatusOK || body != "{\"ok\":true}\n" {
		t.Errorf("delete: status %d body %s", resp.StatusCode, body)
	}
	if len(r.fake.comments) != 0 {
		t.Errorf("comments left on server: %+v", r.fake.comments)
	}
}

func TestPackCommentValidation(t *testing.T) {
	r := newPackPageRig(t, "tok")
	cases := []struct {
		name string
		path string
		body map[string]any
		want int
	}{
		{"empty comment", "/api/pack-comment", map[string]any{"pack_id": "abc", "text": "  "}, http.StatusBadRequest},
		{"comment too long", "/api/pack-comment", map[string]any{"pack_id": "abc", "text": strings.Repeat("a", maxCommentChars+1)}, http.StatusBadRequest},
		{"comment without pack", "/api/pack-comment", map[string]any{"text": "hi"}, http.StatusBadRequest},
		{"delete without id", "/api/pack-comment-delete", map[string]any{"pack_id": "abc"}, http.StatusBadRequest},
		{"delete missing comment", "/api/pack-comment-delete", map[string]any{"pack_id": "abc", "id": 99}, http.StatusBadGateway},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := r.postUI(t, tc.path, tc.body)
			if resp.StatusCode != tc.want {
				t.Errorf("status = %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}
}

func TestPackWritesNeedPublishToken(t *testing.T) {
	r := newPackPageRig(t, "")
	for _, path := range []string{"/api/pack-description", "/api/pack-comment"} {
		body := map[string]string{"pack_id": "abc", "text": "hi"}
		if resp := r.postUI(t, path, body); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s without a token: status = %d, want 400", path, resp.StatusCode)
		}
	}
	if len(r.fake.comments) != 0 || r.fake.desc.Text != "" {
		t.Errorf("writes reached the server without a token")
	}
}

func TestPackWritesRefuseCrossSiteRequests(t *testing.T) {
	r := newPackPageRig(t, "tok")
	body := []byte(`{"pack_id":"abc","text":"hi"}`)
	cases := []struct {
		name   string
		header string
		origin string
		want   int
	}{
		{"no header", "", "", http.StatusForbidden},
		{"cross-site origin", "1", "http://evil.example", http.StatusForbidden},
		{"own origin", "1", "http://" + r.host, http.StatusCreated},
	}
	for _, path := range []string{"/api/pack-comment", "/api/pack-description", "/api/pack-comment-delete"} {
		for _, tc := range cases {
			t.Run(path+" "+tc.name, func(t *testing.T) {
				req, err := http.NewRequest(http.MethodPost, r.ui+path, bytes.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				if tc.header != "" {
					req.Header.Set("X-PackShare", tc.header)
				}
				if tc.origin != "" {
					req.Header.Set("Origin", tc.origin)
				}
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				if tc.want == http.StatusForbidden && resp.StatusCode != http.StatusForbidden {
					t.Errorf("status = %d, want 403", resp.StatusCode)
				}
				if tc.want != http.StatusForbidden && resp.StatusCode == http.StatusForbidden {
					t.Errorf("own-origin request refused with 403")
				}
			})
		}
	}
	// Only the own-origin request may have stored its comment.
	if n := len(r.fake.comments); n != 1 {
		t.Errorf("comments stored = %d, want 1 (the own-origin request only)", n)
	}
}
