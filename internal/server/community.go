package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ccblaisdell/modpack-sync/internal/client"
	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

const (
	// communityFileName holds a shared pack's description and comments, under packs/<id>/.
	communityFileName = "community.json"
	maxDescriptionLen = 4000 // characters (runes)
	maxCommentLen     = 1000 // characters (runes)
)

var (
	errNoPack    = errors.New("no such pack")
	errNoComment = errors.New("no such comment")
)

// Description is a pack's free-text description. It is empty (and At is nil)
// until someone sets one, and cleared again when the text is blank.
type Description struct {
	Text string     `json:"text"`
	By   string     `json:"by"`
	At   *time.Time `json:"at"`
}

// Comment is one comment on a pack.
type Comment struct {
	ID     int64     `json:"id"`
	Author string    `json:"author"`
	Text   string    `json:"text"`
	At     time.Time `json:"at"`
}

// Community is the payload of GET /api/packs/{id}/community: the description and
// the comments, oldest first.
type Community struct {
	Description Description `json:"description"`
	Comments    []Comment   `json:"comments"`
}

// communityFile is what is stored in community.json. NextCommentID is the id the
// next comment gets, so ids are never reused after a delete.
type communityFile struct {
	Community
	NextCommentID int64 `json:"next_comment_id"`
}

// ChangeItem is a mod, resource pack or shader pack added or removed in a version.
type ChangeItem struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// ChangeUpdate is a mod whose file changed between two versions.
type ChangeUpdate struct {
	Name string `json:"name"`
	From string `json:"from"`
	To   string `json:"to"`
}

// ChangelogEntry describes one version compared with the version before it.
// The first stored version has Initial set and no lists.
type ChangelogEntry struct {
	Version      int            `json:"version"`
	PublishedAt  time.Time      `json:"published_at"`
	PublishedBy  string         `json:"published_by"`
	Note         string         `json:"note"`
	Initial      bool           `json:"initial"`
	TotalFiles   int            `json:"total_files"`
	Added        []ChangeItem   `json:"added"`
	Removed      []ChangeItem   `json:"removed"`
	Updated      []ChangeUpdate `json:"updated"`
	OtherChanged int            `json:"other_changed"`
}

func (s *Server) communityPath(id string) string {
	return filepath.Join(s.packDir(id), communityFileName)
}

// readCommunityFile loads a pack's community file. A missing file is an empty one.
func readCommunityFile(file string) (communityFile, error) {
	var cf communityFile
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		cf.Comments = []Comment{}
		return cf, nil
	}
	if err != nil {
		return cf, err
	}
	if err := json.Unmarshal(data, &cf); err != nil {
		return cf, err
	}
	if cf.Comments == nil {
		cf.Comments = []Comment{}
	}
	return cf, nil
}

func (s *Server) writeCommunity(id string, cf communityFile) error {
	if cf.Comments == nil {
		cf.Comments = []Comment{}
	}
	data, err := json.MarshalIndent(cf, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(s.packDir(id), communityFileName, data, 0o644)
}

// updateCommunity runs fn on a pack's community file and stores the result. It
// returns errNoPack if the pack has no versions. publishMu is held as well, so an
// unshare cannot move the pack folder in the middle of the write.
func (s *Server) updateCommunity(id string, fn func(*communityFile) error) error {
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	s.communityMu.Lock()
	defer s.communityMu.Unlock()

	n, err := s.latestVersion(id)
	if err != nil {
		return err
	}
	if n == 0 {
		return errNoPack
	}
	cf, err := readCommunityFile(s.communityPath(id))
	if err != nil {
		return err
	}
	if err := fn(&cf); err != nil {
		return err
	}
	return s.writeCommunity(id, cf)
}

// decodeSmallJSON reads a small JSON request body into v. It writes the error
// response and returns false if the body is too large or not valid JSON.
func decodeSmallJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyJSON)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		if isMaxBytes(err) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body is too large")
			return false
		}
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return false
	}
	return true
}

// authorOf is the cleaned author sent in a body, or the request's PC name.
func authorOf(r *http.Request, raw string) string {
	if a := client.CleanName(raw); a != "" {
		return a
	}
	return actorFrom(r)
}

// handleGetCommunity serves a pack's description and comments.
func (s *Server) handleGetCommunity(w http.ResponseWriter, r *http.Request) {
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
		writeError(w, http.StatusNotFound, "no such pack")
		return
	}
	cf, err := readCommunityFile(s.communityPath(id))
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cf.Community)
}

