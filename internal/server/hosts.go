package server

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

const (
	maxHostBytes = 16 << 10
	maxHostName  = 60
	maxHostURL   = 200
	maxHostError = 500
)

// HostReport is the body of PUT /api/hosts/{host_id}: a Minecraft host's own status.
// URL is where PC apps reach the host's API.
type HostReport struct {
	Name      string `json:"name"`
	URL       string `json:"url"`
	State     string `json:"state"`
	Busy      string `json:"busy,omitempty"`
	LastError string `json:"last_error,omitempty"`
	PackID    string `json:"pack_id,omitempty"`
	Version   int    `json:"version,omitempty"`
	PackName  string `json:"pack_name,omitempty"`
	World     string `json:"world,omitempty"`
}

// HostRecord is one entry of GET /api/hosts. It is stored as hosts/<host_id>.json.
type HostRecord struct {
	HostID   string    `json:"host_id"`
	LastSeen time.Time `json:"last_seen"`
	HostReport
}

func (s *Server) hostPath(id string) string {
	return filepath.Join(s.dir, "hosts", id+".json")
}

// handlePutHost stores a host's status and marks it as seen now.
func (s *Server) handlePutHost(w http.ResponseWriter, r *http.Request) {
	if !s.requireToken(w, r) {
		return
	}
	id := r.PathValue("host_id")
	if !manifest.ValidPackID(id) {
		writeError(w, http.StatusBadRequest, "host_id must be 3-40 characters from a-z, 0-9 and -")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxHostBytes)
	var rep HostReport
	if err := json.NewDecoder(r.Body).Decode(&rep); err != nil {
		if isMaxBytes(err) {
			writeError(w, http.StatusRequestEntityTooLarge, "host report is larger than 16 KiB")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid host report JSON: "+err.Error())
		return
	}
	if err := validateHostReport(&rep); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	rec := HostRecord{HostID: id, LastSeen: s.now().UTC().Truncate(time.Second), HostReport: rep}
	s.hostMu.Lock()
	defer s.hostMu.Unlock()
	prev, _, err := s.readHost(id)
	if err != nil {
		s.log.Warn("activity: previous host record unreadable", "host", id, "err", err)
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		s.serverError(w, err)
		return
	}
	if err := writeFileAtomic(filepath.Join(s.dir, "hosts"), id+".json", data, 0o644); err != nil {
		s.serverError(w, err)
		return
	}
	s.recordHostChanges(prev, rec)
	writeJSON(w, http.StatusOK, rec)
}

// readHost loads one host's stored record. found is false when the host has not reported.
func (s *Server) readHost(id string) (HostRecord, bool, error) {
	var rec HostRecord
	data, err := os.ReadFile(s.hostPath(id))
	if errors.Is(err, fs.ErrNotExist) {
		return rec, false, nil
	}
	if err != nil {
		return rec, false, err
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		return rec, false, err
	}
	return rec, true, nil
}

func validateHostReport(rep *HostReport) error {
	rep.Name = strings.TrimSpace(rep.Name)
	if rep.Name == "" || len(rep.Name) > maxHostName {
		return errors.New("name must be 1-60 characters")
	}
	if !strings.HasPrefix(rep.URL, "http://") && !strings.HasPrefix(rep.URL, "https://") {
		return errors.New("url must start with http:// or https://")
	}
	if len(rep.URL) > maxHostURL {
		return errors.New("url is too long")
	}
	if len(rep.State) > 20 || len(rep.Busy) > 40 || len(rep.PackName) > maxHostName {
		return errors.New("state, busy or pack_name is too long")
	}
	if len(rep.LastError) > maxHostError {
		rep.LastError = rep.LastError[:maxHostError]
	}
	if rep.PackID != "" && !manifest.ValidPackID(rep.PackID) {
		return errors.New("pack_id is not valid")
	}
	if rep.Version < 0 {
		return errors.New("version must not be negative")
	}
	return nil
}

// handleListHosts lists every host that has reported, by name.
func (s *Server) handleListHosts(w http.ResponseWriter, r *http.Request) {
	entries, err := os.ReadDir(filepath.Join(s.dir, "hosts"))
	if errors.Is(err, fs.ErrNotExist) {
		entries = nil
	} else if err != nil {
		s.serverError(w, err)
		return
	}
	list := []HostRecord{}
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if e.IsDir() || !ok || !manifest.ValidPackID(id) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.dir, "hosts", e.Name()))
		if err != nil {
			s.serverError(w, err)
			return
		}
		var rec HostRecord
		if err := json.Unmarshal(data, &rec); err != nil {
			s.log.Warn("skipping unreadable host record", "file", e.Name(), "err", err)
			continue
		}
		list = append(list, rec)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].HostID < list[j].HostID })
	writeJSON(w, http.StatusOK, list)
}
