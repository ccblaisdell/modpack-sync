package desktop

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/ccblaisdell/modpack-sync/internal/launcher"
	"github.com/ccblaisdell/modpack-sync/internal/pack"
)

const unsharedNotice = "Skyblock is no longer shared. Your copy stays on this PC"

// assertUnsharedMarker checks that the marker has dropped the pack ID and kept
// what it was, and that the instance's own file is still there.
func assertUnsharedMarker(t *testing.T, dir, packID string) {
	t.Helper()
	st, ok, err := pack.ReadState(dir)
	if err != nil || !ok {
		t.Fatalf("marker in %s: ok=%v err=%v", dir, ok, err)
	}
	if st.PackID != "" {
		t.Errorf("pack_id still set: %q", st.PackID)
	}
	if st.PreviousPackID != packID {
		t.Errorf("previous_pack_id = %q, want %q", st.PreviousPackID, packID)
	}
	if st.UnsharedAt == nil {
		t.Errorf("unshared_at not set")
	}
	if st.Version != 1 {
		t.Errorf("version = %d, want 1", st.Version)
	}
}

func TestUnsharePublisherCopyNoticeOnce(t *testing.T) {
	r := newRig(t)
	r.publishCF("Skyblock", "first", map[string]string{"mods/create.jar": "create v1"})
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()
	id := r.packID(filepath.Join(r.pubCF, "Skyblock"))
	dir := filepath.Join(r.subCF, "Skyblock")

	// The publisher unshares from the window. Its own copy gets the same treatment.
	r.clearNotes()
	if _, err := r.svc.Unshare(r.ctx, id); err != nil {
		t.Fatalf("Unshare: %v", err)
	}
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()
	if n := r.contains(unsharedNotice); n != 1 {
		t.Fatalf("unshared notices = %d, notes %q", n, r.notesSnapshot())
	}
	assertUnsharedMarker(t, dir, id)
	if got, err := os.ReadFile(filepath.Join(dir, "mods", "create.jar")); err != nil || string(got) != "create v1" {
		t.Fatalf("instance file changed or missing: %q %v", got, err)
	}

	// Later passes say nothing more.
	for range 2 {
		r.svc.pass(r.ctx)
		r.svc.notifyWG.Wait()
	}
	if n := r.contains("no longer shared"); n != 1 {
		t.Fatalf("notice repeated: %q", r.notesSnapshot())
	}

	// The UI shows the copy as no longer shared, and no pack is listed.
	st := r.svc.State(r.ctx)
	if len(st.Packs) != 0 {
		t.Errorf("packs = %+v, want none", st.Packs)
	}
	var found bool
	for _, l := range st.Local {
		if l.Instance == "curseforge/Skyblock" {
			found = true
			if l.PackID != "" || l.PreviousPackID != id || l.UnsharedAt == nil {
				t.Errorf("local view = %+v", l)
			}
		}
	}
	if !found {
		t.Fatalf("local instance missing from state: %+v", st.Local)
	}

	// The copy can be shared again, and that makes a new pack.
	res, err := r.svc.Publish(r.ctx, PublishRequest{Instance: "curseforge/Skyblock", Note: "again"})
	if err != nil {
		t.Fatalf("re-share: %v", err)
	}
	if res.PackID == id || res.Version != 1 {
		t.Fatalf("re-share = %+v, want a new pack at version 1", res)
	}
}

func TestUnsharedNoticeWaitsForServer(t *testing.T) {
	r := newRig(t)
	r.publishCF("Skyblock", "first", map[string]string{"mods/create.jar": "create v1"})
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()
	id := r.packID(filepath.Join(r.pubCF, "Skyblock"))
	dir := filepath.Join(r.subCF, "Skyblock")

	// Another PC unshares the pack.
	if _, err := r.client().Unshare(r.ctx, id); err != nil {
		t.Fatal(err)
	}

	// This PC cannot reach the list of unshared packs: nothing changes.
	r.unsharedDown = true
	r.clearNotes()
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()
	if len(r.notesSnapshot()) != 0 {
		t.Fatalf("notices while the server is down: %q", r.notesSnapshot())
	}
	if st, _, _ := pack.ReadState(dir); st.PackID != id {
		t.Fatalf("marker changed while the server was down: pack_id %q", st.PackID)
	}

	// Once the server answers, the copy is marked and told once.
	r.unsharedDown = false
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()
	if n := r.contains(unsharedNotice); n != 1 {
		t.Fatalf("unshared notices = %d, notes %q", n, r.notesSnapshot())
	}
	assertUnsharedMarker(t, dir, id)
}

