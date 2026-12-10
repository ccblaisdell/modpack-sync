package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
)

var instanceKeyPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)

// InstanceKey is the short name a PC's instance has on the server: the first 16
// hex digits of sha256(launcher + "/" + name). It names the stored mod list.
func InstanceKey(launcher, name string) string {
	sum := sha256.Sum256([]byte(launcher + "/" + name))
	return hex.EncodeToString(sum[:])[:16]
}

// ValidInstanceKey reports whether key has the form InstanceKey returns.
func ValidInstanceKey(key string) bool {
	return instanceKeyPattern.MatchString(key)
}
