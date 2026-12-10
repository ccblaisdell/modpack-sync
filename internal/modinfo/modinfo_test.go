package modinfo

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// makeJar writes a zip (a jar) at path with the given entries.
func makeJar(t *testing.T, path string, entries map[string]string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeFile writes a file under dir, creating folders as needed.
func writeFile(t *testing.T, dir, rel, content string) string {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func findMod(t *testing.T, mods []Mod, file string) Mod {
	t.Helper()
	for _, m := range mods {
		if m.File == file {
			return m
		}
	}
	t.Fatalf("no entry for %s in %+v", file, mods)
	return Mod{}
}

func TestModListReadsEachLoaderFormat(t *testing.T) {
	dir := t.TempDir()
	makeJar(t, filepath.Join(dir, "mods", "fabric-mod.jar"), map[string]string{
		"fabric.mod.json": `{"schemaVersion":1,"id":"fab","version":"2.1.0","name":"Fabric Thing"}`,
	})
	makeJar(t, filepath.Join(dir, "mods", "quilt-mod.jar"), map[string]string{
		"quilt.mod.json": `{"quilt_loader":{"id":"qmod","version":"0.9.0","metadata":{"name":"Quilt Thing"}}}`,
	})
	makeJar(t, filepath.Join(dir, "mods", "forge-mod.jar"), map[string]string{
		"META-INF/mods.toml":   "modLoader=\"javafml\"\n# a comment\n[[mods]]\nmodId=\"forgey\"\nversion=\"${file.jarVersion}\"\ndisplayName=\"Forge Thing\" # trailing\n[[dependencies.forgey]]\nmodId=\"forge\"\n",
		"META-INF/MANIFEST.MF": "Manifest-Version: 1.0\r\nImplementation-Version: 4.5.6\r\n",
	})
	makeJar(t, filepath.Join(dir, "mods", "neo-mod.jar"), map[string]string{
		"META-INF/neoforge.mods.toml": "[[mods]]\nmodId = 'neoey'\ndisplayName = 'Neo Thing'\nversion = '3.0.1'\n",
	})

	mods, err := ModList(dir, "modrinth")
	if err != nil {
		t.Fatal(err)
	}
	if len(mods) != 4 {
		t.Fatalf("got %d entries, want 4: %+v", len(mods), mods)
	}
	cases := map[string]Mod{
		"fabric-mod.jar": {Name: "Fabric Thing", Version: "2.1.0", File: "fabric-mod.jar", Kind: KindMod},
		"quilt-mod.jar":  {Name: "Quilt Thing", Version: "0.9.0", File: "quilt-mod.jar", Kind: KindMod},
		"forge-mod.jar":  {Name: "Forge Thing", Version: "4.5.6", File: "forge-mod.jar", Kind: KindMod},
		"neo-mod.jar":    {Name: "Neo Thing", Version: "3.0.1", File: "neo-mod.jar", Kind: KindMod},
	}
	for file, want := range cases {
		if got := findMod(t, mods, file); got != want {
			t.Errorf("%s = %+v, want %+v", file, got, want)
		}
	}
	// The list is sorted by name.
	for i := 1; i < len(mods); i++ {
		if strings.ToLower(mods[i-1].Name) > strings.ToLower(mods[i].Name) {
			t.Errorf("not sorted: %q before %q", mods[i-1].Name, mods[i].Name)
		}
	}
}

func TestModsTOMLWithoutManifestHasNoVersion(t *testing.T) {
	dir := t.TempDir()
	makeJar(t, filepath.Join(dir, "mods", "x.jar"), map[string]string{
		"META-INF/mods.toml": "[[mods]]\nmodId=\"x\"\nversion=\"${file.jarVersion}\"\n",
	})
	mods, _ := ModList(dir, "curseforge")
	got := findMod(t, mods, "x.jar")
	if got.Version != "" || got.Name != "x" {
		t.Errorf("got %+v, want name x and no version", got)
	}
}

func TestBadAndEmptyJarsFallBackToFileName(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "mods/broken.jar", "this is not a zip at all")
	makeJar(t, filepath.Join(dir, "mods", "bare.jar"), map[string]string{"com/example/A.class": "x"})
	makeJar(t, filepath.Join(dir, "mods", "badjson.jar"), map[string]string{"fabric.mod.json": "{not json"})
	// Valid JSON, but the entry is over the 1 MiB cap, so it is skipped and the file name is used.
	pad := strings.Repeat("a", maxEntryBytes)
	makeJar(t, filepath.Join(dir, "mods", "huge.jar"), map[string]string{
		"fabric.mod.json": `{"id":"huge","name":"Huge","version":"1","pad":"` + pad + `"}`,
	})

	mods, err := ModList(dir, "modrinth")
	if err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{
		"broken.jar":  "broken",
		"bare.jar":    "bare",
		"badjson.jar": "badjson",
		"huge.jar":    "huge",
	} {
		got := findMod(t, mods, file)
		if got.Name != want || got.Version != "" {
			t.Errorf("%s = %+v, want name %q and no version", file, got, want)
		}
	}
}

func TestDisabledModsAndPacks(t *testing.T) {
	dir := t.TempDir()
	makeJar(t, filepath.Join(dir, "mods", "off.jar.disabled"), map[string]string{
		"fabric.mod.json": `{"id":"off","name":"Off Mod","version":"1.0"}`,
	})
	writeFile(t, dir, "resourcepacks/Cool Pack.zip", "zip")
	writeFile(t, dir, "resourcepacks/Folder Pack/pack.mcmeta", "{}")
	writeFile(t, dir, "shaderpacks/Shade.zip", "zip")
	writeFile(t, dir, "mods/notes.txt", "ignored")

	mods, err := ModList(dir, "modrinth")
	if err != nil {
		t.Fatal(err)
	}
	off := findMod(t, mods, "off.jar.disabled")
	if !off.Disabled || off.Name != "Off Mod" || off.Kind != KindMod {
		t.Errorf("disabled mod = %+v", off)
	}
	if rp := findMod(t, mods, "Cool Pack.zip"); rp.Kind != KindResourcePack || rp.Name != "Cool Pack" || rp.Disabled {
		t.Errorf("resource pack = %+v", rp)
	}
	if fp := findMod(t, mods, "Folder Pack"); fp.Kind != KindResourcePack || fp.Name != "Folder Pack" {
		t.Errorf("resource pack folder = %+v", fp)
	}
	if sp := findMod(t, mods, "Shade.zip"); sp.Kind != KindShaderPack {
		t.Errorf("shader pack = %+v", sp)
	}
	if n := Count(mods); n != 0 {
		t.Errorf("Count = %d, want 0 (the only mod is disabled)", n)
	}
	for _, m := range mods {
		if m.File == "notes.txt" {
			t.Errorf("plain file listed: %+v", m)
		}
	}
}

func TestCurseForgePrefersInstalledAddonName(t *testing.T) {
	dir := t.TempDir()
	makeJar(t, filepath.Join(dir, "mods", "create-0.5.jar"), map[string]string{
		"fabric.mod.json": `{"id":"create","name":"Create (jar)","version":"0.5"}`,
	})
	writeFile(t, dir, "minecraftinstance.json", `{"installedAddons":[
		{"name":"Create","fileNameOnDisk":"create-0.5.jar"},
		{"name":"  ","fileNameOnDisk":"blank.jar"}
	]}`)
	mods, _ := ModList(dir, "curseforge")
	if got := findMod(t, mods, "create-0.5.jar"); got.Name != "Create" || got.Version != "0.5" {
		t.Errorf("curseforge name = %+v", got)
	}
	// The same jar read as a Modrinth instance keeps the jar's own name.
	mr, _ := ModList(dir, "modrinth")
	if got := findMod(t, mr, "create-0.5.jar"); got.Name != "Create (jar)" {
		t.Errorf("modrinth name = %+v", got)
	}
}

func TestModCacheReadsEachJarOnce(t *testing.T) {
	dir := t.TempDir()
	makeJar(t, filepath.Join(dir, "mods", "a.jar"), map[string]string{
		"fabric.mod.json": `{"id":"a","name":"A","version":"1"}`,
	})
	before := jarParses.Load()
	for i := 0; i < 3; i++ {
		if _, err := ModList(dir, "modrinth"); err != nil {
			t.Fatal(err)
		}
	}
	if n := jarParses.Load() - before; n != 1 {
		t.Fatalf("jar parsed %d times over three lists, want 1", n)
	}

	// A new modification time means the jar is read again.
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "mods", "a.jar"), later, later); err != nil {
		t.Fatal(err)
	}
	if _, err := ModList(dir, "modrinth"); err != nil {
		t.Fatal(err)
	}
	if n := jarParses.Load() - before; n != 2 {
		t.Fatalf("after touching the jar, parsed %d times, want 2", n)
	}
}

