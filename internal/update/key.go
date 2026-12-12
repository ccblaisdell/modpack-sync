package update

import (
	"crypto/ed25519"
	"encoding/base64"
)

// releasePublicKey verifies release manifests. The private half lives in the
// release maker's keychain (see tools/release); to rotate it, run keygen, replace
// this value, and ship one release signed by the old key.
const releasePublicKey = "zNWZ7HB4l+R73hL+UZ+akpeVaXqYUCcKh83xwyTP0So="

// ReleaseKey returns the public key that signs releases.
func ReleaseKey() ed25519.PublicKey {
	key, err := base64.StdEncoding.DecodeString(releasePublicKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		panic("update: releasePublicKey is not a valid Ed25519 public key")
	}
	return key
}
