package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// fakeSource serves manifests and blobs from memory.
type fakeSource struct {
	manifests map[int]manifest.Manifest
	latest    int
	blobs     map[string][]byte
}

func (f *fakeSource) LatestManifest(_ context.Context, _ string) (manifest.Manifest, error) {
	return f.manifests[f.latest], nil
}

func (f *fakeSource) Manifest(_ context.Context, _ string, v int) (manifest.Manifest, error) {
	m, ok := f.manifests[v]
	if !ok {
		return manifest.Manifest{}, errors.New("no such version")
	}
	return m, nil
}

func (f *fakeSource) FetchBlob(_ context.Context, sha string, w io.Writer) error {
	b, ok := f.blobs[sha]
	if !ok {
		return errors.New("blob not found")
	}
	_, err := w.Write(b)
	return err
}

// fakeRunner records docker calls and returns canned output.
type fakeRunner struct {
	calls      []string
	inspectOut string
	inspectErr error
}

func (r *fakeRunner) Run(_ context.Context, _ string, name string, args ...string) (string, error) {
	line := name + " " + strings.Join(args, " ")
	r.calls = append(r.calls, line)
	if len(args) > 0 && args[0] == "inspect" {
		return r.inspectOut, r.inspectErr
	}
	return "", nil
}

// pack builds a NeoForge manifest with the given files.
func pack(version int, files map[string][]byte, minecraft string) manifest.Manifest {
	m := manifest.Manifest{
		PackID:    "xgcqe8qo",
		Version:   version,
		Name:      "test pack",
		Launcher:  manifest.LauncherCurseForge,
		Minecraft: minecraft,
		Loader:    manifest.Loader{Type: "neoforge", Version: "21.1.268"},
	}
	for p, b := range files {
		m.Files = append(m.Files, manifest.File{Path: p, SHA256: sum(b), Size: int64(len(b))})
	}
	return m
}