func TestHashListChangesWithContent(t *testing.T) {
	a := []Mod{{Name: "A", File: "a.jar", Kind: KindMod}}
	b := []Mod{{Name: "A", File: "a.jar", Kind: KindMod, Disabled: true}}
	if HashList(a) == HashList(b) {
		t.Fatal("hash does not change when a mod is disabled")
	}
	if HashList(a) != HashList([]Mod{{Name: "A", File: "a.jar", Kind: KindMod}}) {
		t.Fatal("hash is not stable for the same list")
	}
}

func TestParseModsTOML(t *testing.T) {
	name, ver, id := parseModsTOML("[[mods]]\nmodId=\"m\"\n[[mods]]\nmodId=\"second\"\ndisplayName=\"Second\"\n")
	if name != "" || ver != "" || id != "m" {
		t.Errorf("first table only: got %q %q %q", name, ver, id)
	}
	name, ver, _ = parseModsTOML("title = 'x'\n[[mods]]\ndisplayName = \"Quote \\\"me\\\"\"\nversion = 1.2 # bare\n")
	if name != `Quote "me"` || ver != "1.2" {
		t.Errorf("escapes and bare values: got %q %q", name, ver)
	}
	if n, v, i := parseModsTOML("garbage ["); n != "" || v != "" || i != "" {
		t.Errorf("garbage gave %q %q %q", n, v, i)
	}
}

