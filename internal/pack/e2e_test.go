package pack

import (
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ccblaisdell/modpack-sync/internal/client"
	"github.com/ccblaisdell/modpack-sync/internal/launcher"
	"github.com/ccblaisdell/modpack-sync/internal/manifest"
	"github.com/ccblaisdell/modpack-sync/internal/server"
)

// syncedOnly keeps the files a subscriber should match: synced roots and options.txt.
func syncedOnly(files map[string]string) map[string]string {
	out := map[string]string{}
	for p, v := range files {
		if p == manifest.OptionsFile {
			out[p] = v
			continue
		}
		for _, root := range manifest.SyncedRoots {
			if strings.HasPrefix(p, root+"/") {
				out[p] = v
				break
			}
		}
	}
	return out
}

func TestEndToEndPublishAndSync(t *testing.T) {
	ctx := context.Background()
	srv, err := server.New(server.Config{DataDir: t.TempDir(), PublishToken: "test-token", Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	c := client.New(ts.URL, "test-token")
	never := func(string) (bool, error) { return false, nil }

	// Publisher: a CurseForge instance on "this" PC.
	pubRoot := t.TempDir()
	pubDir := newCFInstance(t, pubRoot, "Skyblock Adventure", "PUB-GUID", []string{"create.jar", "ghost.jar"})
	writeFile(t, pubDir, "mods/create.jar", "create v1")
	writeFile(t, pubDir, "config/create.toml", "a = 1")
	writeFile(t, pubDir, "options.txt", "pack opts")
	writeFile(t, pubDir, "saves/world/level.dat", "player progress, never published")
	pubInst := launcher.Instance{Launcher: launcher.NameCurseForge, Name: "Skyblock Adventure", Dir: pubDir}

	v1, err := Publish(ctx, c, pubInst, PublishOptions{Note: "first", PublishedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if v1.Version != 1 || v1.Minecraft != "1.20.1" || len(v1.LauncherMeta) == 0 {
		t.Fatalf("v1 = %+v", v1)
	}
	for _, f := range v1.Files {
		if strings.HasPrefix(f.Path, "saves/") {
			t.Fatalf("saves/ was published: %s", f.Path)
		}
	}
	st, ok, err := ReadState(pubDir)
	if err != nil || !ok || len(st.PackID) != 8 || st.Version != 1 {
		t.Fatalf("publisher state = %+v ok=%v err=%v", st, ok, err)
	}
	packID := st.PackID

	// Subscriber: an empty CurseForge Instances folder.
	subRoot := t.TempDir()
	subLaunchers := []launcher.Launcher{cfLauncher(subRoot)}
	subDir := filepath.Join(subRoot, "Skyblock Adventure")
	var out bytes.Buffer
	out.WriteString(runSync(t, ctx, c, subLaunchers, never))
	if !strings.Contains(out.String(), "installed new instance") {
		t.Fatalf("first sync output:\n%s", out.String())
	}
	sameTree(t, tree(t, subDir), syncedOnly(tree(t, pubDir)))
	subTop := decodeJSONFile(t, filepath.Join(subDir, cfInstanceFile))
	if subTop["guid"] == "PUB-GUID" || subTop["guid"] == nil {
		t.Errorf("subscriber guid = %v", subTop["guid"])
	}
	addons, _ := subTop["installedAddons"].([]any)
	if len(addons) != 1 {
		t.Fatalf("subscriber installedAddons = %v, want only create.jar", addons)
	}
	fps, _ := addons[0].(map[string]any)["filePaths"].([]any)
	if len(fps) != 1 || fps[0] != filepath.Join(subDir, "mods", "create.jar") {
		t.Errorf("subscriber filePaths = %v", fps)
	}

	// Publisher ships v2: replace a jar, drop a config, add a jar. Same pack ID.
	writeFile(t, pubDir, "mods/create.jar", "create v2")
	writeFile(t, pubDir, "mods/new.jar", "new mod")
	if err := removeFile(pubDir, "config/create.toml"); err != nil {
		t.Fatal(err)
	}
	v2, err := Publish(ctx, c, pubInst, PublishOptions{Note: "added new mod", PublishedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if v2.Version != 2 || v2.PackID != packID {
		t.Fatalf("v2 = version %d pack %s, want 2 %s", v2.Version, v2.PackID, packID)
	}

	// The player has a jar of their own in the subscriber, and Minecraft is open.
	writeFile(t, subDir, "mods/player-own.jar", "mine")
	busy := func(string) (bool, error) { return true, nil }
	out.Reset()
	out.WriteString(runSync(t, ctx, c, subLaunchers, busy))
	if !strings.Contains(out.String(), "waiting, Minecraft is running") {
		t.Errorf("busy sync output:\n%s", out.String())
	}
	if got, _ := readFile(t, subDir, "mods/create.jar"); got != "create v1" {
		t.Errorf("busy instance was updated: create.jar = %q", got)
	}

	// Game closed: the update applies. The player's own jar survives, and the
	// dropped config is deleted because the pack put it there.
	out.Reset()
	out.WriteString(runSync(t, ctx, c, subLaunchers, never))
	if !strings.Contains(out.String(), "updated") || !strings.Contains(out.String(), "from v1") {
		t.Errorf("update sync output:\n%s", out.String())
	}
	want := syncedOnly(tree(t, pubDir))
	want["mods/player-own.jar"] = "mine"
	sameTree(t, tree(t, subDir), want)

	// Running the sync again finds nothing to do.
	out.Reset()
	out.WriteString(runSync(t, ctx, c, subLaunchers, never))
	if !strings.Contains(out.String(), "up to date") {
		t.Errorf("third sync output:\n%s", out.String())
	}

	// A Modrinth pack: the subscriber has no Modrinth launcher, so it is reported, not installed.
	modRoot := t.TempDir()
	modDir := filepath.Join(modRoot, "profiles", "Vanilla Plus")
	writeFile(t, modDir, "mods/x.jar", "x")
	modInst := launcher.Instance{Launcher: launcher.NameModrinth, Name: "Vanilla Plus", Dir: modDir}
	if _, err := Publish(ctx, c, modInst, PublishOptions{Minecraft: "1.21.1", Loader: "fabric:0.16.9"}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	out.WriteString(runSync(t, ctx, c, subLaunchers, never))
	if !strings.Contains(out.String(), "in the Modrinth App") {
		t.Errorf("modrinth sync output:\n%s", out.String())
	}
}

func removeFile(dir, rel string) error {
	return os.Remove(filepath.Join(dir, filepath.FromSlash(rel)))
}

// runSync runs Sync with no Modrinth import folder and returns one line per result.
func runSync(t *testing.T, ctx context.Context, c *client.Client, ls []launcher.Launcher, running func(string) (bool, error)) string {
	t.Helper()
	res, err := Sync(ctx, c, ls, SyncOptions{Running: running})
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, r := range res {
		lines = append(lines, r.Line())
	}
	return strings.Join(lines, "\n")
}
