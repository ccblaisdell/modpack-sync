package pack

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/launcher"
	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// buildManifest makes a manifest from path->content, storing the blobs in b.
func buildManifest(t *testing.T, b *fakeBlobs, launch, packID string, version int, files map[string]string) manifest.Manifest {
	t.Helper()
	m := manifest.Manifest{PackID: packID, Version: version, Name: "Test Pack", Launcher: launch}
	for p, content := range files {
		m.Files = append(m.Files, manifest.File{
			Path:   p,
			SHA256: b.put(t, []byte(content)),
			Size:   int64(len(content)),
		})
	}
	return m
}

func modrinthInst(dir string) launcher.Instance {
	return launcher.Instance{Launcher: launcher.NameModrinth, Name: "inst", Dir: dir}
}

func TestApplyAddReplaceDelete(t *testing.T) {
	dir := t.TempDir()
	inst := modrinthInst(dir)
	b := &fakeBlobs{}
	ctx := context.Background()

	v1 := buildManifest(t, b, manifest.LauncherModrinth, "pack1", 1, map[string]string{
		"mods/a.jar":    "A1",
		"mods/b.jar":    "B1",
		"config/c.toml": "C1",
		"options.txt":   "OPT1",
	})
	if err := Apply(ctx, inst, v1, b); err != nil {
		t.Fatal(err)
	}
	sameTree(t, tree(t, dir), map[string]string{
		"mods/a.jar":    "A1",
		"mods/b.jar":    "B1",
		"config/c.toml": "C1",
		"options.txt":   "OPT1",
	})
	st, ok, err := ReadState(dir)
	if err != nil || !ok || st.PackID != "pack1" || st.Version != 1 {
		t.Fatalf("state after v1 = %+v ok=%v err=%v", st, ok, err)
	}
	if _, managed := st.Managed[manifest.OptionsFile]; managed {
		t.Error("options.txt must not be managed; it is never deleted")
	}

	// The player adds a jar of their own. It is not managed, so it must survive.
	writeFile(t, dir, "mods/mine.jar", "mine")

	v2 := buildManifest(t, b, manifest.LauncherModrinth, "pack1", 2, map[string]string{
		"mods/a.jar":    "A2", // replaced
		"mods/d.jar":    "D2", // added
		"config/c.toml": "C1", // unchanged
		"options.txt":   "OPT2",
	})
	before := b.fetches
	if err := Apply(ctx, inst, v2, b); err != nil {
		t.Fatal(err)
	}
	if got := b.fetches - before; got != 2 {
		t.Errorf("v2 fetched %d blobs, want 2 (a.jar and d.jar only)", got)
	}
	sameTree(t, tree(t, dir), map[string]string{
		"mods/a.jar":    "A2",
		"mods/d.jar":    "D2",
		"mods/mine.jar": "mine",
		"config/c.toml": "C1",
		"options.txt":   "OPT1",
	})
	st, _, _ = ReadState(dir)
	if st.Version != 2 {
		t.Errorf("version = %d, want 2", st.Version)
	}

	// Applying the same version again changes nothing and fetches nothing.
	before = b.fetches
	if err := Apply(ctx, inst, v2, b); err != nil {
		t.Fatal(err)
	}
	if b.fetches != before {
		t.Errorf("re-apply fetched %d blobs, want 0", b.fetches-before)
	}
}

func TestApplyDeletesOnlyManagedFiles(t *testing.T) {
	dir := t.TempDir()
	b := &fakeBlobs{}
	ctx := context.Background()
	inst := modrinthInst(dir)

	// The player already has old.jar with the same name the pack will later drop.
	writeFile(t, dir, "mods/old.jar", "player's own copy")
	v1 := buildManifest(t, b, manifest.LauncherModrinth, "pack1", 1, map[string]string{"mods/keep.jar": "K"})
	if err := Apply(ctx, inst, v1, b); err != nil {
		t.Fatal(err)
	}
	// Remove a managed file from the pack and check that a file we never managed is left alone.
	v2 := buildManifest(t, b, manifest.LauncherModrinth, "pack1", 2, map[string]string{"mods/other.jar": "O"})
	writeFile(t, dir, "config/player.toml", "theirs")
	if err := Apply(ctx, inst, v2, b); err != nil {
		t.Fatal(err)
	}
	if _, ok := readFile(t, dir, "mods/keep.jar"); ok {
		t.Error("managed mods/keep.jar should have been deleted")
	}
	if got, ok := readFile(t, dir, "mods/old.jar"); !ok || got != "player's own copy" {
		t.Error("unmanaged mods/old.jar must not be touched")
	}
	if _, ok := readFile(t, dir, "config/player.toml"); !ok {
		t.Error("unmanaged config/player.toml must not be touched")
	}
}

