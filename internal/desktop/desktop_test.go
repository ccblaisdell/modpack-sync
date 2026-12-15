package desktop

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ccblaisdell/modpack-sync/internal/client"
	"github.com/ccblaisdell/modpack-sync/internal/config"
	"github.com/ccblaisdell/modpack-sync/internal/launcher"
	"github.com/ccblaisdell/modpack-sync/internal/notify"
	"github.com/ccblaisdell/modpack-sync/internal/pack"
	"github.com/ccblaisdell/modpack-sync/internal/server"
)

const testToken = "test-token"

// The subscriber PC in the rig reports itself with these example identifiers.
const (
	testPCID   = "pcsub001"
	testPCName = "Example Subscriber"
)

// rig is a Pack Share server, a publisher and a subscriber PC, all in temp
// folders, with the desktop service and its UI wired to a fake notifier.
type rig struct {
	t      *testing.T
	ctx    context.Context
	server string // pack server URL
	ui     string // UI URL
	uiHost string
	svc    *Service

	// notesMu guards notes, which the notifier writes from its own goroutine.
	notesMu    sync.Mutex
	notes      []string
	minecraft  bool // Minecraft is running
	appRunning bool // Modrinth App is running
	// unsharedDown makes GET /api/unshared fail, as if the server were unreachable
	// for that one request.
	unsharedDown bool
	// modsPuts counts the mod-list uploads the server has received.
	modsPuts atomic.Int64
	// dataDir is the Pack Share server's data folder, for tests that age its records.
	dataDir string

	pubCF   string // publisher CurseForge instances folder
	pubMR   string // publisher Modrinth data folder
	subCF   string // subscriber CurseForge instances folder
	subMR   string // subscriber Modrinth data folder
	imports string // shell .mrpack folder
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func newRig(t *testing.T) *rig {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	packSrv, err := server.New(server.Config{
		DataDir:      dataDir,
		PublishToken: testToken,
		Logger:       quietLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{
		t:       t,
		ctx:     context.Background(),
		dataDir: dataDir,
		pubCF:   filepath.Join(root, "pub-cf"),
		pubMR:   filepath.Join(root, "pub-mr"),
		subCF:   filepath.Join(root, "sub-cf"),
		subMR:   filepath.Join(root, "sub-mr"),
		imports: filepath.Join(root, "imports"),
	}
	packHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/api/unshared" && r.unsharedDown {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		if req.Method == http.MethodPut && strings.Contains(req.URL.Path, "/mods/") {
			r.modsPuts.Add(1)
		}
		packSrv.ServeHTTP(w, req)
	}))
	t.Cleanup(packHTTP.Close)
	r.server = packHTTP.URL
	for _, d := range []string{r.pubCF, r.pubMR, r.subCF, r.subMR, r.imports} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	notifier := notify.Func(func(title, body string) error {
		if title != NotifyTitle {
			t.Errorf("notification title = %q", title)
		}
		r.appendNote(body)
		return nil
	})
	r.svc = New(Options{
		Config: config.Config{
			Server: r.server, PublishToken: testToken, HostToken: testToken, PollSeconds: 60,
			PCID: testPCID, PCName: testPCName,
		},
		ImportsDir: r.imports,
		Launchers: func() []launcher.Launcher {
			return []launcher.Launcher{
				launcher.CurseForge{InstancesDir: r.subCF},
				launcher.Modrinth{DataDir: r.subMR},
			}
		},
		Notifier:   notifier,
		Running:    func(string) (bool, error) { return r.minecraft, nil },
		AppRunning: func() (bool, error) { return r.appRunning, nil },
		Logger:     quietLogger(),
	})

	// The UI is served with its own address as the only accepted Host.
	ui := httptest.NewUnstartedServer(nil)
	r.uiHost = ui.Listener.Addr().String()
	ui.Config.Handler = Handler(r.svc, r.uiHost)
	ui.Start()
	t.Cleanup(ui.Close)
	r.ui = ui.URL
	return r
}

func (r *rig) client() *client.Client {
	return client.New(r.server, testToken)
}

// writeFiles puts the given files (relative paths) under dir.
func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// publishCF publishes a CurseForge instance named name as its next version.
func (r *rig) publishCF(name, note string, mods map[string]string) {
	r.t.Helper()
	dir := filepath.Join(r.pubCF, name)
	writeFiles(r.t, dir, mods)
	top := map[string]any{
		"name":            name,
		"installPath":     dir + string(filepath.Separator),
		"guid":            "PUB-" + name,
		"gameVersion":     "1.20.1",
		"baseModLoader":   map[string]any{"name": "fabric-0.16.9"},
		"installedAddons": []any{},
	}
	data, err := json.Marshal(top)
	if err != nil {
		r.t.Fatal(err)
	}
	writeFiles(r.t, dir, map[string]string{"minecraftinstance.json": string(data)})
	inst := launcher.Instance{Launcher: launcher.NameCurseForge, Name: name, Dir: dir}
	if _, err := pack.Publish(r.ctx, r.client(), inst, pack.PublishOptions{Note: note, PublishedBy: "test"}); err != nil {
		r.t.Fatal(err)
	}
}

