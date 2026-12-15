package host

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// countingSource counts blob fetches per SHA-256 on top of fakeSource.
type countingSource struct {
	*fakeSource
	fetches map[string]int
}

func (c *countingSource) FetchBlob(ctx context.Context, sha string, w io.Writer) error {
	c.fetches[sha]++
	return c.fakeSource.FetchBlob(ctx, sha, w)
}

func (c *countingSource) total() int {
	n := 0
	for _, k := range c.fetches {
		n += k
	}
	return n
}

func (c *countingSource) reset() { c.fetches = map[string]int{} }

var (
	cacheV1 = map[string][]byte{"mods/a.jar": []byte("a1")}
	cacheV2 = map[string][]byte{"mods/a.jar": []byte("a2"), "mods/b.jar": []byte("b")}
)

func newCacheTest(t *testing.T) (*Host, *countingSource) {
	t.Helper()
	src := &countingSource{
		fakeSource: &fakeSource{
			manifests: map[int]manifest.Manifest{1: pack(1, cacheV1, "1.21.1"), 2: pack(2, cacheV2, "1.21.1")},
			latest:    2,
		},
	}
	addBlobs(src.fakeSource, cacheV1)
	addBlobs(src.fakeSource, cacheV2)
	src.reset()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	h := &Host{Cfg: DefaultConfig(t.TempDir()), Source: src, Runner: &fakeRunner{}, Now: func() time.Time { return now }}
	return h, src
}

func TestSecondSyncOfSameVersionFetchesNothing(t *testing.T) {
	h, src := newCacheTest(t)
	ctx := context.Background()
	if _, err := h.Sync(ctx, "xgcqe8qo", 2); err != nil {
		t.Fatal(err)
	}
	if n := src.total(); n != 2 {
		t.Fatalf("first sync fetched %d blobs, want 2", n)
	}
	src.reset()
	if _, err := h.Sync(ctx, "xgcqe8qo", 2); err != nil {
		t.Fatal(err)
	}
	if n := src.total(); n != 0 {
		t.Errorf("second sync fetched %d blobs, want 0", n)
	}
	if readFile(t, filepath.Join(h.Cfg.Root, "data", "mods", "b.jar")) != "b" {
		t.Error("staged file wrong after cached sync")
	}
}

func TestRollbackWorksWithoutServer(t *testing.T) {
	h, src := newCacheTest(t)
	ctx := context.Background()
	if _, err := h.Sync(ctx, "xgcqe8qo", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Sync(ctx, "xgcqe8qo", 2); err != nil {
		t.Fatal(err)
	}

	// The Pack Share server is gone: no manifests and no blobs.
	src.manifests = map[int]manifest.Manifest{}
	src.blobs = map[string][]byte{}
	src.latest = 0

	s, err := h.Sync(ctx, "xgcqe8qo", 1)
	if err != nil {
		t.Fatalf("rollback to v1 without server: %v", err)
	}
	if s.Version != 1 {
		t.Errorf("state version = %d, want 1", s.Version)
	}
	if readFile(t, filepath.Join(h.Cfg.Root, "data", "mods", "a.jar")) != "a1" {
		t.Error("v1 file not restored")
	}
	if exists(filepath.Join(h.Cfg.Root, "data", "mods", "b.jar")) {
		t.Error("v2-only file still present after rollback")
	}

	// Latest still needs the server.
	if _, err := h.Sync(ctx, "xgcqe8qo", 0); err == nil {
		t.Error("latest sync with server down: want error")
	}
}

func TestCachedFileWithWrongSizeIsRefetched(t *testing.T) {
	h, src := newCacheTest(t)
	ctx := context.Background()
	if _, err := h.Sync(ctx, "xgcqe8qo", 1); err != nil {
		t.Fatal(err)
	}
	blob := blobPath(h.cacheDir(), sum([]byte("a1")))
	writeFile(t, blob, "truncated garbage")

	src.reset()
	if _, err := h.Sync(ctx, "xgcqe8qo", 1); err != nil {
		t.Fatal(err)
	}
	if n := src.fetches[sum([]byte("a1"))]; n != 1 {
		t.Errorf("wrong-size blob fetched %d times, want 1", n)
	}
	if readFile(t, blob) != "a1" {
		t.Error("cache blob not replaced with the verified copy")
	}
	if readFile(t, filepath.Join(h.Cfg.Root, "data", "mods", "a.jar")) != "a1" {
		t.Error("staged file wrong after refetch")
	}
}

func TestPruneRemovesBlobsNoManifestReferences(t *testing.T) {
	h, _ := newCacheTest(t)
	ctx := context.Background()
	if _, err := h.Sync(ctx, "xgcqe8qo", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Sync(ctx, "xgcqe8qo", 2); err != nil {
		t.Fatal(err)
	}
	oldBlob := blobPath(h.cacheDir(), sum([]byte("a1")))
	if !exists(oldBlob) {
		t.Fatal("v1 blob should be kept while the v1 manifest exists")
	}

	// Forget v1, then sync v2 again to trigger pruning.
	if err := os.Remove(h.manifestFile("xgcqe8qo", 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Sync(ctx, "xgcqe8qo", 2); err != nil {
		t.Fatal(err)
	}
	if exists(oldBlob) {
		t.Error("blob no manifest references was not pruned")
	}
	for _, b := range []string{"a2", "b"} {
		if !exists(blobPath(h.cacheDir(), sum([]byte(b)))) {
			t.Errorf("referenced blob %s was pruned", b)
		}
	}
}