func addBlobs(src *fakeSource, files map[string][]byte) {
	if src.blobs == nil {
		src.blobs = map[string][]byte{}
	}
	for _, b := range files {
		src.blobs[sum(b)] = b
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestItzgEnv(t *testing.T) {
	tests := []struct {
		name    string
		loader  manifest.Loader
		mc      string
		want    map[string]string
		wantErr bool
	}{
		{"neoforge", manifest.Loader{Type: "neoforge", Version: "21.1.268"}, "1.21.1",
			map[string]string{"TYPE": "NEOFORGE", "NEOFORGE_VERSION": "21.1.268", "VERSION": "1.21.1", "EULA": "TRUE"}, false},
		{"forge", manifest.Loader{Type: "Forge", Version: "47.2.0"}, "1.20.1",
			map[string]string{"TYPE": "FORGE", "FORGE_VERSION": "47.2.0", "VERSION": "1.20.1"}, false},
		{"fabric", manifest.Loader{Type: "fabric", Version: "0.16.9"}, "1.20.1",
			map[string]string{"TYPE": "FABRIC", "FABRIC_LOADER_VERSION": "0.16.9"}, false},
		{"quilt", manifest.Loader{Type: "quilt", Version: "0.26.0"}, "1.20.1",
			map[string]string{"TYPE": "QUILT", "QUILT_LOADER_VERSION": "0.26.0"}, false},
		{"unknown loader", manifest.Loader{Type: "liteloader", Version: "1"}, "1.12.2", nil, true},
		{"no loader version", manifest.Loader{Type: "fabric"}, "1.20.1", nil, true},
		{"no minecraft", manifest.Loader{Type: "fabric", Version: "0.16.9"}, "", nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ItzgEnv(manifest.Manifest{Minecraft: tt.mc, Loader: tt.loader})
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			for k, v := range tt.want {
				if got[k] != v {
					t.Errorf("%s = %q, want %q", k, got[k], v)
				}
			}
		})
	}
}

func TestJavaImageTag(t *testing.T) {
	for mc, want := range map[string]string{
		"1.21.1":  "java21",
		"1.20.5":  "java21",
		"1.20.4":  "java17",
		"1.18.2":  "java17",
		"1.16.5":  "java8",
		"garbage": "java21",
	} {
		if got := JavaImageTag(mc); got != want {
			t.Errorf("JavaImageTag(%q) = %s, want %s", mc, got, want)
		}
	}
}

func TestExcludes(t *testing.T) {
	ex := Excludes{Paths: []string{"mods/softimprints-*.jar", "config/exact.toml"}}
	for rel, want := range map[string]bool{
		"mods/softimprints-neoforge-1.21.1-2.8.0.jar": true,
		"mods/other.jar":        false,
		"config/exact.toml":     true,
		"config/exact.toml.bak": false,
	} {
		if got := ex.Matches(rel); got != want {
			t.Errorf("Matches(%q) = %v, want %v", rel, got, want)
		}
	}

	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.json")
	writeFile(t, bad, `{"paths":["mods/[.jar"]}`)
	if _, err := LoadExcludes(bad); err == nil {
		t.Error("bad pattern: want error")
	}
	missing, err := LoadExcludes(filepath.Join(dir, "none.json"))
	if err != nil || len(missing.Paths) != 0 {
		t.Errorf("missing file: got %+v, %v; want empty, nil", missing, err)
	}
}

func TestStageCommitSwapsSyncedFoldersOnly(t *testing.T) {
	data := t.TempDir()
	// Live server data: an old pack, a world and server files.
	writeFile(t, filepath.Join(data, "mods", "old.jar"), "old")
	writeFile(t, filepath.Join(data, "kubejs", "stale.js"), "stale")
	writeFile(t, filepath.Join(data, "world", "level.dat"), "world")
	writeFile(t, filepath.Join(data, "server.properties"), "motd=keep")

	files := map[string][]byte{
		"mods/new.jar":                   []byte("new mod"),
		"mods/softimprints-neoforge.jar": []byte("client only"),
		"config/mod.toml":                []byte("a=1"),
		"options.txt":                    []byte("client options"),
	}
	src := &fakeSource{}
	addBlobs(src, files)
	m := pack(2, files, "1.21.1")

	ex := Excludes{Paths: []string{"mods/softimprints-*.jar"}}
	st, err := Stage(context.Background(), data, m, src, ex)
	if err != nil {
		t.Fatal(err)
	}
	if st.Files != 2 {
		t.Errorf("staged %d files, want 2", st.Files)
	}
	if len(st.Skipped) != 2 {
		t.Errorf("skipped = %v, want the excluded jar and options.txt", st.Skipped)
	}
	if err := st.Commit(data); err != nil {
		t.Fatal(err)
	}

	if exists(filepath.Join(data, "mods", "old.jar")) {
		t.Error("old mod still present after commit")
	}
	if exists(filepath.Join(data, "kubejs")) {
		t.Error("kubejs kept although the new pack has no kubejs folder")
	}
	if readFile(t, filepath.Join(data, "mods", "new.jar")) != "new mod" {
		t.Error("new mod not committed")
	}
	if exists(filepath.Join(data, "mods", "softimprints-neoforge.jar")) {
		t.Error("excluded mod was written")
	}
	if exists(filepath.Join(data, "options.txt")) {
		t.Error("options.txt was written; it belongs to the first install only")
	}
	if readFile(t, filepath.Join(data, "world", "level.dat")) != "world" ||
		readFile(t, filepath.Join(data, "server.properties")) != "motd=keep" {
		t.Error("world or server.properties changed")
	}
	entries, _ := os.ReadDir(data)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".staging-") {
			t.Errorf("staging dir left behind: %s", e.Name())
		}
	}
}

func TestStageHashMismatchChangesNothing(t *testing.T) {
	data := t.TempDir()
	writeFile(t, filepath.Join(data, "mods", "old.jar"), "old")

	good := []byte("good")
	m := pack(2, map[string][]byte{"mods/a.jar": good}, "1.21.1")
	src := &fakeSource{blobs: map[string][]byte{sum(good): []byte("corrupted")}}

	if _, err := Stage(context.Background(), data, m, src, Excludes{}); err == nil {
		t.Fatal("want hash error")
	}
	if readFile(t, filepath.Join(data, "mods", "old.jar")) != "old" {
		t.Error("live mods changed after failed stage")
	}
	entries, _ := os.ReadDir(data)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".staging-") {
			t.Errorf("staging dir left after failure: %s", e.Name())
		}
	}
}

