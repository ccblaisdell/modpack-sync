package host

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// State records which pack the host is running. Exactly one pack at a time.
type State struct {
	PackID    string    `json:"pack_id,omitempty"`
	Version   int       `json:"version,omitempty"`
	Name      string    `json:"name,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
	// World is the folder the server runs. Empty means the default, "world".
	World string `json:"world,omitempty"`
	// FailedVersion is a version that failed to start and was rolled back. It is not retried.
	FailedVersion int `json:"failed_version,omitempty"`
	// Env is the itzg environment for the running pack, without LEVEL.
	Env map[string]string `json:"env,omitempty"`
}

// LoadState reads the state file. A missing file is an empty state.
func LoadState(file string) (State, error) {
	var s State
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(b, &s)
}

// SaveState writes the state file atomically, so a crash never leaves it half written.
func SaveState(file string, s State) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), ".state-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}
