package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// unsharedDirName holds the folders of unshared packs: unshared/<id>-<unix time>/.
const unsharedDirName = "unshared"

// unsharedWindow is how long GET /api/unshared lists a pack after it was unshared,
// so PCs that were offline can still learn why the pack vanished.
const unsharedWindow = 30 * 24 * time.Hour

// UnsharedPack describes a pack that was unshared. It is one entry of
// GET /api/unshared and the payload of the packshare_unshared event.
type UnsharedPack struct {
	PackID     string    `json:"pack_id"`
	Name       string    `json:"name"`
	Launcher   string    `json:"launcher"`
	UnsharedAt time.Time `json:"unshared_at"`
}

// handleUnsharePack stops sharing a pack. Its folder moves to unshared/, and its
// blobs stay where they are, so nothing is destroyed. Publishing to the same
// pack ID later starts the pack again at version 1.
func (s *Server) handleUnsharePack(w http.ResponseWriter, r *http.Request) {
	if !s.requireToken(w, r) {
		return
	}
	id := r.PathValue("id")
	if !manifest.ValidPackID(id) {
		writeError(w, http.StatusNotFound, "no such pack")
		return
	}
	s.publishMu.Lock()
	entry, err := s.unsharePack(id, time.Now())
	s.publishMu.Unlock()
	if errors.Is(err, fs.ErrNotExist) {
		writeError(w, http.StatusNotFound, "no such pack")
		return
	}
	if err != nil {
		s.serverError(w, err)
		return
	}
	actor := actorFrom(r)
	s.logActivity(Activity{
		Kind:     kindUnshared,
		Actor:    actor,
		PackID:   id,
		PackName: entry.Name,
		Text:     fmt.Sprintf("%s unshared %s", actor, packLabel(entry.Name, id)),
	})
	writeJSON(w, http.StatusOK, entry)
	s.notifyUnshared(entry)
}

// unsharePack moves a pack's folder out of packs/. It returns an error wrapping
// fs.ErrNotExist if the pack is unknown. Callers hold publishMu.
func (s *Server) unsharePack(id string, now time.Time) (UnsharedPack, error) {
	src := s.packDir(id)
	if _, err := os.Stat(src); err != nil {
		return UnsharedPack{}, err
	}
	entry := UnsharedPack{PackID: id}
	m, found, err := latestManifestIn(src)
	if err != nil {
		return UnsharedPack{}, err
	}
	if found {
		entry.Name, entry.Launcher = m.Name, m.Launcher
	}

	root := filepath.Join(s.dir, unsharedDirName)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return UnsharedPack{}, err
	}
	// Pick a free name in the same second, in case the pack was unshared twice.
	ts := now.Unix()
	var dst string
	for {
		dst = filepath.Join(root, fmt.Sprintf("%s-%d", id, ts))
		_, err := os.Stat(dst)
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if err != nil {
			return UnsharedPack{}, err
		}
		ts++
	}
	if err := os.Rename(src, dst); err != nil {
		return UnsharedPack{}, err
	}
	entry.UnsharedAt = time.Unix(ts, 0).UTC()
	return entry, nil
}

// handleListUnshared lists the packs unshared in the last 30 days, newest first.
func (s *Server) handleListUnshared(w http.ResponseWriter, r *http.Request) {
	root := filepath.Join(s.dir, unsharedDirName)
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		entries = nil
	} else if err != nil {
		s.serverError(w, err)
		return
	}
	cutoff := time.Now().Add(-unsharedWindow)
	list := []UnsharedPack{}
	for _, e := range entries {
		entry, ok := parseUnsharedDir(e.Name())
		if !e.IsDir() || !ok || entry.UnsharedAt.Before(cutoff) {
			continue
		}
		m, found, err := latestManifestIn(filepath.Join(root, e.Name()))
		if err != nil {
			s.serverError(w, err)
			return
		}
		if found {
			entry.Name, entry.Launcher = m.Name, m.Launcher
		}
		list = append(list, entry)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].UnsharedAt.After(list[j].UnsharedAt) })
	writeJSON(w, http.StatusOK, list)
}

// parseUnsharedDir reads the pack ID and unshare time from a folder name of the
// form <id>-<unix time>. The time is the part after the last hyphen.
func parseUnsharedDir(name string) (UnsharedPack, bool) {
	i := strings.LastIndex(name, "-")
	if i < 1 {
		return UnsharedPack{}, false
	}
	ts, err := strconv.ParseInt(name[i+1:], 10, 64)
	if err != nil {
		return UnsharedPack{}, false
	}
	id := name[:i]
	if !manifest.ValidPackID(id) {
		return UnsharedPack{}, false
	}
	return UnsharedPack{PackID: id, UnsharedAt: time.Unix(ts, 0).UTC()}, true
}

// latestManifestIn loads the newest manifest in a pack folder. found is false if
// the folder has no versions.
func latestManifestIn(dir string) (m manifest.Manifest, found bool, err error) {
	n, err := latestVersionIn(dir)
	if err != nil || n == 0 {
		return manifest.Manifest{}, false, err
	}
	m, err = readVersionIn(dir, n)
	if err != nil {
		return manifest.Manifest{}, false, err
	}
	return m, true, nil
}

// notifyUnshared hands the event to the notifier in the background.
func (s *Server) notifyUnshared(p UnsharedPack) {
	if s.notifier == nil {
		return
	}
	go func() {
		if err := s.notifier.Unshared(context.Background(), p); err != nil {
			s.log.Error("unshare notification failed", "pack", p.PackID, "err", err)
		}
	}()
}