// handlePutDescription sets a pack's description. Blank text clears it.
func (s *Server) handlePutDescription(w http.ResponseWriter, r *http.Request) {
	if !s.requireToken(w, r) {
		return
	}
	id := r.PathValue("id")
	if !manifest.ValidPackID(id) {
		writeError(w, http.StatusNotFound, "no such pack")
		return
	}
	var body struct {
		Text   string `json:"text"`
		Author string `json:"author"`
	}
	if !decodeSmallJSON(w, r, &body) {
		return
	}
	text := strings.TrimSpace(body.Text)
	if utf8.RuneCountInString(text) > maxDescriptionLen {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("description is longer than %d characters", maxDescriptionLen))
		return
	}
	actor := authorOf(r, body.Author)
	now := s.now().UTC().Truncate(time.Second)

	var desc Description
	err := s.updateCommunity(id, func(cf *communityFile) error {
		if text == "" {
			cf.Description = Description{}
		} else {
			cf.Description = Description{Text: text, By: actor, At: &now}
		}
		desc = cf.Description
		return nil
	})
	if errors.Is(err, errNoPack) {
		writeError(w, http.StatusNotFound, "no such pack")
		return
	}
	if err != nil {
		s.serverError(w, err)
		return
	}
	name := s.packName(id)
	s.logActivity(Activity{
		Kind:     kindDescribed,
		Actor:    actor,
		PackID:   id,
		PackName: name,
		Text:     fmt.Sprintf("%s updated the description of %s", actor, name),
	})
	writeJSON(w, http.StatusOK, desc)
}

// handlePostComment adds a comment to a pack.
func (s *Server) handlePostComment(w http.ResponseWriter, r *http.Request) {
	if !s.requireToken(w, r) {
		return
	}
	id := r.PathValue("id")
	if !manifest.ValidPackID(id) {
		writeError(w, http.StatusNotFound, "no such pack")
		return
	}
	var body struct {
		Text   string `json:"text"`
		Author string `json:"author"`
	}
	if !decodeSmallJSON(w, r, &body) {
		return
	}
	text := strings.TrimSpace(body.Text)
	if n := utf8.RuneCountInString(text); n == 0 || n > maxCommentLen {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("comment must be 1 to %d characters", maxCommentLen))
		return
	}
	actor := authorOf(r, body.Author)
	now := s.now().UTC().Truncate(time.Second)

	var c Comment
	err := s.updateCommunity(id, func(cf *communityFile) error {
		next := max(cf.NextCommentID, 1)
		c = Comment{ID: next, Author: actor, Text: text, At: now}
		cf.Comments = append(cf.Comments, c)
		cf.NextCommentID = next + 1
		return nil
	})
	if errors.Is(err, errNoPack) {
		writeError(w, http.StatusNotFound, "no such pack")
		return
	}
	if err != nil {
		s.serverError(w, err)
		return
	}
	name := s.packName(id)
	s.logActivity(Activity{
		Kind:     kindCommented,
		Actor:    actor,
		PackID:   id,
		PackName: name,
		Text:     fmt.Sprintf("%s commented on %s", actor, name),
	})
	writeJSON(w, http.StatusCreated, c)
}

