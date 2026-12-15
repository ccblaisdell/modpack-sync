package desktop

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const testUIHost = "127.0.0.1:47800"

// serve sends one GET through the real Handler with the given Host header.
func serve(t *testing.T, host, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("GET", target, nil)
	req.Host = host
	rec := httptest.NewRecorder()
	Handler(nil, testUIHost).ServeHTTP(rec, req)
	return rec
}

func TestIndexReferencesStaticFiles(t *testing.T) {
	rec := serve(t, testUIHost, "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status %d", rec.Code)
	}
	body := rec.Body.String()
	for _, ref := range []string{`href="/static/app.css"`, `src="/static/app.js"`} {
		if !strings.Contains(body, ref) {
			t.Errorf("index does not reference %s", ref)
		}
	}
	if strings.Contains(body, "<style>") || strings.Contains(body, "<script>") {
		t.Error("index still inlines its CSS or JS")
	}
}

func TestStaticServesWithContentTypes(t *testing.T) {
	for name, ct := range map[string]string{
		"app.css": "text/css; charset=utf-8",
		"app.js":  "text/javascript; charset=utf-8",
	} {
		rec := serve(t, testUIHost, "/static/"+name)
		if rec.Code != http.StatusOK {
			t.Errorf("%s status %d", name, rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); got != ct {
			t.Errorf("%s type %q, want %q", name, got, ct)
		}
		if rec.Body.Len() == 0 {
			t.Errorf("%s body is empty", name)
		}
	}
}

func TestStaticUnknownNamesAre404(t *testing.T) {
	for _, target := range []string{
		"/static/index.html",
		"/static/missing.js",
		"/static/app.css.bak",
		"/static/..%2Findex.html",
		"/static/..%5Cindex.html",
		"/static/a..css",
	} {
		if rec := serve(t, testUIHost, target); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s status %d, want 404", target, rec.Code)
		}
	}
}

func TestStaticRefusesForeignHost(t *testing.T) {
	rec := serve(t, "evil.example:47800", "/static/app.js")
	if rec.Code != http.StatusForbidden {
		t.Errorf("foreign Host status %d, want 403", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "function") {
		t.Error("foreign Host received script body")
	}
}
