package desktop

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFaviconServesPNG(t *testing.T) {
	rec := httptest.NewRecorder()
	favicon(rec, httptest.NewRequest("GET", "/favicon.png", nil))
	if rec.Header().Get("Content-Type") != "image/png" || !strings.HasPrefix(rec.Body.String(), "\x89PNG") {
		t.Errorf("type %q, body starts %q", rec.Header().Get("Content-Type"), rec.Body.String()[:4])
	}
}

func TestIndexLinksFavicon(t *testing.T) {
	if !strings.Contains(string(indexHTML), `rel="icon"`) || !strings.Contains(string(indexHTML), "/favicon.png") {
		t.Error("index.html does not link the favicon")
	}
}
