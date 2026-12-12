// Command release holds the release signing key and signs release manifests.
//
//	go run ./tools/release keygen          make the key, keep the private half in the macOS keychain
//	go run ./tools/release sign VERSION DIR  write DIR/manifest.json and DIR/manifest.json.sig for the packshare-* files in DIR
//
// The private key is a 32-byte Ed25519 seed stored as a generic keychain password;
// the public key goes into internal/update/key.go.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ccblaisdell/modpack-sync/internal/update"
)

const keychainService = "packshare-release-key"

func main() {
	if len(os.Args) < 2 {
		log.Fatal("usage: release keygen | release sign VERSION DIR")
	}
	switch os.Args[1] {
	case "keygen":
		keygen()
	case "sign":
		if len(os.Args) != 4 {
			log.Fatal("usage: release sign VERSION DIR")
		}
		sign(strings.TrimPrefix(os.Args[2], "v"), os.Args[3])
	default:
		log.Fatalf("unknown command %q", os.Args[1])
	}
}

func keygen() {
	if exec.Command("security", "find-generic-password", "-s", keychainService).Run() == nil {
		log.Fatal("a release key is already in the keychain; delete it first if you really want a new one")
	}
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		log.Fatal(err)
	}
	if out, err := exec.Command("security", "add-generic-password", "-a", "packshare", "-s", keychainService,
		"-w", base64.StdEncoding.EncodeToString(seed)).CombinedOutput(); err != nil {
		log.Fatalf("storing the key: %v: %s", err, out)
	}
	pub := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
	fmt.Println("private key stored in the keychain as", keychainService)
	fmt.Println("public key (base64):", base64.StdEncoding.EncodeToString(pub))
}

func privateKey() ed25519.PrivateKey {
	out, err := exec.Command("security", "find-generic-password", "-s", keychainService, "-w").Output()
	if err != nil {
		log.Fatalf("no release key in the keychain (run keygen): %v", err)
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(out)))
	if err != nil || len(seed) != ed25519.SeedSize {
		log.Fatal("the keychain entry is not a valid key")
	}
	return ed25519.NewKeyFromSeed(seed)
}

func sign(version, dir string) {
	files, err := filepath.Glob(filepath.Join(dir, "packshare-*"))
	if err != nil || len(files) == 0 {
		log.Fatalf("no packshare-* files in %s", dir)
	}
	m := update.Manifest{Version: version, Files: map[string]string{}}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			log.Fatal(err)
		}
		sum := sha256.Sum256(data)
		m.Files[filepath.Base(f)] = hex.EncodeToString(sum[:])
	}
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		log.Fatal(err)
	}
	sig := ed25519.Sign(privateKey(), body)
	must(os.WriteFile(filepath.Join(dir, "manifest.json"), body, 0o644))
	must(os.WriteFile(filepath.Join(dir, "manifest.json.sig"), []byte(base64.StdEncoding.EncodeToString(sig)+"\n"), 0o644))
	fmt.Printf("signed %d files as version %s\n", len(files), version)
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