// publishMR publishes a Modrinth instance named name as its next version.
func (r *rig) publishMR(name, note string, mods map[string]string) {
	r.t.Helper()
	dir := filepath.Join(r.pubMR, "profiles", name)
	writeFiles(r.t, dir, mods)
	inst := launcher.Instance{Launcher: launcher.NameModrinth, Name: name, Dir: dir}
	_, err := pack.Publish(r.ctx, r.client(), inst, pack.PublishOptions{
		Note: note, Minecraft: "1.21.1", Loader: "fabric:0.16.9", PublishedBy: "test",
	})
	if err != nil {
		r.t.Fatal(err)
	}
}

// packID returns the pack ID the publisher remembers for an instance.
func (r *rig) packID(dir string) string {
	r.t.Helper()
	st, ok, err := pack.ReadState(dir)
	if err != nil || !ok {
		r.t.Fatalf("publisher state in %s: ok=%v err=%v", dir, ok, err)
	}
	return st.PackID
}

// pretendImported stands in for the user importing a shell .mrpack: the new
// instance carries the marker at the version it was given.
func (r *rig) pretendImported(name string, packID string, version int) string {
	r.t.Helper()
	dir := filepath.Join(r.subMR, "profiles", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		r.t.Fatal(err)
	}
	data, err := json.Marshal(pack.State{PackID: packID, Version: version, Managed: map[string]string{}})
	if err != nil {
		r.t.Fatal(err)
	}
	writeFiles(r.t, dir, map[string]string{pack.StateFile: string(data)})
	return dir
}

func (r *rig) contains(substr string) int {
	n := 0
	for _, note := range r.notesSnapshot() {
		if strings.Contains(note, substr) {
			n++
		}
	}
	return n
}

func TestNotificationsForInstallWaitAndUpdate(t *testing.T) {
	r := newRig(t)
	mods := map[string]string{"mods/create.jar": "create v1"}

	r.publishCF("Skyblock", "first", mods)
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()
	if r.contains("Skyblock v1 installed: first") != 1 {
		t.Fatalf("install notices = %q", r.notesSnapshot())
	}

	// A new version while Minecraft is open: one waiting notice, however many passes run.
	r.clearNotes()
	r.minecraft = true
	mods["mods/create.jar"] = "create v2"
	r.publishCF("Skyblock", "second", mods)
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()
	if n := r.contains("Skyblock v2 will install after you close Minecraft"); n != 1 {
		t.Fatalf("waiting notices = %d, notes %q", n, r.notesSnapshot())
	}

	// Minecraft closed: the update installs and says so.
	r.minecraft = false
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()
	if r.contains("Skyblock v2 installed: second") != 1 {
		t.Fatalf("update notices = %q", r.notesSnapshot())
	}
}

