package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// requestKeep is how long a publish request is kept, from when it was created.
const requestKeep = 7 * 24 * time.Hour

// Request statuses. A request starts pending, moves to publishing while its PC
// runs the publish, and ends done or failed.
const (
	requestPending    = "pending"
	requestPublishing = "publishing"
	requestDone       = "done"
	requestFailed     = "failed"
)

const maxBodyJSON = 64 << 10 // small JSON bodies: requests and patches

const (
	maxRequestNote    = 500
	maxRequestBy      = 100
	maxRequestMessage = 500
	maxRequestInstLen = 300
)

var requestIDPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)

// ShareRequest asks one PC to publish one of its instances as a pack.
type ShareRequest struct {
	ID          string    `json:"id"`
	PCID        string    `json:"pc_id"`
	Instance    string    `json:"instance"`
	Note        string    `json:"note"`
	RequestedBy string    `json:"requested_by"`
	Status      string    `json:"status"`
	Message     string    `json:"message,omitempty"`
	PackID      string    `json:"pack_id,omitempty"`
	Version     int       `json:"version,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// NewShareRequest is the body of POST /api/requests.
type NewShareRequest struct {
	PCID        string `json:"pc_id"`
	Instance    string `json:"instance"`
	Note        string `json:"note"`
	RequestedBy string `json:"requested_by"`
}

// RequestPatch is the body of PATCH /api/requests/{id}.
type RequestPatch struct {
	Status  string `json:"status"`
	Message string `json:"message"`
	PackID  string `json:"pack_id,omitempty"`
	Version int    `json:"version,omitempty"`
}

func (s *Server) requestPath(id string) string {
	return filepath.Join(s.dir, "requests", id+".json")
}

// loadRequests reads every stored request. Unreadable files are logged and skipped.
// Callers hold reqMu, or accept a slightly stale view.
func (s *Server) loadRequests() ([]ShareRequest, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir, "requests"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []ShareRequest
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.dir, "requests", e.Name()))
		if err != nil {
			return nil, err
		}
		var r ShareRequest
		if err := json.Unmarshal(data, &r); err != nil {
			s.log.Warn("skipping unreadable publish request", "file", e.Name(), "err", err)
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

func (s *Server) saveRequest(r ShareRequest) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(s.dir, "requests"), r.ID+".json", data, 0o644)
}

// pruneRequests deletes requests older than requestKeep. It runs on every write.
// Callers hold reqMu.
func (s *Server) pruneRequests(all []ShareRequest) {
	cutoff := s.now().Add(-requestKeep)
	for _, r := range all {
		if r.CreatedAt.Before(cutoff) {
			if err := os.Remove(s.requestPath(r.ID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				s.log.Warn("cannot prune publish request", "id", r.ID, "err", err)
			}
		}
	}
}

// recentRequests returns the requests created within requestKeep, newest first,
// optionally only for one PC.
func recentRequests(all []ShareRequest, now time.Time, pcID string) []ShareRequest {
	cutoff := now.Add(-requestKeep)
	out := []ShareRequest{}
	for _, r := range all {
		if r.CreatedAt.Before(cutoff) || (pcID != "" && r.PCID != pcID) {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID > out[j].ID
	})
	return out
}

func newRequestID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// handleCreateRequest queues a publish on one PC. If that PC already has a
// pending or publishing request for the same instance, that one is returned.
func (s *Server) handleCreateRequest(w http.ResponseWriter, r *http.Request) {
	if !s.requireToken(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyJSON)
	var in NewShareRequest
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request JSON: "+err.Error())
		return
	}
	in.Note = strings.TrimSpace(in.Note)
	in.RequestedBy = strings.TrimSpace(in.RequestedBy)
	if !manifest.ValidPCID(in.PCID) {
		writeError(w, http.StatusBadRequest, "pc_id must be 8 characters from a-z and 0-9")
		return
	}
	if _, err := os.Stat(s.pcPath(in.PCID)); errors.Is(err, fs.ErrNotExist) {
		writeError(w, http.StatusNotFound, "no such PC")
		return
	} else if err != nil {
		s.serverError(w, err)
		return
	}
	if !validInstanceRef(in.Instance) {
		writeError(w, http.StatusBadRequest, "instance must look like <launcher>/<name>")
		return
	}
	switch {
	case len(in.Note) > maxRequestNote:
		writeError(w, http.StatusBadRequest, fmt.Sprintf("note is longer than %d bytes", maxRequestNote))
		return
	case len(in.RequestedBy) > maxRequestBy:
		writeError(w, http.StatusBadRequest, fmt.Sprintf("requested_by is longer than %d bytes", maxRequestBy))
		return
	}

	s.reqMu.Lock()
	defer s.reqMu.Unlock()
	all, err := s.loadRequests()
	if err != nil {
		s.serverError(w, err)
		return
	}
	s.pruneRequests(all)
	for _, q := range all {
		if q.PCID == in.PCID && q.Instance == in.Instance && activeStatus(q.Status) {
			writeJSON(w, http.StatusOK, q)
			return
		}
	}
	id, err := newRequestID()
	if err != nil {
		s.serverError(w, err)
		return
	}
	now := s.now().UTC().Truncate(time.Second)
	req := ShareRequest{
		ID:          id,
		PCID:        in.PCID,
		Instance:    in.Instance,
		Note:        in.Note,
		RequestedBy: in.RequestedBy,
		Status:      requestPending,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := s.saveRequest(req); err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, req)
}

// activeStatus reports whether a request is still waiting or running.
func activeStatus(status string) bool {
	return status == requestPending || status == requestPublishing
}

// validInstanceRef checks the "<launcher>/<name>" form.
func validInstanceRef(ref string) bool {
	if len(ref) > maxRequestInstLen {
		return false
	}
	l, n, ok := strings.Cut(ref, "/")
	return ok && l != "" && n != ""
}

// handleListRequests lists requests from the last 7 days, newest first. With
// ?pc_id=, only that PC's requests.
func (s *Server) handleListRequests(w http.ResponseWriter, r *http.Request) {
	pcID := r.URL.Query().Get("pc_id")
	if pcID != "" && !manifest.ValidPCID(pcID) {
		writeError(w, http.StatusBadRequest, "pc_id must be 8 characters from a-z and 0-9")
		return
	}
	s.reqMu.Lock()
	all, err := s.loadRequests()
	s.reqMu.Unlock()
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, recentRequests(all, s.now(), pcID))
}

// handlePatchRequest updates a request's status, and on success its pack and version.
func (s *Server) handlePatchRequest(w http.ResponseWriter, r *http.Request) {
	if !s.requireToken(w, r) {
		return
	}
	id := r.PathValue("id")
	if !requestIDPattern.MatchString(id) {
		writeError(w, http.StatusNotFound, "no such request")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyJSON)
	var p RequestPatch
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request JSON: "+err.Error())
		return
	}
	switch p.Status {
	case requestPublishing, requestDone, requestFailed:
	default:
		writeError(w, http.StatusBadRequest, `status must be "publishing", "done" or "failed"`)
		return
	}
	p.Message = strings.TrimSpace(p.Message)
	switch {
	case len(p.Message) > maxRequestMessage:
		writeError(w, http.StatusBadRequest, fmt.Sprintf("message is longer than %d bytes", maxRequestMessage))
		return
	case p.PackID != "" && !manifest.ValidPackID(p.PackID):
		writeError(w, http.StatusBadRequest, "pack_id is not valid")
		return
	case p.Version < 0:
		writeError(w, http.StatusBadRequest, "version cannot be negative")
		return
	}

	s.reqMu.Lock()
	defer s.reqMu.Unlock()
	all, err := s.loadRequests()
	if err != nil {
		s.serverError(w, err)
		return
	}
	s.pruneRequests(all)
	var req *ShareRequest
	for i := range all {
		if all[i].ID == id {
			req = &all[i]
			break
		}
	}
	if req == nil {
		writeError(w, http.StatusNotFound, "no such request")
		return
	}
	req.Status = p.Status
	req.Message = p.Message
	if p.PackID != "" {
		req.PackID = p.PackID
	}
	if p.Version > 0 {
		req.Version = p.Version
	}
	req.UpdatedAt = s.now().UTC().Truncate(time.Second)
	if err := s.saveRequest(*req); err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, *req)
}
