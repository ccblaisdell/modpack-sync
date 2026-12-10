package pack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/ccblaisdell/modpack-sync/internal/launcher"
	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// BlobFetcher downloads a blob by its SHA-256. client.Client and client.Pool implement it.
type BlobFetcher interface {
	FetchBlob(ctx context.Context, sha string, w io.Writer) error
}

// Apply brings an existing instance up to manifest m. It adds or replaces files
// whose content differs, deletes files it previously put there that the pack no
// longer has, rewrites minecraftinstance.json for CurseForge, and records the
// new state last. options.txt is written only if it does not exist yet.
func Apply(ctx context.Context, inst launcher.Instance, m manifest.Manifest, blobs BlobFetcher) error {
	if inst.Launcher != m.Launcher {
		return fmt.Errorf("pack is for %s but instance %q is %s", m.Launcher, inst.Name, inst.Launcher)
	}
	if err := m.Validate(); err != nil {
		return err
	}
	prev, _, err := ReadState(inst.Dir)
	if err != nil {
		return fmt.Errorf("reading %s: %w", StateFile, err)
	}

	// Add or replace. Downloads come first, so a failure leaves the old state in place.
	wanted := make(map[string]bool, len(m.Files))
	for _, f := range m.Files {
		wanted[f.Path] = true
		target := filepath.Join(inst.Dir, filepath.FromSlash(f.Path))
		if f.Path == manifest.OptionsFile {
			if _, err := os.Stat(target); err == nil {
				continue // only copied on first install
			}
		} else {
			same, err := fileMatches(target, f)
			if err != nil {
				return err
			}
			if same {
				continue
			}
		}
		if err := fetchFile(ctx, blobs, target, f); err != nil {
			return fmt.Errorf("%s: %w", f.Path, err)
		}
	}

	// Delete only what this tool put there and the pack no longer contains.
	for p := range prev.Managed {
		if wanted[p] || manifest.ValidatePath(p) != nil {
			continue
		}
		err := os.Remove(filepath.Join(inst.Dir, filepath.FromSlash(p)))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}

	if inst.Launcher == launcher.NameCurseForge && len(m.LauncherMeta) > 0 {
		if err := applyCurseForgeJSON(inst.Dir, m.LauncherMeta); err != nil {
			return err
		}
	}

	managed := make(map[string]string, len(m.Files))
	for _, f := range m.Files {
		if f.Path != manifest.OptionsFile {
			managed[f.Path] = f.SHA256
		}
	}
	return writeState(inst.Dir, State{PackID: m.PackID, Version: m.Version, Managed: managed})
}

// fetchFile downloads f to a temp file beside target, verifies it, and renames it into place.
func fetchFile(ctx context.Context, blobs BlobFetcher, target string, f manifest.File) error {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".packshare-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	done := false
	defer func() {
		if !done {
			tmp.Close()
			os.Remove(name)
		}
	}()

	h := sha256.New()
	cw := &countWriter{w: io.MultiWriter(tmp, h)}
	if err := blobs.FetchBlob(ctx, f.SHA256, cw); err != nil {
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != f.SHA256 {
		return fmt.Errorf("downloaded sha256 %s, want %s", got, f.SHA256)
	}
	if cw.n != f.Size {
		return fmt.Errorf("downloaded %d bytes, want %d", cw.n, f.Size)
	}
	if err := os.Rename(name, target); err != nil {
		return err
	}
	done = true
	return nil
}

type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