func TestModrinthShellNoticeOnceThenPoke(t *testing.T) {
	r := newRig(t)
	r.publishMR("Vanilla Plus", "first", map[string]string{"mods/x.jar": "x1"})
	packID := r.packID(filepath.Join(r.pubMR, "profiles", "Vanilla Plus"))

	// First pass offers the shell .mrpack, with one notice.
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()
	shell := pack.ShellMRPackPath(r.imports, "Vanilla Plus")
	if _, err := os.Stat(shell); err != nil {
		t.Fatalf("shell not written: %v", err)
	}
	if r.contains("Vanilla Plus is ready to add to Modrinth: open Pack Share") != 1 {
		t.Fatalf("shell notices = %q", r.notesSnapshot())
	}
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()
	if r.contains("ready to add to Modrinth") != 1 {
		t.Fatalf("shell notice repeated: %q", r.notesSnapshot())
	}

	// The user imports it; the next version updates the instance while the
	// Modrinth App is closed, so the instance is remembered for a poke.
	dir := r.pretendImported("Vanilla Plus", packID, 1)
	r.publishMR("Vanilla Plus", "added x2", map[string]string{"mods/x.jar": "x1", "mods/y.jar": "y"})
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()
	if r.contains("Vanilla Plus v2 installed: added x2") != 1 {
		t.Fatalf("modrinth update notices = %q", r.notesSnapshot())
	}
	if got := r.svc.poker.Pending(); len(got) != 1 || got[0] != dir {
		t.Fatalf("pending pokes = %v, want [%s]", got, dir)
	}
	if _, err := os.Stat(filepath.Join(dir, "mods", "y.jar")); err != nil {
		t.Fatalf("update not applied: %v", err)
	}

	// The Modrinth App starts: the next pass pokes the folder and forgets it.
	r.appRunning = true
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()
	if got := r.svc.poker.Pending(); len(got) != 0 {
		t.Fatalf("pokes still pending after the app started: %v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "mods", pack.PokeFile)); !os.IsNotExist(err) {
		t.Fatalf("poke file should be deleted after poking, stat err = %v", err)
	}
}

// The state API reports packs and instances after one sync pass.
func TestStateAPIReportsPacksAndLocalInstances(t *testing.T) {
	r := newRig(t)
	r.publishCF("Skyblock", "first", map[string]string{"mods/create.jar": "c"})
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()

	resp, err := http.Get(r.ui + "/api/state")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var st State
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	if !st.ServerOK || !st.CanPublish {
		t.Errorf("server_ok=%v can_publish=%v", st.ServerOK, st.CanPublish)
	}
	if len(st.Packs) != 1 || st.Packs[0].Name != "Skyblock" || st.Packs[0].Version != 1 ||
		st.Packs[0].Note != "first" || st.Packs[0].Status != StatusUpToDate {
		t.Errorf("packs = %+v", st.Packs)
	}
	if len(st.Local) != 1 || st.Local[0].Instance != "curseforge/Skyblock" ||
		st.Local[0].PackID == "" || st.Local[0].InstalledVersion != 1 || st.Local[0].PublishedVersion != 1 {
		t.Errorf("local = %+v", st.Local)
	}
}

func TestStateAPIWithServerDown(t *testing.T) {
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	ui := httptest.NewUnstartedServer(nil)
	svc := New(Options{
		Config:     config.Config{Server: gone.URL, PollSeconds: 60},
		ImportsDir: t.TempDir(),
		Launchers:  func() []launcher.Launcher { return nil },
		Logger:     quietLogger(),
	})
	ui.Config.Handler = Handler(svc, ui.Listener.Addr().String())
	ui.Start()
	defer ui.Close()

	resp, err := http.Get(ui.URL + "/api/state")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var st State
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	if st.ServerOK || st.CanPublish || st.Error == "" {
		t.Errorf("state = %+v", st)
	}
}

func TestStateReportsFallbackServer(t *testing.T) {
	r := newRig(t)
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	svc := New(Options{
		Config:     config.Config{Server: gone.URL, PublishToken: testToken, PollSeconds: 60, FallbackServers: []string{r.server}},
		ImportsDir: r.imports,
		Launchers:  func() []launcher.Launcher { return nil },
		Logger:     quietLogger(),
	})
	st := svc.State(r.ctx)
	if !st.ServerOK || !st.OnFallback || st.ActiveServer != r.server || st.Server != gone.URL {
		t.Errorf("state = server %q active %q on_fallback=%v server_ok=%v, want the fallback in use",
			st.Server, st.ActiveServer, st.OnFallback, st.ServerOK)
	}

	// With the primary reachable, the state reports it and no fallback.
	primary := New(Options{
		Config:     config.Config{Server: r.server, PublishToken: testToken, PollSeconds: 60, FallbackServers: []string{gone.URL}},
		ImportsDir: r.imports,
		Launchers:  func() []launcher.Launcher { return nil },
		Logger:     quietLogger(),
	})
	st = primary.State(r.ctx)
	if !st.ServerOK || st.OnFallback || st.ActiveServer != r.server {
		t.Errorf("state = active %q on_fallback=%v server_ok=%v, want the primary", st.ActiveServer, st.OnFallback, st.ServerOK)
	}
}

func TestCSRFGuard(t *testing.T) {
	r := newRig(t)
	cases := []struct {
		name   string
		host   string // Host header; empty keeps the UI's own
		header string // X-PackShare value; empty means not sent
		origin string // Origin; empty means not sent
		want   int
	}{
		{"no header", "", "", "", http.StatusForbidden},
		{"cross-site origin", "", "1", "http://evil.example", http.StatusForbidden},
		{"null origin", "", "1", "null", http.StatusForbidden},
		{"own origin", "", "1", "http://" + r.uiHost, http.StatusAccepted},
		{"no origin", "", "1", "", http.StatusAccepted},
		{"rebinding host", "evil.example:47800", "1", "", http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, r.ui+"/api/sync-now", strings.NewReader("{}"))
			if err != nil {
				t.Fatal(err)
			}
			if tc.host != "" {
				req.Host = tc.host
			}
			if tc.header != "" {
				req.Header.Set("X-PackShare", tc.header)
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Errorf("status = %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}
}

func TestRevealOnlyInsideImports(t *testing.T) {
	r := newRig(t)
	outside := filepath.Join(t.TempDir(), "secret.mrpack")
	writeFiles(t, filepath.Dir(outside), map[string]string{filepath.Base(outside): "x"})
	for _, path := range []string{outside, filepath.Join(r.imports, "..", "x.mrpack"), filepath.Join(r.imports, "notes.txt")} {
		if err := r.svc.Reveal(path); err == nil {
			t.Errorf("Reveal(%q) allowed", path)
		}
	}
}

// appendNote records a notification body; the notifier calls it from a goroutine.
func (r *rig) appendNote(body string) {
	r.notesMu.Lock()
	defer r.notesMu.Unlock()
	r.notes = append(r.notes, body)
}

// notesSnapshot returns a copy of the notification bodies seen so far.
func (r *rig) notesSnapshot() []string {
	r.notesMu.Lock()
	defer r.notesMu.Unlock()
	return append([]string(nil), r.notes...)
}

// clearNotes forgets the notification bodies seen so far.
func (r *rig) clearNotes() {
	r.notesMu.Lock()
	defer r.notesMu.Unlock()
	r.notes = nil
}
