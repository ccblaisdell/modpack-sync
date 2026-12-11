package pack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ccblaisdell/modpack-sync/internal/launcher"
)

// fakeBlobs serves blobs from memory and counts fetches.
type fakeBlobs struct {
	mu      sync.Mutex // Apply fetches in parallel
	data    map[string][]byte
	fetches int
}

func (f *fakeBlobs) FetchBlob(_ context.Context, sha string, w io.Writer) error {
	f.mu.Lock()
	f.fetches++
	d, ok := f.data[sha]
	f.mu.Unlock()
	if !ok {
		return os.ErrNotExist
	}
	_, err := w.Write(d)
	return err
}

// put records data in the fake store and returns its hash.
func (f *fakeBlobs) put(t *testing.T, data []byte) string {
	t.Helper()
	if f.data == nil {
		f.data = map[string][]byte{}
	}
	sum, _, err := hashBytes(data)
	if err != nil {
		t.Fatal(err)
	}
	f.data[sum] = data
	return sum
}

func writeFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, dir, rel string) (string, bool) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if os.IsNotExist(err) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data), true
}

// tree returns every file under dir (relative, forward slashes) except the
// per-PC bookkeeping that legitimately differs between publisher and subscriber.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if rel == StateFile || rel == cfInstanceFile || strings.HasPrefix(rel, ".packshare/") {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out[rel] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sameTree(t *testing.T, got, want map[string]string) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("tree has %d files, want %d\n got: %v\nwant: %v", len(got), len(want), keys(got), keys(want))
	}
	for k, v := range want {
		if g, ok := got[k]; !ok {
			t.Errorf("missing %s", k)
		} else if g != v {
			t.Errorf("%s differs: got %q want %q", k, g, v)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("unexpected %s", k)
		}
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// newCFInstance creates a fake CurseForge instance folder with a minecraftinstance.json.
// addons are (fileNameOnDisk) mod jars under mods/, each with an addonID and instanceID.
func newCFInstance(t *testing.T, instancesDir, name, guid string, addons []string) string {
	t.Helper()
	dir := filepath.Join(instancesDir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var entries []map[string]any
	for i, a := range addons {
		entries = append(entries, map[string]any{
			"addonID":        1000 + i,
			"fileNameOnDisk": a,
			"filePaths":      []string{filepath.Join(dir, "mods", a)},
			"instanceID":     guid,
			"installedFile": map[string]any{
				"fileNameOnDisk": a,
				"fileName":       a,
				"id":             2000 + i,
			},
		})
	}
	top := map[string]any{
		"name":            name,
		"installPath":     dir + string(filepath.Separator),
		"guid":            guid,
		"gameVersion":     "1.20.1",
		"baseModLoader":   map[string]any{"name": "fabric-0.16.9", "type": 4},
		"installedAddons": entries,
		"isValid":         true,
		"allocatedMemory": 4096,
		"customKey":       map[string]any{"kept": []any{"yes"}},
	}
	data, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, cfInstanceFile, string(data))
	return dir
}

// cfLauncher is a CurseForge launcher over a temp Instances folder.
func cfLauncher(dir string) launcher.CurseForge {
	return launcher.CurseForge{InstancesDir: dir}
}

// decodeJSONFile parses a JSON object file.
func decodeJSONFile(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m, err := decodeObject(data)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func hashBytes(data []byte) (string, int64, error) {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), int64(len(data)), nil
}
