package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

const testToken = "test-token"

// fakeNotifier records publishes and unshares on channels.
type fakeNotifier struct {
	got      chan PackSummary
	unshared chan UnsharedPack
	err      error
}

func (f *fakeNotifier) Published(ctx context.Context, p PackSummary) error {
	f.got <- p
	return f.err
}

func (f *fakeNotifier) Unshared(ctx context.Context, p UnsharedPack) error {
	f.unshared <- p
	return f.err
}

type env struct {
	t        *testing.T
	srv      *Server
	notifier *fakeNotifier
}

func newEnv(t *testing.T, maxBlob int64) *env {
	t.Helper()
	n := &fakeNotifier{got: make(chan PackSummary, 10), unshared: make(chan UnsharedPack, 10)}
	srv, err := New(Config{
		DataDir:      t.TempDir(),
		PublishToken: testToken,
		Notifier:     n,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		MaxBlobSize:  maxBlob,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &env{t: t, srv: srv, notifier: n}
}

func (e *env) do(method, path, token string, body []byte) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	e.srv.ServeHTTP(rec, req)
	return rec
}

func sha(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

func (e *env) upload(data []byte) string {
	e.t.Helper()
	h := sha(data)
	if rec := e.do(http.MethodPost, "/api/blobs/"+h, testToken, data); rec.Code != http.StatusCreated {
		e.t.Fatalf("upload: status %d: %s", rec.Code, rec.Body)
	}
	return h
}

func manifestJSON(t *testing.T, m manifest.Manifest) []byte {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestUploadBlob(t *testing.T) {
	e := newEnv(t, 0)
	data := []byte("jar bytes")
	h := sha(data)

	if rec := e.do(http.MethodPost, "/api/blobs/"+h, testToken, data); rec.Code != http.StatusCreated {
		t.Fatalf("first upload: status %d, want 201", rec.Code)
	}
	if rec := e.do(http.MethodPost, "/api/blobs/"+h, testToken, data); rec.Code != http.StatusOK {
		t.Fatalf("second upload: status %d, want 200", rec.Code)
	}

	rec := e.do(http.MethodGet, "/api/blobs/"+h, "", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != string(data) {
		t.Fatalf("GET blob: status %d body %q", rec.Code, rec.Body)
	}
	if rec := e.do(http.MethodHead, "/api/blobs/"+h, "", nil); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD blob: status %d body len %d", rec.Code, rec.Body.Len())
	}
	if rec := e.do(http.MethodGet, "/api/blobs/"+sha([]byte("other")), "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("GET missing blob: status %d, want 404", rec.Code)
	}
}

func TestUploadBlobRejects(t *testing.T) {
	e := newEnv(t, 16)
	data := []byte("real bytes")

	t.Run("bad hash", func(t *testing.T) {
		rec := e.do(http.MethodPost, "/api/blobs/"+sha([]byte("something else")), testToken, data)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status %d, want 400", rec.Code)
		}
		if _, err := os.Stat(e.srv.blobPath(sha([]byte("something else")))); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("blob stored despite hash mismatch: %v", err)
		}
	})
	t.Run("no token", func(t *testing.T) {
		if rec := e.do(http.MethodPost, "/api/blobs/"+sha(data), "", data); rec.Code != http.StatusUnauthorized {
			t.Fatalf("status %d, want 401", rec.Code)
		}
	})
	t.Run("wrong token", func(t *testing.T) {
		if rec := e.do(http.MethodPost, "/api/blobs/"+sha(data), "nope", data); rec.Code != http.StatusUnauthorized {
			t.Fatalf("status %d, want 401", rec.Code)
		}
	})
	t.Run("too large", func(t *testing.T) {
		big := []byte(strings.Repeat("x", 64))
		if rec := e.do(http.MethodPost, "/api/blobs/"+sha(big), testToken, big); rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status %d, want 413", rec.Code)
		}
	})
	t.Run("bad sha in URL", func(t *testing.T) {
		if rec := e.do(http.MethodPost, "/api/blobs/../../etc", testToken, data); rec.Code == http.StatusCreated {
			t.Fatalf("status %d, want an error", rec.Code)
		}
	})
}

