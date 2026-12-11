package pack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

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

	// Work out what needs downloading, then fetch it in parallel. Downloads come
	// first, so a failure leaves the old state in place.
	wanted := make(map[string]bool, len(m.Files))
	var todo []manifest.File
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
		todo = append(todo, f)
	}
	if err := fetchAll(ctx, blobs, inst.Dir, todo, len(m.Files)); err != nil {
		return err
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

// fetchWorkers is how many files download at once. Over wifi most of the time
// for a small file goes on round trips, so several at once beat one at a time.
const fetchWorkers = 6

// fetchAll downloads todo into dir with fetchWorkers parallel workers. The first
// error cancels the rest and is returned. It logs a per-file timing
// and a summary, so a slow install can be diagnosed from packshare.log.
func fetchAll(ctx context.Context, blobs BlobFetcher, dir string, todo []manifest.File, total int) error {
	if len(todo) == 0 {
		return nil
	}
	var bytes int64
	for _, f := range todo {
		bytes += f.Size
	}
	start := time.Now()
	slog.Info("pack download started", "files", len(todo), "unchanged", total-len(todo), "bytes", bytes, "workers", fetchWorkers)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
		done     int
	)
	jobs := make(chan manifest.File)
	for i := 0; i < fetchWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for f := range jobs {
				t0 := time.Now()
				target := filepath.Join(dir, filepath.FromSlash(f.Path))
				err := fetchFile(ctx, blobs, target, f)
				mu.Lock()
				if err != nil {
					if firstErr == nil {
						firstErr = fmt.Errorf("%s: %w", f.Path, err)
						cancel()
					}
				} else {
					done++
					d := time.Since(t0)
					slog.Info("pack file downloaded", "path", f.Path, "bytes", f.Size, "ms", d.Milliseconds(),
						"mbps", mbps(f.Size, d), "n", done, "of", len(todo))
				}
				mu.Unlock()
			}
		}()
	}
feed:
	for _, f := range todo {
		select {
		case jobs <- f:
		case <-ctx.Done():
			break feed
		}
	}
	close(jobs)
	wg.Wait()

	if firstErr != nil {
		return firstErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	d := time.Since(start)
	slog.Info("pack download finished", "files", len(todo), "bytes", bytes, "ms", d.Milliseconds(), "mbps", mbps(bytes, d))
	return nil
}

// mbps is the throughput of n bytes in d, in megabits per second.
func mbps(n int64, d time.Duration) float64 {
	if d <= 0 {
		return 0
	}
	return float64(n) * 8 / 1e6 / d.Seconds()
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
