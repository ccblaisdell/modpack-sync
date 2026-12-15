package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// BlobSource is where the file bytes come from. *client.Pool and *client.Client
// both implement it.
type BlobSource interface {
	FetchBlob(ctx context.Context, sha string, w io.Writer) error
}

// Staged is a downloaded, verified copy of a pack's synced folders, waiting to be
// committed into a data directory. Staging never touches the live data, so the
// server can keep running while a pack downloads.
type Staged struct {
	dir   string   // staging directory inside the data directory
	roots []string // synced roots present in the pack
	// Skipped lists manifest files that were not staged: excluded paths, and
	// options.txt, which is only written on first install.
	Skipped []string
	// Files counts staged files.
	Files int
}

// StageOption tunes Stage.
type StageOption func(*stageOptions)

type stageOptions struct {
	cacheDir string
}

// WithCache makes Stage read files from the content-addressed cache in dir,
// and fetch missing ones into it.
func WithCache(dir string) StageOption {
	return func(o *stageOptions) { o.cacheDir = dir }
}

// Stage downloads every non-excluded synced file of m into a staging directory
// inside dataDir, verifying each file's SHA-256 and size. On error nothing in
// dataDir changes.
func Stage(ctx context.Context, dataDir string, m manifest.Manifest, blobs BlobSource, ex Excludes, opts ...StageOption) (*Staged, error) {
	var o stageOptions
	for _, opt := range opts {
		opt(&o)
	}
	if err := m.Validate(); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(dataDir, ".staging-")
	if err != nil {
		return nil, err
	}
	s := &Staged{dir: dir}
	ok := false
	defer func() {
		if !ok {
			os.RemoveAll(dir)
		}
	}()

	for _, f := range m.Files {
		if f.Path == manifest.OptionsFile {
			s.Skipped = append(s.Skipped, f.Path)
			continue
		}
		if ex.Matches(f.Path) {
			s.Skipped = append(s.Skipped, f.Path)
			continue
		}
		if err := manifest.ValidatePath(f.Path); err != nil {
			return nil, err
		}
		root := path.Dir(f.Path)
		for root != "." && path.Dir(root) != "." {
			root = path.Dir(root)
		}
		if !slices.Contains(manifest.SyncedRoots, root) {
			return nil, fmt.Errorf("%s is outside the synced folders", f.Path)
		}
		if !slices.Contains(s.roots, root) {
			s.roots = append(s.roots, root)
		}
		dst := filepath.Join(dir, filepath.FromSlash(f.Path))
		if err := stageFile(ctx, blobs, f, dst, o.cacheDir); err != nil {
			return nil, fmt.Errorf("%s: %w", f.Path, err)
		}
		s.Files++
	}
	ok = true
	return s, nil
}

// stageFile puts one file at dst. With a cache, the file comes from the cache
// and is copied; without one it is fetched directly.
func stageFile(ctx context.Context, blobs BlobSource, f manifest.File, dst, cacheDir string) error {
	if cacheDir == "" {
		return fetchFile(ctx, blobs, f, dst)
	}
	src, err := cachedBlob(ctx, blobs, f, cacheDir)
	if err != nil {
		return err
	}
	return copyFile(src, dst)
}

// fetchFile writes one blob to dst and checks its size and SHA-256.
func fetchFile(ctx context.Context, blobs BlobSource, f manifest.File, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	h := sha256.New()
	cw := &countWriter{w: io.MultiWriter(out, h)}
	if err := blobs.FetchBlob(ctx, f.SHA256, cw); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != f.SHA256 {
		return fmt.Errorf("sha256 %s, want %s", got, f.SHA256)
	}
	if f.Size > 0 && cw.n != f.Size {
		return fmt.Errorf("size %d, want %d", cw.n, f.Size)
	}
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

// Commit replaces every synced folder in dataDir with the staged copy. A synced
// folder the pack no longer has is removed, so stale mods do not linger. Files
// outside the synced folders (the world, server.properties, ops.json) are not
// touched. The server must be stopped first.
func (s *Staged) Commit(dataDir string) error {
	for _, root := range manifest.SyncedRoots {
		if err := os.RemoveAll(filepath.Join(dataDir, root)); err != nil {
			return err
		}
	}
	for _, root := range s.roots {
		if err := os.Rename(filepath.Join(s.dir, root), filepath.Join(dataDir, root)); err != nil {
			return err
		}
	}
	return os.RemoveAll(s.dir)
}

// Discard deletes the staging directory without committing it.
func (s *Staged) Discard() error {
	return os.RemoveAll(s.dir)
}