func TestApplyOptionsOnlyOnFirstInstall(t *testing.T) {
	dir := t.TempDir()
	b := &fakeBlobs{}
	ctx := context.Background()
	inst := modrinthInst(dir)

	v1 := buildManifest(t, b, manifest.LauncherModrinth, "pack1", 1, map[string]string{"options.txt": "from pack"})
	if err := Apply(ctx, inst, v1, b); err != nil {
		t.Fatal(err)
	}
	got, _ := readFile(t, dir, "options.txt")
	if got != "from pack" {
		t.Fatalf("first install options.txt = %q", got)
	}

	writeFile(t, dir, "options.txt", "player's settings")
	v2 := buildManifest(t, b, manifest.LauncherModrinth, "pack1", 2, map[string]string{"options.txt": "new pack default"})
	if err := Apply(ctx, inst, v2, b); err != nil {
		t.Fatal(err)
	}
	got, _ = readFile(t, dir, "options.txt")
	if got != "player's settings" {
		t.Errorf("options.txt was overwritten on update: %q", got)
	}
}

func TestApplyRejectsBadBlobAndLeavesNoTrace(t *testing.T) {
	dir := t.TempDir()
	b := &fakeBlobs{}
	inst := modrinthInst(dir)
	m := buildManifest(t, b, manifest.LauncherModrinth, "pack1", 1, map[string]string{"mods/a.jar": "good"})
	// The server returns different bytes for this hash.
	b.data[m.Files[0].SHA256] = []byte("evil")

	if err := Apply(context.Background(), inst, m, b); err == nil {
		t.Fatal("Apply accepted a blob with the wrong hash")
	}
	if _, ok := readFile(t, dir, "mods/a.jar"); ok {
		t.Error("bad blob was installed")
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "mods"))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".packshare-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
	if _, ok, _ := ReadState(dir); ok {
		t.Error("state written after a failed apply")
	}
}

func TestApplyRejectsLauncherMismatch(t *testing.T) {
	dir := t.TempDir()
	b := &fakeBlobs{}
	m := buildManifest(t, b, manifest.LauncherCurseForge, "pack1", 1, map[string]string{"mods/a.jar": "A"})
	if err := Apply(context.Background(), modrinthInst(dir), m, b); err == nil {
		t.Fatal("expected a launcher mismatch error")
	}
}

