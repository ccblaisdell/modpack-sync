// Package update lets the Pack Share app replace itself with a newer release.
//
// A release is a set of binaries plus manifest.json (the version and each file's
// SHA-256) and manifest.json.sig (an Ed25519 signature of the manifest, base64).
// The app trusts only the public key built into it, so a changed GitHub account,
// a hijacked download or a replayed older manifest cannot make it run anything
// the release key holder did not sign.
package update

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// DefaultBaseURL serves the newest release's files.
const DefaultBaseURL = "https://github.com/ccblaisdell/modpack-sync/releases/latest/download"

const (
	maxManifest = 1 << 20   // 1 MiB
	maxBinary   = 100 << 20 // 100 MiB
)

// Manifest is the signed description of a release.
type Manifest struct {
	Version string            `json:"version"`
	Files   map[string]string `json:"files"` // asset name -> hex SHA-256
}

// Target is one installed file and the release asset that replaces it.
type Target struct {
	Asset string // name in the release
	Path  string // where the installed copy lives
}

// Updater checks for and applies a newer release.
type Updater struct {
	BaseURL   string
	PublicKey ed25519.PublicKey
	Current   string // running version; "dev" never updates
	GOOS      string
	GOARCH    string
	ExePath   string // the running executable
	Client    *http.Client
}

// Result says what a check found.
type Result struct {
	Latest  string
	Updated bool // the files on disk were replaced; restart to run them
}

// AssetName is the release file for a platform: packshare-darwin-arm64,
// packshare-windows-amd64.exe, and packshare-app-windows-amd64.exe for the
// windowless Windows build.
func AssetName(app bool, goos, goarch string) string {
	name := "packshare-"
	if app {
		name += "app-"
	}
	name += goos + "-" + goarch
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

// Targets lists the files to replace. On Windows that is the console build and the
// windowless build when both sit in the program folder; elsewhere it is the running
// program.
func (u *Updater) Targets() []Target {
	if u.GOOS != "windows" {
		return []Target{{Asset: AssetName(false, u.GOOS, u.GOARCH), Path: u.ExePath}}
	}
	dir := filepath.Dir(u.ExePath)
	var out []Target
	for _, app := range []bool{false, true} {
		file := "packshare.exe"
		if app {
			file = "packshare-app.exe"
		}
		path := filepath.Join(dir, file)
		if _, err := os.Stat(path); err == nil || strings.EqualFold(path, u.ExePath) {
			out = append(out, Target{Asset: AssetName(app, u.GOOS, u.GOARCH), Path: path})
		}
	}
	return out
}

// Check downloads the manifest and, when it is signed and newer, downloads, verifies
// and installs every target. Nothing on disk changes unless all downloads verify.
func (u *Updater) Check(ctx context.Context) (Result, error) {
	if _, ok := parseVersion(u.Current); !ok {
		return Result{Latest: u.Current}, nil // dev build
	}
	manifestBytes, err := u.fetch(ctx, "manifest.json", maxManifest)
	if err != nil {
		return Result{}, err
	}
	sigText, err := u.fetch(ctx, "manifest.json.sig", 4096)
	if err != nil {
		return Result{}, err
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sigText)))
	if err != nil || !ed25519.Verify(u.PublicKey, manifestBytes, sig) {
		return Result{}, errors.New("release manifest signature is not valid; ignoring it")
	}
	var m Manifest
	if err := json.Unmarshal(manifestBytes, &m); err != nil {
		return Result{}, fmt.Errorf("reading the release manifest: %w", err)
	}
	if !newer(m.Version, u.Current) {
		return Result{Latest: m.Version}, nil
	}

	targets := u.Targets()
	var staged []string
	cleanup := func() {
		for _, p := range staged {
			os.Remove(p)
		}
	}
	for _, t := range targets {
		want, ok := m.Files[t.Asset]
		if !ok {
			cleanup()
			return Result{Latest: m.Version}, fmt.Errorf("release %s has no %s", m.Version, t.Asset)
		}
		tmp := t.Path + ".new"
		staged = append(staged, tmp)
		if err := u.download(ctx, t.Asset, tmp, want); err != nil {
			cleanup()
			return Result{Latest: m.Version}, err
		}
	}
	for i, t := range targets {
		if err := swap(u.GOOS, staged[i], t.Path); err != nil {
			cleanup()
			return Result{Latest: m.Version}, fmt.Errorf("installing %s: %w", filepath.Base(t.Path), err)
		}
	}
	return Result{Latest: m.Version, Updated: true}, nil
}

func (u *Updater) client() *http.Client {
	if u.Client != nil {
		return u.Client
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

func (u *Updater) get(ctx context.Context, name string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(u.BaseURL, "/")+"/"+name, nil)
	if err != nil {
		return nil, err
	}
	resp, err := u.client().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("fetching %s: %s", name, resp.Status)
	}
	return resp, nil
}

func (u *Updater) fetch(ctx context.Context, name string, limit int64) ([]byte, error) {
	resp, err := u.get(ctx, name)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", name, limit)
	}
	return data, nil
}

// download saves asset to dst (mode 0755) and checks its SHA-256 against want.
func (u *Updater) download(ctx context.Context, asset, dst, want string) error {
	resp, err := u.get(ctx, asset)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, maxBinary+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > maxBinary {
		err = fmt.Errorf("%s is larger than %d bytes", asset, int64(maxBinary))
	}
	if err == nil && !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), want) {
		err = fmt.Errorf("%s does not match the signed checksum", asset)
	}
	if err != nil {
		os.Remove(dst)
		return err
	}
	return nil
}

// swap puts the file at src in place of dst. A running program cannot be
// overwritten on Windows but can be renamed, so the old copy moves to dst.old.
func swap(goos, src, dst string) error {
	if goos == "windows" {
		old := dst + ".old"
		os.Remove(old) // a leftover; fails quietly while still in use
		if _, err := os.Stat(dst); err == nil {
			if err := os.Rename(dst, old); err != nil {
				return err
			}
		}
	}
	return os.Rename(src, dst)
}

// parseVersion reads "1.2.3" or "v1.2.3".
func parseVersion(s string) ([3]int, bool) {
	var v [3]int
	parts := strings.Split(strings.TrimPrefix(strings.TrimSpace(s), "v"), ".")
	if len(parts) != 3 {
		return v, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

// newer reports whether candidate is a higher version than current. It is false
// for anything that does not parse, so a bad manifest never downgrades.
func newer(candidate, current string) bool {
	c, ok1 := parseVersion(candidate)
	cur, ok2 := parseVersion(current)
	if !ok1 || !ok2 {
		return false
	}
	for i := range c {
		if c[i] != cur[i] {
			return c[i] > cur[i]
		}
	}
	return false
}
