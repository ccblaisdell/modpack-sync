package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

const maxManifestBytes = manifest.MaxLauncherMetaBytes + 4<<20 // launcher_meta plus room for thousands of files

// PackSummary is one entry in the pack list, and the payload of the publish event.
type PackSummary struct {
	PackID        string          `json:"pack_id"`
	Name          string          `json:"name"`
	Launcher      string          `json:"launcher"`
	LatestVersion int             `json:"latest_version"`
	Note          string          `json:"note"`
	PublishedBy   string          `json:"published_by"`
	PublishedAt   time.Time       `json:"published_at"`
	Minecraft     string          `json:"minecraft"`
	Loader        manifest.Loader `json:"loader"`
}

func summarize(m manifest.Manifest) PackSummary {
	return PackSummary{
		PackID:        m.PackID,
		Name:          m.Name,
		Launcher:      m.Launcher,
		LatestVersion: m.Version,
		Note:          m.Note,
		PublishedBy:   m.PublishedBy,
		PublishedAt:   m.PublishedAt,
		Minecraft:     m.Minecraft,
		Loader:        m.Loader,
	}
}

// handleListPacks lists every pack with its latest version.
func (s *Server) handleListPacks(w http.ResponseWriter, r *http.Request) {
	entries, err := os.ReadDir(filepath.Join(s.dir, "packs"))
	if errors.Is(err, fs.ErrNotExist) {
		entries = nil
	} else if err != nil {
		s.serverError(w, err)
		return
	}
	list := []PackSummary{}
	for _, e := range entries {
		id := e.Name()
		if !e.IsDir() || !manifest.ValidPackID(id) {
			continue
		}
		n, err := s.latestVersion(id)
		if err != nil {
			s.serverError(w, err)
			return
		}
		if n == 0 {
			continue
		}
		m, err := s.readVersion(id, n)
		if err != nil {
			s.serverError(w, err)
			return
		}
		list = append(list, summarize(m))
	}
	writeJSON(w, http.StatusOK, list)
}

// VersionSummary is one entry of GET /api/packs/{id}/versions. It leaves out the
// file list, which is most of a manifest.
type VersionSummary struct {
	Version     int       `json:"version"`
	PublishedAt time.Time `json:"published_at"`
	PublishedBy string    `json:"published_by"`
	Note        string    `json:"note"`
	Files       int       `json:"files"`
}

// handleListVersions lists every version of a pack, newest first.
func (s *Server) handleListVersions(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !manifest.ValidPackID(id) {
		writeError(w, http.StatusNotFound, "no such pack")
		return
	}
	latest, err := s.latestVersion(id)
	if err != nil {
		s.serverError(w, err)
		return
	}
	out := []VersionSummary{}
	for n := latest; n >= 1; n-- {
		m, err := s.readVersion(id, n)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			s.serverError(w, err)
			return
		}
		out = append(out, VersionSummary{
			Version:     m.Version,
			PublishedAt: m.PublishedAt,
			PublishedBy: m.PublishedBy,
			Note:        m.Note,
			Files:       len(m.Files),
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// handleGetLatest serves the newest manifest of a pack.
func (s *Server) handleGetLatest(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !manifest.ValidPackID(id) {
		writeError(w, http.StatusNotFound, "no such pack")
		return
	}
	n, err := s.latestVersion(id)
	if err != nil {
		s.serverError(w, err)
		return
	}
	if n == 0 {
		writeError(w, http.StatusNotFound, "pack has no versions")
		return
	}
	s.serveVersion(w, id, n)
}

// handleGetVersion serves one manifest by version number.
func (s *Server) handleGetVersion(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !manifest.ValidPackID(id) {
		writeError(w, http.StatusNotFound, "no such pack")
		return
	}
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 1 {
		writeError(w, http.StatusBadRequest, "version must be a positive integer")
		return
	}
	s.serveVersion(w, id, n)
}

func (s *Server) serveVersion(w http.ResponseWriter, id string, n int) {
	m, err := s.readVersion(id, n)
	if errors.Is(err, fs.ErrNotExist) {
		writeError(w, http.StatusNotFound, fmt.Sprintf("no version %d", n))
		return
	}
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// handlePublish stores a new version of a pack. The client's version number is
// ignored; the server assigns latest+1 and the publish time.
func (s *Server) handlePublish(w http.ResponseWriter, r *http.Request) {
	if !s.requireToken(w, r) {
		return
	}
	id := r.PathValue("id")
	if !manifest.ValidPackID(id) {
		writeError(w, http.StatusBadRequest, "invalid pack id in URL")
		return
	}
	var m manifest.Manifest
	r.Body = http.MaxBytesReader(w, r.Body, maxManifestBytes)
	if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
		writeError(w, http.StatusBadRequest, "invalid manifest JSON: "+err.Error())
		return
	}
	if err := m.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if m.PackID != id {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("pack_id %q does not match URL %q", m.PackID, id))
		return
	}
	missing, err := s.missingBlobs(m)
	if err != nil {
		s.serverError(w, err)
		return
	}
	if len(missing) > 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error":   "upload these blobs before publishing",
			"missing": missing,
		})
		return
	}
	stored, err := s.commitVersion(m)
	if err != nil {
		s.serverError(w, err)
		return
	}
	s.recordPublished(stored)
	writeJSON(w, http.StatusCreated, stored)
	s.notify(summarize(stored))
}

// missingBlobs returns the distinct hashes referenced by m that are not stored.
func (s *Server) missingBlobs(m manifest.Manifest) ([]string, error) {
	var missing []string
	seen := make(map[string]bool, len(m.Files))
	for _, f := range m.Files {
		if seen[f.SHA256] {
			continue
		}
		seen[f.SHA256] = true
		_, err := os.Stat(s.blobPath(f.SHA256))
		switch {
		case err == nil:
		case errors.Is(err, fs.ErrNotExist):
			missing = append(missing, f.SHA256)
		default:
			return nil, err
		}
	}
	return missing, nil
}

// commitVersion assigns the next version number and writes the manifest.
// The mutex keeps two concurrent publishes from taking the same number.
func (s *Server) commitVersion(m manifest.Manifest) (manifest.Manifest, error) {
	s.publishMu.Lock()
	defer s.publishMu.Unlock()

	latest, err := s.latestVersion(m.PackID)
	if err != nil {
		return m, err
	}
	m.Version = latest + 1
	m.PublishedAt = time.Now().UTC().Truncate(time.Second)
	if m.Files == nil {
		m.Files = []manifest.File{}
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return m, err
	}
	dir := s.packDir(m.PackID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return m, err
	}
	if err := writeFileAtomic(dir, fmt.Sprintf("%d.json", m.Version), data, 0o644); err != nil {
		return m, err
	}
	return m, nil
}

// notify hands the summary to the notifier in the background, so a slow Home
// Assistant never delays the publish response.
func (s *Server) notify(p PackSummary) {
	if s.notifier == nil {
		return
	}
	go func() {
		if err := s.notifier.Published(context.Background(), p); err != nil {
			s.log.Error("publish notification failed", "pack", p.PackID, "version", p.LatestVersion, "err", err)
		}
	}()
}