// handleDeleteComment removes one comment from a pack.
func (s *Server) handleDeleteComment(w http.ResponseWriter, r *http.Request) {
	if !s.requireToken(w, r) {
		return
	}
	id := r.PathValue("id")
	if !manifest.ValidPackID(id) {
		writeError(w, http.StatusNotFound, "no such pack")
		return
	}
	cid, err := strconv.ParseInt(r.PathValue("cid"), 10, 64)
	if err != nil || cid < 1 {
		writeError(w, http.StatusNotFound, "no such comment")
		return
	}
	err = s.updateCommunity(id, func(cf *communityFile) error {
		for i, c := range cf.Comments {
			if c.ID == cid {
				cf.Comments = append(cf.Comments[:i], cf.Comments[i+1:]...)
				return nil
			}
		}
		return errNoComment
	})
	switch {
	case errors.Is(err, errNoPack):
		writeError(w, http.StatusNotFound, "no such pack")
	case errors.Is(err, errNoComment):
		writeError(w, http.StatusNotFound, "no such comment")
	case err != nil:
		s.serverError(w, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// handleGetChangelog serves the per-version changelog of a pack, newest first.
func (s *Server) handleGetChangelog(w http.ResponseWriter, r *http.Request) {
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
	if latest == 0 {
		writeError(w, http.StatusNotFound, "no such pack")
		return
	}
	var versions []manifest.Manifest
	for n := 1; n <= latest; n++ {
		m, err := s.readVersion(id, n)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			s.serverError(w, err)
			return
		}
		versions = append(versions, m)
	}
	writeJSON(w, http.StatusOK, changelog(versions))
}

// changelog builds one entry per version, newest first. versions is oldest first.
func changelog(versions []manifest.Manifest) []ChangelogEntry {
	out := make([]ChangelogEntry, 0, len(versions))
	for i := len(versions) - 1; i >= 0; i-- {
		var prev *manifest.Manifest
		if i > 0 {
			prev = &versions[i-1]
		}
		out = append(out, changelogEntry(versions[i], prev))
	}
	return out
}

// changelogEntry compares a version with the one before it. prev is nil for the
// first stored version.
func changelogEntry(m manifest.Manifest, prev *manifest.Manifest) ChangelogEntry {
	e := ChangelogEntry{
		Version:     m.Version,
		PublishedAt: m.PublishedAt,
		PublishedBy: m.PublishedBy,
		Note:        m.Note,
		Initial:     prev == nil,
		TotalFiles:  len(m.Files),
		Added:       []ChangeItem{},
		Removed:     []ChangeItem{},
		Updated:     []ChangeUpdate{},
	}
	if prev == nil {
		return e
	}
	now, before := modFiles(m), modFiles(*prev)
	for key, c := range now {
		p, ok := before[key]
		switch {
		case !ok:
			e.Added = append(e.Added, ChangeItem{Name: c.name, Version: c.version})
		case p.sha != c.sha:
			e.Updated = append(e.Updated, ChangeUpdate{Name: c.name, From: p.version, To: c.version})
		}
	}
	for key, p := range before {
		if _, ok := now[key]; !ok {
			e.Removed = append(e.Removed, ChangeItem{Name: p.name, Version: p.version})
		}
	}
	sort.Slice(e.Added, func(i, j int) bool { return lessItem(e.Added[i], e.Added[j]) })
	sort.Slice(e.Removed, func(i, j int) bool { return lessItem(e.Removed[i], e.Removed[j]) })
	sort.Slice(e.Updated, func(i, j int) bool { return e.Updated[i].Name < e.Updated[j].Name })

	nowOther, beforeOther := otherFiles(m), otherFiles(*prev)
	for p, sha := range nowOther {
		if old, ok := beforeOther[p]; !ok || old != sha {
			e.OtherChanged++
		}
	}
	for p := range beforeOther {
		if _, ok := nowOther[p]; !ok {
			e.OtherChanged++
		}
	}
	return e
}

func lessItem(a, b ChangeItem) bool {
	if a.Name != b.Name {
		return a.Name < b.Name
	}
	return a.Version < b.Version
}

// modDirs are the folders whose top-level files are mods, resource packs and shader packs.
var modDirs = []string{"mods/", "resourcepacks/", "shaderpacks/"}

// isModFile reports whether p is a file directly inside one of modDirs.
func isModFile(p string) bool {
	for _, d := range modDirs {
		if rest, ok := strings.CutPrefix(p, d); ok {
			return rest != "" && !strings.Contains(rest, "/")
		}
	}
	return false
}

// versionSuffix matches the version part of a file name stem, such as "-0.5.3+mc1.20.1".
var versionSuffix = regexp.MustCompile(`[-_+ ]v?\d.*$`)

// modRef is one mod-like file as it appears in one version.
type modRef struct {
	name    string // file name stem without the version suffix
	version string // the version suffix, or "" if there is none
	sha     string
}

// fileIdentity returns the key that matches a file across versions, and its
// display name and version. The key is the Modrinth or CurseForge project when
// the manifest records one, else the lowercased name stem.
func fileIdentity(f manifest.File) (key, name, version string) {
	stem := path.Base(f.Path)
	stem = strings.TrimSuffix(stem, ".disabled")
	stem = strings.TrimSuffix(strings.TrimSuffix(stem, ".jar"), ".zip")
	name = stem
	if loc := versionSuffix.FindStringIndex(stem); loc != nil && loc[0] > 0 {
		name = stem[:loc[0]]
		version = strings.TrimPrefix(strings.TrimLeft(stem[loc[0]:], "-_+ "), "v")
	}
	key = strings.ToLower(name)
	if f.Source != nil {
		if m := f.Source.Modrinth; m != nil && m.Project != "" {
			key = "modrinth:" + m.Project
		} else if c := f.Source.CurseForge; c != nil && c.Project != 0 {
			key = "curseforge:" + strconv.FormatInt(c.Project, 10)
		}
	}
	return key, name, version
}

// modFiles maps the identity key of each mod-like file in m to its details. If
// two files share a key, the first one in the manifest is kept.
func modFiles(m manifest.Manifest) map[string]modRef {
	out := map[string]modRef{}
	for _, f := range m.Files {
		if !isModFile(f.Path) {
			continue
		}
		key, name, version := fileIdentity(f)
		if _, dup := out[key]; dup {
			continue
		}
		out[key] = modRef{name: name, version: version, sha: f.SHA256}
	}
	return out
}

// otherFiles maps the path of each non-mod file in m (configs and the like) to its sha256.
func otherFiles(m manifest.Manifest) map[string]string {
	out := map[string]string{}
	for _, f := range m.Files {
		if !isModFile(f.Path) {
			out[f.Path] = f.SHA256
		}
	}
	return out
}