func TestApplyCurseForgeRewritesJSON(t *testing.T) {
	ctx := context.Background()
	b := &fakeBlobs{}
	pubRoot := t.TempDir()
	pubDir := newCFInstance(t, pubRoot, "Skyblock", "PUB-GUID", []string{"create.jar"})
	writeFile(t, pubDir, "mods/create.jar", "create bytes")
	pub, err := Snapshot(launcher.Instance{Launcher: launcher.NameCurseForge, Name: "Skyblock", Dir: pubDir}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	m := manifest.Manifest{PackID: "pack1", Version: 3, Name: "Skyblock", Launcher: manifest.LauncherCurseForge,
		Minecraft: pub.Minecraft, Loader: pub.Loader, Files: pub.Files, LauncherMeta: pub.LauncherMeta}
	b.data = map[string][]byte{}
	for sha, local := range pub.Local {
		data, err := os.ReadFile(local)
		if err != nil {
			t.Fatal(err)
		}
		b.data[sha] = data
	}

	subRoot := t.TempDir()
	subDir := newCFInstance(t, subRoot, "Skyblock", "SUB-GUID", []string{"old.jar"})
	// Keys this tool does not know about, one of them a number too big for float64.
	subTop := decodeJSONFile(t, filepath.Join(subDir, cfInstanceFile))
	subTop["futureKey"] = json.Number("9007199254740993")
	writeJSONObject(t, filepath.Join(subDir, cfInstanceFile), subTop)
	oldJSON, _ := os.ReadFile(filepath.Join(subDir, cfInstanceFile))

	inst := launcher.Instance{Launcher: launcher.NameCurseForge, Name: "Skyblock", Dir: subDir}
	if err := Apply(ctx, inst, m, b); err != nil {
		t.Fatal(err)
	}

	got := decodeJSONFile(t, filepath.Join(subDir, cfInstanceFile))
	if got["guid"] != "SUB-GUID" {
		t.Errorf("guid = %v, want the subscriber's own", got["guid"])
	}
	if got["installPath"] != subDir+string(filepath.Separator) {
		t.Errorf("installPath = %v", got["installPath"])
	}
	if got["gameVersion"] != "1.20.1" {
		t.Errorf("gameVersion = %v", got["gameVersion"])
	}
	if n, _ := got["futureKey"].(json.Number); n.String() != "9007199254740993" {
		t.Errorf("futureKey = %v, want exact 9007199254740993", got["futureKey"])
	}
	if _, ok := got["customKey"]; !ok {
		t.Error("customKey was dropped")
	}
	addons, _ := got["installedAddons"].([]any)
	if len(addons) != 1 {
		t.Fatalf("installedAddons = %v, want one entry", addons)
	}
	addon := addons[0].(map[string]any)
	wantPath := filepath.Join(subDir, "mods", "create.jar")
	fps, _ := addon["filePaths"].([]any)
	if len(fps) != 1 || fps[0] != wantPath {
		t.Errorf("filePaths = %v, want [%s]", fps, wantPath)
	}
	if addon["instanceID"] != "PUB-GUID" {
		t.Errorf("addon instanceID = %v, want it kept verbatim (PUB-GUID)", addon["instanceID"])
	}

	prev, err := os.ReadFile(filepath.Join(subDir, cfBackupDir, cfBackupFile))
	if err != nil {
		t.Fatalf("backup missing: %v", err)
	}
	if string(prev) != string(oldJSON) {
		t.Error("backup does not hold the previous minecraftinstance.json")
	}

	if got, _ := readFile(t, subDir, "mods/create.jar"); got != "create bytes" {
		t.Errorf("mods/create.jar = %q", got)
	}
}

func writeJSONObject(t *testing.T, path string, m map[string]any) {
	t.Helper()
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// slowBlobs wraps fakeBlobs and records how many fetches run at the same time.
type slowBlobs struct {
	*fakeBlobs
	mu          sync.Mutex
	cur, maxCur int
}

func (s *slowBlobs) FetchBlob(ctx context.Context, sha string, w io.Writer) error {
	s.mu.Lock()
	s.cur++
	if s.cur > s.maxCur {
		s.maxCur = s.cur
	}
	s.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	s.mu.Lock()
	s.cur--
	s.mu.Unlock()
	return s.fakeBlobs.FetchBlob(ctx, sha, w)
}

func TestApplyFetchesInParallel(t *testing.T) {
	dir := t.TempDir()
	b := &fakeBlobs{}
	files := map[string]string{}
	for i := 0; i < 30; i++ {
		files[fmt.Sprintf("mods/m%02d.jar", i)] = fmt.Sprintf("jar-%d", i)
	}
	m := buildManifest(t, b, manifest.LauncherModrinth, "pack1", 1, files)
	s := &slowBlobs{fakeBlobs: b}
	if err := Apply(context.Background(), modrinthInst(dir), m, s); err != nil {
		t.Fatal(err)
	}
	sameTree(t, tree(t, dir), files)
	if s.maxCur < 2 || s.maxCur > fetchWorkers {
		t.Errorf("max concurrent fetches = %d, want between 2 and %d", s.maxCur, fetchWorkers)
	}
}

func TestApplyParallelFailureKeepsOldState(t *testing.T) {
	dir := t.TempDir()
	b := &fakeBlobs{}
	files := map[string]string{"mods/a.jar": "A", "mods/b.jar": "B", "mods/c.jar": "C"}
	m := buildManifest(t, b, manifest.LauncherModrinth, "pack1", 1, files)
	delete(b.data, m.Files[1].SHA256) // one blob missing on the server
	err := Apply(context.Background(), modrinthInst(dir), m, b)
	if err == nil {
		t.Fatal("Apply succeeded with a missing blob")
	}
	if _, ok, _ := ReadState(dir); ok {
		t.Error("state was written despite the failed download")
	}
}
