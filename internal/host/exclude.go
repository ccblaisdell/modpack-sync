package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
)

// Excludes lists files that are left out of the server copy of a pack, for
// example client-only mods. Each entry is a path relative to the data directory,
// and may use path.Match wildcards such as "mods/shader-*.jar".
type Excludes struct {
	Paths []string `json:"paths"`
}

// LoadExcludes reads an excludes file. A missing file means nothing is excluded.
func LoadExcludes(file string) (Excludes, error) {
	var ex Excludes
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return ex, nil
	}
	if err != nil {
		return ex, err
	}
	if err := json.Unmarshal(b, &ex); err != nil {
		return ex, fmt.Errorf("%s: %w", file, err)
	}
	for _, p := range ex.Paths {
		if _, err := path.Match(p, ""); err != nil {
			return ex, fmt.Errorf("%s: bad pattern %q: %w", file, p, err)
		}
	}
	return ex, nil
}

// Matches reports whether rel (a slash-separated path inside the data directory)
// is excluded.
func (e Excludes) Matches(rel string) bool {
	for _, p := range e.Paths {
		if ok, _ := path.Match(p, rel); ok {
			return true
		}
	}
	return false
}