func TestReusedPackIDIsNotStripped(t *testing.T) {
	r := newRig(t)
	r.publishCF("Skyblock", "first", map[string]string{"mods/create.jar": "create v1"})
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()
	id := r.packID(filepath.Join(r.pubCF, "Skyblock"))
	if _, err := r.client().Unshare(r.ctx, id); err != nil {
		t.Fatal(err)
	}

	// The publisher shares the same ID again before this PC syncs.
	r.publishCF("Skyblock", "again", map[string]string{"mods/create.jar": "create v1"})
	r.clearNotes()
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()
	if n := r.contains("no longer shared"); n != 0 {
		t.Fatalf("re-shared pack was marked unshared: %q", r.notesSnapshot())
	}
	if st, _, _ := pack.ReadState(filepath.Join(r.subCF, "Skyblock")); st.PackID != id {
		t.Fatalf("pack_id = %q, want %q", st.PackID, id)
	}
}

func TestUnshareEndpointCSRFGuard(t *testing.T) {
	r := newRig(t)
	r.publishCF("Skyblock", "first", map[string]string{"mods/create.jar": "c"})
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()
	id := r.packID(filepath.Join(r.pubCF, "Skyblock"))
	body := []byte(`{"pack_id":"` + id + `"}`)

	post := func(host, header, origin string) int {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, r.ui+"/api/unshare", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if host != "" {
			req.Host = host
		}
		if header != "" {
			req.Header.Set("X-PackShare", header)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	listed := func() bool {
		t.Helper()
		packs, err := r.client().ListPacks(r.ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range packs {
			if p.PackID == id {
				return true
			}
		}
		return false
	}

	refused := []struct {
		name         string
		host, header string
		origin       string
	}{
		{"no header", "", "", ""},
		{"cross-site origin", "", "1", "http://evil.example"},
		{"rebinding host", "evil.example:47800", "1", ""},
	}
	for _, tc := range refused {
		if got := post(tc.host, tc.header, tc.origin); got != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", tc.name, got)
		}
	}
	if !listed() {
		t.Fatal("a refused request unshared the pack")
	}

	if got := post("", "1", "http://"+r.uiHost); got != http.StatusOK {
		t.Fatalf("own origin: status %d, want 200", got)
	}
	if listed() {
		t.Fatal("pack still listed after unshare")
	}
}

func TestStateIncludesModifiedAndLauncherInstalled(t *testing.T) {
	r := newRig(t)
	r.publishCF("Skyblock", "first", map[string]string{"mods/create.jar": "c"})
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()

	st := r.svc.State(r.ctx)
	if len(st.Local) != 1 || st.Local[0].Modified.IsZero() {
		t.Fatalf("local modified missing: %+v", st.Local)
	}
	raw, err := json.Marshal(st.Local[0])
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil || fields["modified"] == nil {
		t.Fatalf("state JSON has no modified field: %s", raw)
	}
	if len(st.Launchers) != 2 || !st.Launchers[0].Installed || !st.Launchers[1].Installed {
		t.Errorf("launchers = %+v, want both installed", st.Launchers)
	}

	missing := filepath.Join(t.TempDir(), "not-here")
	got := launcherViews([]launcher.Launcher{
		launcher.Modrinth{DataDir: missing},
		launcher.CurseForge{InstancesDir: t.TempDir()},
	})
	if got[0].Installed || !got[1].Installed {
		t.Errorf("launcherViews = %+v, want Modrinth missing and CurseForge installed", got)
	}
}
