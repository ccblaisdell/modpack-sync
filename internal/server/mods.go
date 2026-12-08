package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// maxModsBytes caps one stored mod list as sent.
const maxModsBytes = 1 << 20

// maxModsEntries caps the number of entries in one mod list.
const maxModsEntries = 20000

// modsIndexFile maps each stored instance key to the mods_hash of its list. It
// lets an inventory report say which lists are already here, without reading them.
const modsIndexFile = "index.json"

// ModEntry is one entry of a stored mod list. It matches modinfo.Mod.
type ModEntry struct {
	Name     string `json:"name"`
	Version  string `json:"version,omitempty"`
	File     string `json:"file"`
	Kind     string `json:"kind"`
	Disabled bool   `json:"disabled,omitempty"`
}

// ModsBody is the body of PUT /api/pcs/{pc_id}/mods/{instance_key}, and what is
// stored and served back.
type ModsBody struct {
	ModsHash string     `json:"mods_hash"`
	Mods     []ModEntry `json:"mods"`
}

func (s *Server) pcModsDir(pcID string) string {
	return filepath.Join(s.dir, "pcs", pcID, "mods")
}

// handlePutMods stores one instance's mod list. The instance must be in the PC's
// latest inventory, so lists for vanished instances are never left behind.
func (s *Server) handlePutMods(w http.ResponseWriter, r *http.Request) {
	if !s.requireToken(w, r) {
		return
	}
	pcID, key := r.PathValue("pc_id"), r.PathValue("instance_key")
	if !manifest.ValidPCID(pcID) {
		writeError(w, http.StatusBadRequest, "pc_id must be 8 characters from a-z and 0-9")
		return
	}
	if !manifest.ValidInstanceKey(key) {
		writeError(w, http.StatusBadRequest, "instance_key must be 16 lowercase hex characters")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxModsBytes)
	var body ModsBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		if isMaxBytes(err) {
			writeError(w, http.StatusRequestEntityTooLarge, "mod list is larger than 1 MiB")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid mod list JSON: "+err.Error())
		return
	}
	if err := validateMods(&body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	rec, found, err := s.readPC(pcID)
	if err != nil {
		s.serverError(w, err)
		return
	}
	if !found || !hasInstanceKey(rec.Instances, key) {
		writeError(w, http.StatusNotFound, "that instance is not in this PC's latest inventory")
		return
	}

	data, err := json.Marshal(body)
	if err != nil {
		s.serverError(w, err)
		return
	}
	s.modsMu.Lock()
	defer s.modsMu.Unlock()
	dir := s.pcModsDir(pcID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		s.serverError(w, err)
		return
	}
	if err := writeFileAtomic(dir, key+".json", data, 0o644); err != nil {
		s.serverError(w, err)
		return
	}
	idx, err := readModsIndex(dir)
	if err != nil {
		s.serverError(w, err)
		return
	}
	idx[key] = body.ModsHash
	if err := writeModsIndex(dir, idx); err != nil {
		s.serverError(w, err)
		return
	}
	// Show the new hash in the PC record now, not only at its next inventory.
	if err := s.setRecordStoredHash(pcID, key, body.ModsHash); err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"instance_key": key,
		"mods_hash":    body.ModsHash,
		"count":        len(body.Mods),
	})
}

// handleGetMods serves one stored mod list as the PC sent it.
func (s *Server) handleGetMods(w http.ResponseWriter, r *http.Request) {
	pcID, key := r.PathValue("pc_id"), r.PathValue("instance_key")
	if !manifest.ValidPCID(pcID) || !manifest.ValidInstanceKey(key) {
		writeError(w, http.StatusNotFound, "no mod list stored for this instance")
		return
	}
	data, err := os.ReadFile(filepath.Join(s.pcModsDir(pcID), key+".json"))
	if errors.Is(err, fs.ErrNotExist) {
		writeError(w, http.StatusNotFound, "no mod list stored for this instance")
		return
	}
	if err != nil {
		s.serverError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// validateMods checks a mod list body and tidies it in place.
func validateMods(b *ModsBody) error {
	if !manifest.ValidSHA256(b.ModsHash) {
		return errors.New("mods_hash must be a SHA-256 hex digest")
	}
	if len(b.Mods) > maxModsEntries {
		return fmt.Errorf("a mod list holds at most %d entries", maxModsEntries)
	}
	if b.Mods == nil {
		b.Mods = []ModEntry{}
	}
	for i, m := range b.Mods {
		switch {
		case m.File == "" || len(m.File) > 300:
			return fmt.Errorf("mods[%d]: file is required and at most 300 characters", i)
		case len(m.Name) > 300, len(m.Version) > 100:
			return fmt.Errorf("mods[%d]: name is at most 300 characters and version at most 100", i)
		case m.Kind != "mod" && m.Kind != "resourcepack" && m.Kind != "shaderpack":
			return fmt.Errorf("mods[%d]: kind must be mod, resourcepack or shaderpack", i)
		}
	}
	return nil
}

// readPC loads one PC's stored record. found is false when the PC has not reported.
func (s *Server) readPC(id string) (PCRecord, bool, error) {
	var rec PCRecord
	data, err := os.ReadFile(s.pcPath(id))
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

// setRecordStoredHash sets ModsStoredHash on the instance with key in the PC's
// stored record. The caller holds modsMu.
func (s *Server) setRecordStoredHash(pcID, key, hash string) error {
	rec, found, err := s.readPC(pcID)
	if err != nil || !found {
		return err
	}
	for i := range rec.Instances {
		if manifest.InstanceKey(rec.Instances[i].Launcher, rec.Instances[i].Name) == key {
			rec.Instances[i].ModsStoredHash = hash
		}
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(s.dir, "pcs"), pcID+".json", data, 0o644)
}

func hasInstanceKey(insts []PCInstance, key string) bool {
	for _, in := range insts {
		if manifest.InstanceKey(in.Launcher, in.Name) == key {
			return true
		}
	}
	return false
}

// syncStoredMods runs when a PC's inventory arrives. It deletes the stored lists
// of instances that are no longer in the inventory, and sets each instance's
// ModsStoredHash to the hash of the list the server holds (empty if none).
// The caller holds modsMu.
func (s *Server) syncStoredMods(pcID string, insts []PCInstance) error {
	dir := s.pcModsDir(pcID)
	idx, err := readModsIndex(dir)
	if err != nil {
		return err
	}
	live := make(map[string]bool, len(insts))
	for i := range insts {
		key := manifest.InstanceKey(insts[i].Launcher, insts[i].Name)
		live[key] = true
		insts[i].ModsStoredHash = idx[key]
	}
	changed := false
	for key := range idx {
		if live[key] {
			continue
		}
		if err := os.Remove(filepath.Join(dir, key+".json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		delete(idx, key)
		changed = true
	}
	if changed {
		return writeModsIndex(dir, idx)
	}
	return nil
}

// readModsIndex loads the key-to-hash index of a PC's stored lists. A missing index is empty.
func readModsIndex(dir string) (map[string]string, error) {
	idx := map[string]string{}
	data, err := os.ReadFile(filepath.Join(dir, modsIndexFile))
	if errors.Is(err, fs.ErrNotExist) {
		return idx, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &idx); err != nil {
		return nil, fmt.Errorf("reading %s: %w", modsIndexFile, err)
	}
	return idx, nil
}

// writeModsIndex saves the index, creating the folder if needed.
func writeModsIndex(dir string, idx map[string]string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(idx)
	if err != nil {
		return err
	}
	return writeFileAtomic(dir, modsIndexFile, data, 0o644)
}
