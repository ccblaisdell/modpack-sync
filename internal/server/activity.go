package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/client"
	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// Activity is one entry of the activity log: who did what. It is the same shape
// the client reads from GET /api/activity.
type Activity = client.Activity

const (
	activityFileName = "activity.jsonl"
	// activityTrimAt is the line count past which the log is cut back to activityKeep.
	activityTrimAt  = 2500
	activityKeep    = 2000
	activityDefault = 200
	activityMax     = 1000
	// defaultActor names the actor when a request says nothing about itself.
	defaultActor = "someone"
)

// Kinds of activity entry.
const (
	kindPublished   = "published"
	kindUnshared    = "unshared"
	kindDescribed   = "described"
	kindCommented   = "commented"
	kindSynced      = "synced"
	kindServerPack  = "server-pack"
	kindServerState = "server-state"
)

// activityPath is the log file under the data directory.
func (s *Server) activityPath() string {
	return filepath.Join(s.dir, activityFileName)
}

// splitLines returns the non-blank lines of data.
func splitLines(data []byte) []string {
	var out []string
	for _, l := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

// scanActivity reads the log at startup. next is the id the next entry gets, and
// lines is the number of lines in the file.
func scanActivity(file string) (next int64, lines int, err error) {
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return 1, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	next = 1
	all := splitLines(data)
	for _, l := range all {
		var a Activity
		if json.Unmarshal([]byte(l), &a) == nil && a.ID >= next {
			next = a.ID + 1
		}
	}
	return next, len(all), nil
}

// recordActivity appends one entry to the log. A replica records nothing: its log
// is a copy of the primary's, and it accepts no writes anyway.
func (s *Server) recordActivity(a Activity) error {
	if s.replicaOf != "" {
		return nil
	}
	s.activityMu.Lock()
	defer s.activityMu.Unlock()

	a.ID = s.activityNext
	a.At = s.now().UTC().Truncate(time.Second)
	line, err := json.Marshal(a)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(s.activityPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	s.activityNext++
	s.activityLines++
	if s.activityLines > activityTrimAt {
		return s.trimActivityLocked()
	}
	return nil
}

// trimActivityLocked keeps only the newest activityKeep lines. The caller holds activityMu.
func (s *Server) trimActivityLocked() error {
	data, err := os.ReadFile(s.activityPath())
	if err != nil {
		return err
	}
	lines := splitLines(data)
	if len(lines) > activityKeep {
		lines = lines[len(lines)-activityKeep:]
	}
	out := []byte(strings.Join(lines, "\n") + "\n")
	if err := writeFileAtomic(s.dir, activityFileName, out, 0o644); err != nil {
		return err
	}
	s.activityLines = len(lines)
	return nil
}

// logActivity records an entry. A failure is logged and never fails the request
// that caused it, because the change itself has already happened.
func (s *Server) logActivity(a Activity) {
	if err := s.recordActivity(a); err != nil {
		s.log.Error("cannot record activity", "kind", a.Kind, "err", err)
	}
}

// readActivity returns up to limit entries, newest first.
func (s *Server) readActivity(limit int) ([]Activity, error) {
	s.activityMu.Lock()
	defer s.activityMu.Unlock()
	data, err := os.ReadFile(s.activityPath())
	if errors.Is(err, fs.ErrNotExist) {
		return []Activity{}, nil
	}
	if err != nil {
		return nil, err
	}
	lines := splitLines(data)
	out := []Activity{}
	for i := len(lines) - 1; i >= 0 && len(out) < limit; i-- {
		var a Activity
		if json.Unmarshal([]byte(lines[i]), &a) != nil {
			continue
		}
		out = append(out, a)
	}
	return out, nil
}

// handleListActivity serves GET /api/activity?limit=N, newest first.
func (s *Server) handleListActivity(w http.ResponseWriter, r *http.Request) {
	limit := activityDefault
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "limit must be a positive integer")
			return
		}
		limit = min(n, activityMax)
	}
	list, err := s.readActivity(limit)
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// mirrorActivity replaces the replica's log with the primary's newest entries.
func (s *Server) mirrorActivity(ctx context.Context, c *client.Client) error {
	list, err := c.ListActivity(ctx, activityMax)
	if err != nil {
		return fmt.Errorf("listing activity: %w", err)
	}
	// The primary sends newest first; the file keeps oldest first, as appends do.
	var buf bytes.Buffer
	next := int64(1)
	for i := len(list) - 1; i >= 0; i-- {
		line, err := json.Marshal(list[i])
		if err != nil {
			return err
		}
		buf.Write(line)
		buf.WriteByte('\n')
		next = max(next, list[i].ID+1)
	}
	s.activityMu.Lock()
	defer s.activityMu.Unlock()
	if err := writeFileAtomic(s.dir, activityFileName, buf.Bytes(), 0o644); err != nil {
		return err
	}
	s.activityLines = len(list)
	s.activityNext = next
	return nil
}