func TestInstanceFactsCurseForge(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "minecraftinstance.json", `{
		"installDate": "2026-01-02T03:04:05.000Z",
		"lastPlayed": "2026-12-01T10:00:00.000Z",
		"allocatedMemory": 6144
	}`)
	f := InstanceFacts(dir, "curseforge", DBTimes{})
	if !f.Created.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Errorf("created = %v", f.Created)
	}
	if !f.LastPlayed.Equal(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("last played = %v", f.LastPlayed)
	}
	if f.MemoryMB != 6144 {
		t.Errorf("memory = %d", f.MemoryMB)
	}
}

func TestInstanceFactsIgnoreYearOneAndUseLatestLogFallback(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "minecraftinstance.json", `{
		"installDate": "0001-01-01T00:00:00Z",
		"lastPlayed": "0001-01-01T00:00:00.000Z",
		"allocatedMemory": "4096"
	}`)
	logPath := writeFile(t, dir, "logs/latest.log", "[00:00:00] started\n")
	logTime := time.Date(2026, 11, 20, 18, 30, 0, 0, time.UTC)
	if err := os.Chtimes(logPath, logTime, logTime); err != nil {
		t.Fatal(err)
	}

	f := InstanceFacts(dir, "curseforge", DBTimes{})
	if !f.LastPlayed.Equal(logTime) {
		t.Errorf("last played = %v, want latest.log mtime %v", f.LastPlayed, logTime)
	}
	if f.Created.IsZero() {
		t.Error("created should fall back to the folder time, not stay zero")
	}
	if f.MemoryMB != 4096 {
		t.Errorf("string memory = %d", f.MemoryMB)
	}
}

func TestInstanceFactsNeverPlayed(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "minecraftinstance.json", `{"lastPlayed":"0001-01-01T00:00:00Z"}`)
	if f := InstanceFacts(dir, "curseforge", DBTimes{}); !f.LastPlayed.IsZero() {
		t.Errorf("never-played instance has last played %v", f.LastPlayed)
	}
}

func TestInstanceFactsModrinthPrefersDatabase(t *testing.T) {
	dir := t.TempDir()
	logPath := writeFile(t, dir, "logs/latest.log", "x")
	if err := os.Chtimes(logPath, time.Unix(100, 0), time.Unix(100, 0)); err != nil {
		t.Fatal(err)
	}
	db := DBTimes{Created: time.Unix(1000, 0), LastPlayed: time.Unix(2000, 0)}
	f := InstanceFacts(dir, "modrinth", db)
	if !f.Created.Equal(db.Created) || !f.LastPlayed.Equal(db.LastPlayed) {
		t.Errorf("facts = %+v, want the database times", f)
	}
	// Without database times, Modrinth falls back to the log file.
	f = InstanceFacts(dir, "modrinth", DBTimes{})
	if !f.LastPlayed.Equal(time.Unix(100, 0)) {
		t.Errorf("fallback last played = %v", f.LastPlayed)
	}
}

func TestInstanceFactsWorldsAndSize(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "mods/a.jar", strings.Repeat("x", 100))
	writeFile(t, dir, "config/c.toml", strings.Repeat("y", 40))
	writeFile(t, dir, "shaderpacks/s.zip", strings.Repeat("z", 60))
	writeFile(t, dir, "saves/World One/level.dat", strings.Repeat("w", 9999)) // saves are not counted
	writeFile(t, dir, "saves/World Two/level.dat", "w")
	if err := os.MkdirAll(filepath.Join(dir, "saves", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}

	f := InstanceFacts(dir, "modrinth", DBTimes{})
	if f.Worlds != 3 {
		t.Errorf("worlds = %d, want 3", f.Worlds)
	}
	if f.SizeBytes != 200 {
		t.Errorf("size = %d, want 200 (mods, config and shaderpacks only)", f.SizeBytes)
	}
}

func TestFolderSizeIsCachedUntilTreeChanges(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "mods/a.jar", "12345")
	before := sizeWalks.Load()
	if s := folderSize(dir); s != 5 {
		t.Fatalf("size = %d", s)
	}
	for i := 0; i < 3; i++ {
		folderSize(dir)
	}
	if n := sizeWalks.Load() - before; n != 1 {
		t.Fatalf("walked %d times with nothing changed, want 1", n)
	}
	writeFile(t, dir, "mods/b.jar", "123")
	if s := folderSize(dir); s != 8 {
		t.Fatalf("after adding a file, size = %d, want 8", s)
	}
	if n := sizeWalks.Load() - before; n != 2 {
		t.Fatalf("walks = %d after a change, want 2", n)
	}
}

func TestInstanceFactsMissingFolder(t *testing.T) {
	f := InstanceFacts(filepath.Join(t.TempDir(), "nope"), "curseforge", DBTimes{})
	if f.SizeBytes != 0 || f.Worlds != 0 || !f.LastPlayed.IsZero() {
		t.Errorf("missing folder facts = %+v", f)
	}
}
