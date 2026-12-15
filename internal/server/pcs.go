package server

import (
	"encoding/json"
	"errors"
	"fmt"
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
	maxPCBytes     = 2 << 20 // one PC's inventory, as sent
	maxPCInstances = 2000
	maxPCName      = 100
	maxPCField     = 64
)

// PCInstance is one instance on a PC, as the PC reports it.
type PCInstance struct {
	Launcher         string    `json:"launcher"`
	Name             string    `json:"name"`
	Minecraft        string    `json:"minecraft"`
	Loader           string    `json:"loader"`
	LoaderVersion    string    `json:"loader_version"`
	PackID           string    `json:"pack_id,omitempty"`
	InstalledVersion int       `json:"installed_version,omitempty"`
	Modified         time.Time `json:"modified"`
	ModsCount        int       `json:"mods_count"`
	// ModsHash is the SHA-256 of the instance's mod list as the PC holds it.
	ModsHash string `json:"mods_hash,omitempty"`
	// ModsStoredHash is set by the server: the mods_hash of the list it stores
	// for this instance, or empty if it has none. The PC sends its own value as "".
	ModsStoredHash string     `json:"mods_stored_hash,omitempty"`
	LastPlayed     *time.Time `json:"last_played,omitempty"`
	Created        *time.Time `json:"created,omitempty"`
	Worlds         int        `json:"worlds"`
	SizeBytes      int64      `json:"size_bytes"`
	MemoryMB       int        `json:"memory_mb,omitempty"`
}

// PCReport is the body of PUT /api/pcs/{pc_id}.
type PCReport struct {
	PCName     string       `json:"pc_name"`
	AppVersion string       `json:"app_version"`
	Instances  []PCInstance `json:"instances"`
}

// PCRecord is one entry of GET /api/pcs. It is stored as pcs/<pc_id>.json.
type PCRecord struct {
	PCID       string       `json:"pc_id"`
	PCName     string       `json:"pc_name"`
	LastSeen   time.Time    `json:"last_seen"`
	AppVersion string       `json:"app_version"`
	Instances  []PCInstance `json:"instances"`
}

func (s *Server) pcPath(id string) string {
	return filepath.Join(s.dir, "pcs", id+".json")
}

// handlePutPC stores a PC's inventory and marks it as seen now.
func (s *Server) handlePutPC(w http.ResponseWriter, r *http.Request) {
	if !s.requireToken(w, r) {
		return
	}
	id := r.PathValue("pc_id")
	if !manifest.ValidPCID(id) {
		writeError(w, http.StatusBadRequest, "pc_id must be 8 characters from a-z and 0-9")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPCBytes)
	var rep PCReport
	if err := json.NewDecoder(r.Body).Decode(&rep); err != nil {
		if isMaxBytes(err) {
			writeError(w, http.StatusRequestEntityTooLarge, "inventory is larger than 2 MiB")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid inventory JSON: "+err.Error())
		return
	}
	if err := validatePCReport(&rep); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	rec := PCRecord{
		PCID:       id,
		PCName:     rep.PCName,
		LastSeen:   s.now().UTC().Truncate(time.Second),
		AppVersion: rep.AppVersion,
		Instances:  rep.Instances,
	}
	// The record and the stored lists change together, under modsMu.
	s.modsMu.Lock()
	defer s.modsMu.Unlock()
	prev, _, err := s.readPC(id)
	if err != nil {
		s.log.Warn("activity: previous PC record unreadable", "pc", id, "err", err)
	}
	if err := s.syncStoredMods(id, rec.Instances); err != nil {
		s.serverError(w, err)
		return
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		s.serverError(w, err)
		return
	}
	if err := writeFileAtomic(filepath.Join(s.dir, "pcs"), id+".json", data, 0o644); err != nil {
		s.serverError(w, err)
		return
	}
	s.recordSynced(prev, rec)
	writeJSON(w, http.StatusOK, rec)
}

// validatePCReport checks and tidies an inventory in place.
func validatePCReport(rep *PCReport) error {
	rep.PCName = strings.TrimSpace(rep.PCName)
	rep.AppVersion = strings.TrimSpace(rep.AppVersion)
	switch {
	case rep.PCName == "":
		return errors.New("pc_name is required")
	case len(rep.PCName) > maxPCName:
		return fmt.Errorf("pc_name is longer than %d characters", maxPCName)
	case len(rep.AppVersion) > maxPCField:
		return fmt.Errorf("app_version is longer than %d characters", maxPCField)
	case len(rep.Instances) > maxPCInstances:
		return fmt.Errorf("at most %d instances are allowed", maxPCInstances)
	}
	if rep.Instances == nil {
		rep.Instances = []PCInstance{}
	}
	for i, in := range rep.Instances {
		switch {
		case in.Launcher == "" || len(in.Launcher) > maxPCField:
			return fmt.Errorf("instances[%d]: launcher is required and at most %d characters", i, maxPCField)
		case in.Name == "" || len(in.Name) > 200:
			return fmt.Errorf("instances[%d]: name is required and at most 200 characters", i)
		case len(in.Minecraft) > maxPCField, len(in.Loader) > maxPCField, len(in.LoaderVersion) > maxPCField:
			return fmt.Errorf("instances[%d]: a version field is longer than %d characters", i, maxPCField)
		case in.PackID != "" && !manifest.ValidPackID(in.PackID):
			return fmt.Errorf("instances[%d]: pack_id is not valid", i)
		case in.ModsCount < 0, in.InstalledVersion < 0, in.Worlds < 0, in.SizeBytes < 0, in.MemoryMB < 0:
			return fmt.Errorf("instances[%d]: counts and sizes cannot be negative", i)
		case in.ModsHash != "" && !manifest.ValidSHA256(in.ModsHash):
			return fmt.Errorf("instances[%d]: mods_hash is not a SHA-256 digest", i)
		}
	}
	return nil
}

// handleListPCs lists every PC that has reported, by name.
func (s *Server) handleListPCs(w http.ResponseWriter, r *http.Request) {
	entries, err := os.ReadDir(filepath.Join(s.dir, "pcs"))
	if errors.Is(err, fs.ErrNotExist) {
		entries = nil
	} else if err != nil {
		s.serverError(w, err)
		return
	}
	list := []PCRecord{}
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if e.IsDir() || !ok || !manifest.ValidPCID(id) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.dir, "pcs", e.Name()))
		if err != nil {
			s.serverError(w, err)
			return
		}
		var rec PCRecord
		if err := json.Unmarshal(data, &rec); err != nil {
			s.log.Warn("skipping unreadable PC record", "file", e.Name(), "err", err)
			continue
		}
		list = append(list, rec)
	}
	sort.Slice(list, func(i, j int) bool {
		a, b := strings.ToLower(list[i].PCName), strings.ToLower(list[j].PCName)
		if a != b {
			return a < b
		}
		return list[i].PCID < list[j].PCID
	})
	writeJSON(w, http.StatusOK, list)
}
