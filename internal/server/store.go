package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

var errNoDataDir = errors.New("data directory is required")

// ensureDirs creates the blob and pack directories under dir.
func ensureDirs(dir string) error {
	for _, d := range []string{"blobs", "packs", "pcs", "requests", "hosts"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) blobPath(sha string) string {
	return filepath.Join(s.dir, "blobs", sha[:2], sha)
}

func (s *Server) packDir(id string) string {
	return filepath.Join(s.dir, "packs", id)
}

// latestVersion returns the highest published version number for a pack, or 0
// if it has none.
func (s *Server) latestVersion(id string) (int, error) {
	return latestVersionIn(s.packDir(id))
}

// latestVersionIn is latestVersion for a pack folder at dir.
func latestVersionIn(dir string) (int, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	latest := 0
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		n, err := strconv.Atoi(name)
		if err != nil || n < 1 {
			continue
		}
		latest = max(latest, n)
	}
	return latest, nil
}

// readVersion loads a stored manifest. It returns an error wrapping
// fs.ErrNotExist if that version does not exist.
func (s *Server) readVersion(id string, n int) (manifest.Manifest, error) {
	return readVersionIn(s.packDir(id), n)
}

// readVersionIn is readVersion for a pack folder at dir.
func readVersionIn(dir string, n int) (manifest.Manifest, error) {
	var m manifest.Manifest
	data, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("%d.json", n)))
	if err != nil {
		return m, err
	}
	err = json.Unmarshal(data, &m)
	return m, err
}

// writeFileAtomic writes data to dir/name via a temp file and rename, so readers
// never see a partial file.
func writeFileAtomic(dir, name string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(dir, "."+name+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, filepath.Join(dir, name)); err != nil {
		return err
	}
	committed = true
	return nil
}

// isMaxBytes reports whether err came from http.MaxBytesReader hitting its limit.
func isMaxBytes(err error) bool {
	var mbe *http.MaxBytesError
	return errors.As(err, &mbe)
}

// serverError logs err and writes a generic 500. The details stay in the log.
func (s *Server) serverError(w http.ResponseWriter, err error) {
	s.log.Error("request failed", "err", err)
	writeError(w, http.StatusInternalServerError, "internal error")
}

// writeJSON writes v as JSON with the given status code.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError writes a JSON error body: {"error": msg}.
func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