func TestSyncSwapsPackAndRestartsServer(t *testing.T) {
	root := t.TempDir()
	v1 := map[string][]byte{"mods/a.jar": []byte("a1")}
	v2 := map[string][]byte{"mods/a.jar": []byte("a2"), "mods/b.jar": []byte("b")}
	src := &fakeSource{
		manifests: map[int]manifest.Manifest{1: pack(1, v1, "1.21.1"), 2: pack(2, v2, "1.21.1")},
		latest:    2,
	}
	addBlobs(src, v1)
	addBlobs(src, v2)
	run := &fakeRunner{}
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	h := &Host{Cfg: DefaultConfig(root), Source: src, Runner: run, Now: func() time.Time { return now }}

	// First sync: no container yet, so there is nothing to stop.
	s, err := h.Sync(context.Background(), "xgcqe8qo", 1)
	if err != nil {
		t.Fatal(err)
	}
	if s.Version != 1 {
		t.Errorf("state version = %d, want 1", s.Version)
	}
	if got := strings.Join(run.calls, "\n"); strings.Contains(got, " stop") {
		t.Errorf("first sync tried to stop a server that does not exist:\n%s", got)
	}
	compose := readFile(t, filepath.Join(root, "compose.yaml"))
	for _, want := range []string{"itzg/minecraft-server:java21", `TYPE: "NEOFORGE"`, `NEOFORGE_VERSION: "21.1.268"`, `MEMORY: "6G"`, `"25565:25565"`} {
		if !strings.Contains(compose, want) {
			t.Errorf("compose.yaml missing %s", want)
		}
	}

	// Second sync: the server must stop before the files swap, then start.
	run.calls = nil
	s, err = h.Sync(context.Background(), "xgcqe8qo", 0)
	if err != nil {
		t.Fatal(err)
	}
	if s.Version != 2 {
		t.Errorf("latest sync version = %d, want 2", s.Version)
	}
	if !exists(filepath.Join(root, "data", "mods", "b.jar")) {
		t.Error("v2 file b.jar not in data")
	}
	if n := len(run.calls); n != 2 || !strings.HasSuffix(run.calls[0], " stop") || !strings.HasSuffix(run.calls[1], " up -d") {
		t.Errorf("docker calls = %v, want stop then up -d", run.calls)
	}
	saved, err := LoadState(filepath.Join(root, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if saved.PackID != "xgcqe8qo" || saved.Version != 2 || !saved.UpdatedAt.Equal(now) {
		t.Errorf("state = %+v", saved)
	}
}

func TestSyncDownloadFailureKeepsServerRunning(t *testing.T) {
	root := t.TempDir()
	v1 := map[string][]byte{"mods/a.jar": []byte("a1")}
	src := &fakeSource{
		manifests: map[int]manifest.Manifest{1: pack(1, v1, "1.21.1")},
		latest:    1,
		blobs:     map[string][]byte{}, // blob missing: download fails
	}
	run := &fakeRunner{}
	h := &Host{Cfg: DefaultConfig(root), Source: src, Runner: run}
	writeFile(t, filepath.Join(root, "compose.yaml"), "old")

	if _, err := h.Sync(context.Background(), "xgcqe8qo", 0); err == nil {
		t.Fatal("want download error")
	}
	for _, c := range run.calls {
		if strings.Contains(c, " stop") || strings.Contains(c, " up") {
			t.Errorf("server touched after failed download: %v", run.calls)
		}
	}
}

func TestSyncRejectsWrongPack(t *testing.T) {
	src := &fakeSource{manifests: map[int]manifest.Manifest{1: pack(1, nil, "1.21.1")}, latest: 1}
	h := &Host{Cfg: DefaultConfig(t.TempDir()), Source: src, Runner: &fakeRunner{}}
	if _, err := h.Sync(context.Background(), "someother", 1); err == nil {
		t.Error("want error for a manifest of another pack")
	}
}

func TestStatus(t *testing.T) {
	root := t.TempDir()
	run := &fakeRunner{inspectOut: "running\n"}
	h := &Host{Cfg: DefaultConfig(root), Runner: run}
	if err := SaveState(filepath.Join(root, "state.json"), State{PackID: "xgcqe8qo", Version: 2}); err != nil {
		t.Fatal(err)
	}
	st, err := h.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Container != "running" || st.State.PackID != "xgcqe8qo" {
		t.Errorf("status = %+v", st)
	}

	run.inspectOut, run.inspectErr = "", errors.New("no such object")
	st, _ = h.Status(context.Background())
	if st.Container != "absent" {
		t.Errorf("container = %q, want absent", st.Container)
	}
}

func TestRenderComposeSortsEnvironment(t *testing.T) {
	env := map[string]string{"VERSION": "1.21.1", "TYPE": "NEOFORGE", "EULA": "TRUE"}
	out := RenderCompose(DefaultConfig("/x"), env)
	if strings.Index(out, "EULA") > strings.Index(out, "MEMORY") || strings.Index(out, "MEMORY") > strings.Index(out, "TYPE") {
		t.Errorf("environment keys not sorted:\n%s", out)
	}
}

func TestRenderComposeStopGracePeriod(t *testing.T) {
	out := RenderCompose(DefaultConfig("/x"), map[string]string{"VERSION": "1.21.1", "TYPE": "NEOFORGE", "EULA": "TRUE"})
	if !strings.Contains(out, "stop_grace_period: 2m") {
		t.Errorf("compose output missing stop_grace_period: 2m:\n%s", out)
	}
}
