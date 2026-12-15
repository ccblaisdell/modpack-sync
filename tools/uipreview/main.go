// Command uipreview serves the Pack Share web UI with saved API responses, so the
// page can be checked in a browser without running the app.
//
// Run it as:
//
//	go run ./tools/uipreview -fixtures DIR -addr 127.0.0.1:47900
//
// It serves the same index.html, app.css and app.js that the app embeds, and
// answers GET /api/<path> from DIR/<path with "/" replaced by "_">.json. A GET
// with no matching file gets a 404; any POST under /api/ gets {"ok":true}.
//
// Fixtures are copies of real API responses and may contain private data (world
// names, player names, paths, addresses). Keep DIR outside the repository and
// never commit fixtures.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/ccblaisdell/modpack-sync/internal/desktop"
)

var staticTypes = map[string]string{
	".css": "text/css; charset=utf-8",
	".js":  "text/javascript; charset=utf-8",
}

type server struct {
	fixtures string
}

func main() {
	fixtures := flag.String("fixtures", "", "directory of saved API responses (required)")
	addr := flag.String("addr", "127.0.0.1:47900", "address to listen on")
	flag.Parse()
	if *fixtures == "" {
		log.Fatal("uipreview: -fixtures DIR is required")
	}
	info, err := os.Stat(*fixtures)
	if err != nil || !info.IsDir() {
		log.Fatalf("uipreview: fixtures %q is not a directory", *fixtures)
	}

	s := &server{fixtures: *fixtures}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.index)
	mux.HandleFunc("GET /static/{name}", s.static)
	mux.HandleFunc("GET /api/{path...}", s.getAPI)
	mux.HandleFunc("POST /api/{path...}", s.postAPI)

	fmt.Fprintf(os.Stderr, "uipreview: serving http://%s/ with fixtures from %s\n", *addr, *fixtures)
	log.Fatal(http.ListenAndServe(*addr, logRequests(mux)))
}

func (s *server) index(w http.ResponseWriter, r *http.Request) {
	b, err := fs.ReadFile(desktop.WebFS(), "index.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}

func (s *server) static(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	ct, ok := staticTypes[filepath.Ext(name)]
	if !ok || strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		http.NotFound(w, r)
		return
	}
	b, err := fs.ReadFile(desktop.WebFS(), name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}

// getAPI serves DIR/<path>.json, with "/" in the path replaced by "_".
func (s *server) getAPI(w http.ResponseWriter, r *http.Request) {
	name := strings.ReplaceAll(r.PathValue("path"), "/", "_")
	if name == "" || strings.ContainsAny(name, `\`+"\x00") {
		writeFakeError(w, http.StatusNotFound, "no fixture for "+r.URL.Path)
		return
	}
	b, err := os.ReadFile(filepath.Join(s.fixtures, name+".json"))
	if err != nil {
		writeFakeError(w, http.StatusNotFound, "no fixture for "+r.URL.Path)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(b)
}

// postAPI accepts every write. /api/host/action answers 202, like the app does.
func (s *server) postAPI(w http.ResponseWriter, r *http.Request) {
	code := http.StatusOK
	if r.URL.Path == "/api/host/action" {
		code = http.StatusAccepted
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	w.Write([]byte(`{"ok":true}`))
}

func writeFakeError(w http.ResponseWriter, code int, msg string) {
	b, _ := json.Marshal(map[string]string{"error": msg})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	w.Write(b)
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
		next.ServeHTTP(sw, r)
		log.Printf("%s %s %d", r.Method, r.URL.Path, sw.code)
	})
}