func TestPublish(t *testing.T) {
	e := newEnv(t, 0)
	jar := e.upload([]byte("create jar"))
	cfg := e.upload([]byte("create config"))
	missing := sha([]byte("never uploaded"))

	base := manifest.Manifest{
		PackID:    "k3x9q2",
		Name:      "Skyblock Adventure",
		Launcher:  manifest.LauncherModrinth,
		Minecraft: "1.20.1",
		Loader:    manifest.Loader{Type: "fabric", Version: "0.16.9"},
		Note:      "added Create",
		Files: []manifest.File{
			{Path: "mods/create.jar", SHA256: jar, Size: 10},
			{Path: "config/create.toml", SHA256: cfg, Size: 13},
		},
	}
	publishPath := "/api/packs/k3x9q2/versions"

	t.Run("wrong token", func(t *testing.T) {
		rec := e.do(http.MethodPost, publishPath, "nope", manifestJSON(t, base))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status %d, want 401", rec.Code)
		}
	})

	t.Run("missing blob", func(t *testing.T) {
		m := base
		m.Files = append([]manifest.File{{Path: "mods/gone.jar", SHA256: missing, Size: 1}}, base.Files...)
		rec := e.do(http.MethodPost, publishPath, testToken, manifestJSON(t, m))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status %d, want 400", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), missing) {
			t.Fatalf("response does not list the missing blob: %s", rec.Body)
		}
	})

	t.Run("pack id mismatch", func(t *testing.T) {
		m := base
		m.PackID = "other-pack"
		if rec := e.do(http.MethodPost, publishPath, testToken, manifestJSON(t, m)); rec.Code != http.StatusBadRequest {
			t.Fatalf("status %d, want 400", rec.Code)
		}
	})

	t.Run("invalid manifest", func(t *testing.T) {
		m := base
		m.Launcher = "prism"
		if rec := e.do(http.MethodPost, publishPath, testToken, manifestJSON(t, m)); rec.Code != http.StatusBadRequest {
			t.Fatalf("status %d, want 400", rec.Code)
		}
	})

	t.Run("success increments version", func(t *testing.T) {
		m := base
		m.Version = 99 // client value must be ignored
		m.PublishedBy = "builder-pc"

		rec := e.do(http.MethodPost, publishPath, testToken, manifestJSON(t, m))
		if rec.Code != http.StatusCreated {
			t.Fatalf("first publish: status %d: %s", rec.Code, rec.Body)
		}
		var got manifest.Manifest
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Version != 1 {
			t.Fatalf("first publish version = %d, want 1", got.Version)
		}
		if time.Since(got.PublishedAt) > time.Minute {
			t.Fatalf("published_at %v is not recent", got.PublishedAt)
		}
		select {
		case p := <-e.notifier.got:
			if p.PackID != "k3x9q2" || p.LatestVersion != 1 || p.Note != "added Create" {
				t.Fatalf("notifier got %+v", p)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("notifier was not called")
		}

		rec = e.do(http.MethodPost, publishPath, testToken, manifestJSON(t, m))
		if rec.Code != http.StatusCreated {
			t.Fatalf("second publish: status %d", rec.Code)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Version != 2 {
			t.Fatalf("second publish version = %d, want 2", got.Version)
		}
	})

	t.Run("reads", func(t *testing.T) {
		rec := e.do(http.MethodGet, "/api/packs/k3x9q2/versions/latest", "", nil)
		var latest manifest.Manifest
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &latest) != nil || latest.Version != 2 {
			t.Fatalf("latest: status %d body %s", rec.Code, rec.Body)
		}
		rec = e.do(http.MethodGet, "/api/packs/k3x9q2/versions/1", "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("version 1: status %d", rec.Code)
		}
		if rec := e.do(http.MethodGet, "/api/packs/k3x9q2/versions/7", "", nil); rec.Code != http.StatusNotFound {
			t.Fatalf("version 7: status %d, want 404", rec.Code)
		}
		if rec := e.do(http.MethodGet, "/api/packs/nobody-here/versions/latest", "", nil); rec.Code != http.StatusNotFound {
			t.Fatalf("unknown pack latest: status %d, want 404", rec.Code)
		}
	})

	t.Run("list", func(t *testing.T) {
		rec := e.do(http.MethodGet, "/api/packs", "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("list: status %d", rec.Code)
		}
		var list []PackSummary
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		if len(list) != 1 || list[0].PackID != "k3x9q2" || list[0].LatestVersion != 2 ||
			list[0].Loader.Type != "fabric" || list[0].Minecraft != "1.20.1" || list[0].PublishedBy != "builder-pc" {
			t.Fatalf("list = %+v", list)
		}
	})
}

func TestListEmpty(t *testing.T) {
	e := newEnv(t, 0)
	rec := e.do(http.MethodGet, "/api/packs", "", nil)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("empty list: status %d body %q", rec.Code, rec.Body)
	}
}

func TestTokenFileGenerated(t *testing.T) {
	dir := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if _, err := New(Config{DataDir: dir, Logger: log}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "publish-token"))
	if err != nil {
		t.Fatalf("token file not written: %v", err)
	}
	if len(strings.TrimSpace(string(data))) != 64 {
		t.Fatalf("generated token has length %d, want 64", len(strings.TrimSpace(string(data))))
	}
	// A second start reuses the same token.
	srv, err := New(Config{DataDir: dir, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/blobs/"+sha(nil), bytes.NewReader(nil))
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(data)))
	srv.ServeHTTP(rec, req)
	if rec.Code == http.StatusUnauthorized {
		t.Fatal("token from file was rejected on restart")
	}
}