// actorFrom names the PC or host a request comes from, or "someone".
func actorFrom(r *http.Request) string {
	if a := client.CleanName(r.Header.Get(client.PCHeader)); a != "" {
		return a
	}
	return defaultActor
}

// packLabel is the pack's name, or its ID when the name is unknown.
func packLabel(name, id string) string {
	if name != "" {
		return name
	}
	return id
}

// packName returns the latest name of a pack on the server, or its ID if none is stored.
func (s *Server) packName(id string) string {
	m, found, err := latestManifestIn(s.packDir(id))
	if err != nil || !found {
		return id
	}
	return packLabel(m.Name, id)
}

// jarNames returns the base names of the .jar files under mods/.
func jarNames(files []manifest.File) map[string]bool {
	set := map[string]bool{}
	for _, f := range files {
		if strings.HasPrefix(f.Path, "mods/") && strings.HasSuffix(f.Path, ".jar") {
			set[path.Base(f.Path)] = true
		}
	}
	return set
}

// onlyIn returns the sorted names in a that are not in b.
func onlyIn(a, b map[string]bool) []string {
	var out []string
	for name := range a {
		if !b[name] {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// recordPublished logs a new version and which mod jars it adds or removes
// compared with the version before it. The first version compares with nothing.
func (s *Server) recordPublished(stored manifest.Manifest) {
	var prev manifest.Manifest
	if stored.Version > 1 {
		p, err := s.readVersion(stored.PackID, stored.Version-1)
		if err != nil {
			s.log.Warn("activity: previous version unreadable", "pack", stored.PackID, "err", err)
		} else {
			prev = p
		}
	}
	now, before := jarNames(stored.Files), jarNames(prev.Files)
	actor := client.CleanName(stored.PublishedBy)
	if actor == "" {
		actor = defaultActor
	}
	text := fmt.Sprintf("%s published %s v%d", actor, packLabel(stored.Name, stored.PackID), stored.Version)
	if stored.Note != "" {
		text += ": " + stored.Note
	}
	s.logActivity(Activity{
		Kind:     kindPublished,
		Actor:    actor,
		PackID:   stored.PackID,
		PackName: stored.Name,
		Version:  stored.Version,
		Text:     text,
		Added:    onlyIn(now, before),
		Removed:  onlyIn(before, now),
	})
}

// recordSynced logs each pack instance that a PC now has at a higher installed
// version than in its previous report, or has newly with a version. prev is the
// PC's previous record, or the zero value if it had none.
func (s *Server) recordSynced(prev, rec PCRecord) {
	before := make(map[string]PCInstance, len(prev.Instances))
	for _, in := range prev.Instances {
		before[manifest.InstanceKey(in.Launcher, in.Name)] = in
	}
	for _, in := range rec.Instances {
		if in.PackID == "" || in.InstalledVersion <= 0 {
			continue
		}
		was := 0
		if p, ok := before[manifest.InstanceKey(in.Launcher, in.Name)]; ok && p.PackID == in.PackID {
			was = p.InstalledVersion
		}
		if in.InstalledVersion <= was {
			continue
		}
		name := s.packName(in.PackID)
		s.logActivity(Activity{
			Kind:     kindSynced,
			Actor:    rec.PCName,
			PC:       rec.PCName,
			PackID:   in.PackID,
			PackName: name,
			Version:  in.InstalledVersion,
			Text:     fmt.Sprintf("%s v%d synced to %s", name, in.InstalledVersion, rec.PCName),
		})
	}
}

// recordHostChanges logs a host that started or stopped running, and a host
// that now runs a different pack, version or world. prev is the host's previous
// record, or the zero value. A report that clears the pack is not logged as a
// pack change, because there is no pack to name.
func (s *Server) recordHostChanges(prev, rec HostRecord) {
	if prev.State != rec.State && (prev.State == "running" || rec.State == "running") {
		text := rec.Name + " stopped"
		if rec.State == "running" {
			text = rec.Name + " started"
		}
		s.logActivity(Activity{Kind: kindServerState, Actor: rec.Name, Host: rec.Name, Text: text})
	}
	if rec.PackID == "" || (rec.PackID == prev.PackID && rec.Version == prev.Version && rec.World == prev.World) {
		return
	}
	name := packLabel(rec.PackName, rec.PackID)
	text := fmt.Sprintf("%s is now running %s", rec.Name, name)
	if rec.Version > 0 {
		text += fmt.Sprintf(" v%d", rec.Version)
	}
	if rec.World != "" {
		text += " with world " + rec.World
	}
	s.logActivity(Activity{
		Kind:     kindServerPack,
		Actor:    rec.Name,
		Host:     rec.Name,
		PackID:   rec.PackID,
		PackName: rec.PackName,
		Version:  rec.Version,
		Text:     text,
	})
}
