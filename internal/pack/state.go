package pack

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// StateFile is the marker file in each pack instance.
const StateFile = ".packshare.json"

// State records which pack an instance belongs to, the version applied, and the
// files this tool put there (path to sha256). Only managed files may be deleted.
type State struct {
	PackID  string            `json:"pack_id"`
	Version int               `json:"version"`
	Managed map[string]string `json:"managed"`
}

// ReadState loads the marker file of an instance. ok is false if there is none.
func ReadState(dir string) (st State, ok bool, err error) {
	data, err := os.ReadFile(filepath.Join(dir, StateFile))
	if errors.Is(err, fs.ErrNotExist) {
		return State{}, false, nil
	}
	if err != nil {
		return State{}, false, err
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return State{}, false, err
	}
	if st.Managed == nil {
		st.Managed = map[string]string{}
	}
	return st, true, nil
}

func writeState(dir string, st State) error {
	if st.Managed == nil {
		st.Managed = map[string]string{}
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, StateFile), append(data, '\n'), 0o644)
}
