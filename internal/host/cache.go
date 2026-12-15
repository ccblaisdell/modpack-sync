package host

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// The cache holds verified pack files by SHA-256, at <Root>/cache/<sha[:2]>/<sha>.
// Syncs copy files out of it, so a version that was installed before can be
// installed again, or rolled back to, without the Pack Share server.

func (h *Host) cacheDir() string { return filepath.Join(h.Cfg.Root, "cache") }

func blobPath(cacheDir, sha string) string {
	return filepath.Join(cacheDir, sha[:2], sha)
}

// cachedBlob returns the path of the cached copy of f, fetching it into the
// cache first when it is missing or its size differs from the manifest. The
// SHA-256 is checked only when a file is fetched, not on every reuse.
func cachedBlob(ctx context.Context, blobs BlobSource, f manifest.File, cacheDir string) (string, error) {
	p := blobPath(cacheDir, f.SHA256)
	if fi, err := os.Stat(p); err == nil && (f.Size <= 0 || fi.Size() == f.Size) {
		return p, nil
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".fetch-*")
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	tmp.Close()
	if err := fetchFile(ctx, blobs, f, name); err != nil {
		os.Remove(name)
		return "", err
	}
	if err := os.Rename(name, p); err != nil {
		os.Remove(name)
		return "", err
	}
	return p, nil
}

// referencedBlobs returns the SHA-256 of every file in every saved manifest.
// It fails if any manifest cannot be read, so that pruning never removes a
// blob that a manifest it could not read still needs.
func (h *Host) referencedBlobs() (map[string]bool, error) {
	dir := filepath.Join(h.Cfg.Root, "manifests")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, err
	}
	keep := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		var m manifest.Manifest
		if err := json.Unmarshal(b, &m); err != nil {
			return nil, err
		}
		for _, f := range m.Files {
			keep[f.SHA256] = true
		}
	}
	return keep, nil
}

// pruneCache deletes cached blobs that no saved manifest references.
func (h *Host) pruneCache() error {
	keep, err := h.referencedBlobs()
	if err != nil {
		return err
	}
	root := h.cacheDir()
	shards, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, shard := range shards {
		if !shard.IsDir() {
			continue
		}
		dir := filepath.Join(root, shard.Name())
		files, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, f := range files {
			// Anything not named by a SHA-256 (such as an in-flight .fetch-
			// temp file) is left alone.
			if !manifest.ValidSHA256(f.Name()) || keep[f.Name()] {
				continue
			}
			if err := os.Remove(filepath.Join(dir, f.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}
