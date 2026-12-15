package server

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

var (
	errHashMismatch = errors.New("body sha256 does not match the URL")
	errSizeMismatch = errors.New("body size does not match the manifest")
)

// handleGetBlob serves a stored blob. HEAD works too, so clients can check
// which blobs exist without downloading them.
func (s *Server) handleGetBlob(w http.ResponseWriter, r *http.Request) {
	sha := r.PathValue("sha")
	if !manifest.ValidSHA256(sha) {
		writeError(w, http.StatusBadRequest, "sha256 must be 64 lowercase hex characters")
		return
	}
	f, err := os.Open(s.blobPath(sha))
	if errors.Is(err, fs.ErrNotExist) {
		writeError(w, http.StatusNotFound, "no such blob")
		return
	}
	if err != nil {
		s.serverError(w, err)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		s.serverError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("ETag", `"`+sha+`"`)
	http.ServeContent(w, r, "", st.ModTime(), f)
}

// handlePutBlob stores an uploaded blob after checking its hash against the URL.
// It returns 201 for a new blob and 200 if the blob already existed.
func (s *Server) handlePutBlob(w http.ResponseWriter, r *http.Request) {
	if !s.requireToken(w, r) {
		return
	}
	sha := r.PathValue("sha")
	if !manifest.ValidSHA256(sha) {
		writeError(w, http.StatusBadRequest, "sha256 must be 64 lowercase hex characters")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, s.maxBlob)
	existed, err := s.storeBlob(sha, r.Body, -1)
	switch {
	case err == nil:
	case errors.Is(err, errHashMismatch):
		writeError(w, http.StatusBadRequest, err.Error())
		return
	case isMaxBytes(err):
		writeError(w, http.StatusRequestEntityTooLarge, "blob exceeds the size limit")
		return
	default:
		s.serverError(w, err)
		return
	}
	status := http.StatusCreated
	if existed {
		status = http.StatusOK
	}
	w.WriteHeader(status)
}

// storeBlob streams body into a temp file beside the final path, verifies its
// SHA-256 (and its size, if size is not negative), and renames it into place.
// existed reports whether the blob was already present before this call.
func (s *Server) storeBlob(sha string, body io.Reader, size int64) (existed bool, err error) {
	dir := filepath.Join(s.dir, "blobs", sha[:2])
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		return false, err
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpName)
		}
	}()

	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), body)
	if err != nil {
		tmp.Close()
		return false, err
	}
	if size >= 0 && n != size {
		tmp.Close()
		return false, errSizeMismatch
	}
	if hex.EncodeToString(h.Sum(nil)) != sha {
		tmp.Close()
		return false, errHashMismatch
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}

	_, statErr := os.Stat(s.blobPath(sha))
	existed = statErr == nil
	if err := os.Rename(tmpName, s.blobPath(sha)); err != nil {
		return false, err
	}
	committed = true
	return existed, nil
}
