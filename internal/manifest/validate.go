package manifest

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
)

var (
	packIDPattern = regexp.MustCompile(`^[a-z0-9-]{3,40}$`)
	pcIDPattern   = regexp.MustCompile(`^[a-z0-9]{8}$`)
	sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ValidPCID reports whether id is a legal PC ID: eight characters from a-z and 0-9.
func ValidPCID(id string) bool {
	return pcIDPattern.MatchString(id)
}

// ValidPackID reports whether id is a legal pack ID.
func ValidPackID(id string) bool {
	return packIDPattern.MatchString(id)
}

// ValidSHA256 reports whether s is a lowercase hex SHA-256 digest.
func ValidSHA256(s string) bool {
	return sha256Pattern.MatchString(s)
}

// ValidatePath checks that p is a safe relative path under a synced root
// (or is options.txt).
func ValidatePath(p string) error {
	switch {
	case p == "":
		return errors.New("empty path")
	case strings.Contains(p, `\`):
		return fmt.Errorf("%q: backslashes are not allowed", p)
	case strings.HasPrefix(p, "/"):
		return fmt.Errorf("%q: absolute paths are not allowed", p)
	case strings.Contains(p, ".."):
		return fmt.Errorf("%q: '..' is not allowed", p)
	case path.Clean(p) != p:
		return fmt.Errorf("%q: not a clean relative path", p)
	case p == OptionsFile:
		return nil
	}
	for _, root := range SyncedRoots {
		if strings.HasPrefix(p, root+"/") {
			return nil
		}
	}
	return fmt.Errorf("%q: not under a synced root", p)
}

// Validate checks everything a client may send in a manifest. It does not look
// at Version or PublishedAt, which the server assigns on publish.
func (m Manifest) Validate() error {
	var errs []error
	if !ValidPackID(m.PackID) {
		errs = append(errs, fmt.Errorf("pack_id %q must match ^[a-z0-9-]{3,40}$", m.PackID))
	}
	if m.Launcher != LauncherModrinth && m.Launcher != LauncherCurseForge {
		errs = append(errs, fmt.Errorf("launcher %q must be %q or %q", m.Launcher, LauncherModrinth, LauncherCurseForge))
	}
	if len(m.LauncherMeta) > 0 {
		if len(m.LauncherMeta) > MaxLauncherMetaBytes {
			errs = append(errs, fmt.Errorf("launcher_meta is %d bytes, the limit is %d", len(m.LauncherMeta), MaxLauncherMetaBytes))
		} else if !json.Valid(m.LauncherMeta) {
			errs = append(errs, errors.New("launcher_meta must be valid JSON"))
		}
	}
	seen := make(map[string]bool, len(m.Files))
	for i, f := range m.Files {
		if err := ValidatePath(f.Path); err != nil {
			errs = append(errs, fmt.Errorf("files[%d]: %w", i, err))
		}
		if seen[f.Path] {
			errs = append(errs, fmt.Errorf("files[%d]: duplicate path %q", i, f.Path))
		}
		seen[f.Path] = true
		if !ValidSHA256(f.SHA256) {
			errs = append(errs, fmt.Errorf("files[%d]: sha256 must be 64 lowercase hex characters", i))
		}
		if f.Size < 0 {
			errs = append(errs, fmt.Errorf("files[%d]: size must not be negative", i))
		}
	}
	return errors.Join(errs...)
}
