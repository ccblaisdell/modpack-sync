package server

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const tokenFileName = "publish-token"

// loadOrCreateToken returns the publish token. A configured token is written to
// the token file so the file always reflects the active token. Otherwise the
// token is read from the file, or generated and written if the file is missing.
// The token value is never logged.
func loadOrCreateToken(dir, configured string, log *slog.Logger) (string, error) {
	path := filepath.Join(dir, tokenFileName)
	if configured != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", err
		}
		if err := writeFileAtomic(dir, tokenFileName, []byte(configured+"\n"), 0o600); err != nil {
			return "", err
		}
		log.Info("publish token set from configuration", "file", path)
		return configured, nil
	}

	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if t := strings.TrimSpace(string(data)); t != "" {
			return t, nil
		}
	case !errors.Is(err, fs.ErrNotExist):
		return "", err
	}

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := writeFileAtomic(dir, tokenFileName, []byte(token+"\n"), 0o600); err != nil {
		return "", err
	}
	log.Info("generated publish token; read it from the file to publish", "file", path)
	return token, nil
}

// authorized reports whether the request carries the publish token as a
// Bearer token. Both sides are hashed first so the comparison always covers
// the same number of bytes.
func (s *Server) authorized(r *http.Request) bool {
	scheme, tok, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	got := sha256.Sum256([]byte(strings.TrimSpace(tok)))
	return subtle.ConstantTimeCompare(got[:], s.tokenDigest[:]) == 1
}

// requireToken writes a 401 and returns false unless the request is authorized.
func (s *Server) requireToken(w http.ResponseWriter, r *http.Request) bool {
	if s.authorized(r) {
		return true
	}
	w.Header().Set("WWW-Authenticate", `Bearer realm="packshare"`)
	writeError(w, http.StatusUnauthorized, "publish token required")
	return false
}
