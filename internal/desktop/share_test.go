package desktop

import (
	"bytes"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/client"
	"github.com/ccblaisdell/modpack-sync/internal/version"
)

// addLocalCF creates a CurseForge instance on the subscriber PC that no pack owns yet.
func (r *rig) addLocalCF(name string, mods map[string]string) {
	r.t.Helper()
	dir := filepath.Join(r.subCF, name)
	files := map[string]string{
		"minecraftinstance.json": `{"name":"` + name + `","gameVersion":"1.20.1","baseModLoader":{"name":"fabric-0.16.9"},"installedAddons":[]}`,
	}
	for k, v := range mods {
		files[k] = v
	}
	writeFiles(r.t, dir, files)
}

// ownInventory returns this PC's entry from the server's PC list, or nil.
func (r *rig) ownInventory() *client.PC {
	r.t.Helper()
	pcs, err := r.client().ListPCs(r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	for i := range pcs {
		if pcs[i].PCID == testPCID {
			return &pcs[i]
		}
	}
	return nil
}

// waitFor polls cond for up to five seconds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// ownRequests returns this PC's publish requests, newest first.
func (r *rig) ownRequests() []client.ShareRequest {
	r.t.Helper()
	reqs, err := r.client().ListRequests(r.ctx, testPCID)
	if err != nil {
		r.t.Fatal(err)
	}
	return reqs
}

func TestInventoryPushedEachPassWithToken(t *testing.T) {
	saved := version.Version
	version.Version = "1.2.3"
	t.Cleanup(func() { version.Version = saved })
	r := newRig(t)
	r.publishCF("Skyblock", "first", map[string]string{"mods/create.jar": "c"})
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()

	pc := r.ownInventory()
	if pc == nil {
		t.Fatal("this PC did not report to the server")
	}
	if pc.PCName != testPCName || pc.AppVersion != version.Version {
		t.Errorf("pc = %+v", pc)
	}
	if len(pc.Instances) != 1 {
		t.Fatalf("instances = %+v", pc.Instances)
	}
	in := pc.Instances[0]
	wantID := r.packID(filepath.Join(r.pubCF, "Skyblock"))
	if in.Launcher != "curseforge" || in.Name != "Skyblock" || in.PackID != wantID || in.ModsCount != 1 || in.Minecraft != "1.20.1" {
		t.Errorf("instance = %+v, want Skyblock shared as %s with one mod", in, wantID)
	}

	// The next pass sends the new instance too.
	r.addLocalCF("Scratch", map[string]string{"mods/a.jar": "a", "mods/b.jar": "b", "mods/notes.txt": "x"})
	r.svc.pass(r.ctx)
	if pc := r.ownInventory(); pc == nil || len(pc.Instances) != 2 {
		t.Fatalf("second pass did not refresh the inventory: %+v", pc)
	}
	for _, in := range r.ownInventory().Instances {
		if in.Name == "Scratch" && (in.PackID != "" || in.ModsCount != 2) {
			t.Errorf("Scratch = %+v, want unshared with two .jar mods", in)
		}
	}
}

func TestInventoryNotSentWithoutToken(t *testing.T) {
	r := newRig(t)
	r.svc.opts.Config.PublishToken = ""
	r.addLocalCF("Scratch", map[string]string{"mods/a.jar": "a"})
	r.svc.pass(r.ctx)
	if pc := r.ownInventory(); pc != nil {
		t.Fatalf("a PC without a publish token reported: %+v", pc)
	}
}

func TestRequestWorkerPublishesWithNote(t *testing.T) {
	r := newRig(t)
	r.addLocalCF("Scratch", map[string]string{"mods/a.jar": "a"})
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()
	r.clearNotes()

	if _, err := r.client().CreateRequest(r.ctx, client.NewShareRequest{
		PCID: testPCID, Instance: "curseforge/Scratch", Note: "added A", RequestedBy: "Example Laptop",
	}); err != nil {
		t.Fatal(err)
	}
	r.svc.checkRequests(r.ctx)
	r.svc.notifyWG.Wait()

	reqs := r.ownRequests()
	if len(reqs) != 1 || reqs[0].Status != client.RequestDone || reqs[0].PackID == "" || reqs[0].Version != 1 {
		t.Fatalf("request after the worker = %+v", reqs)
	}
	packs, err := r.client().ListPacks(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range packs {
		if p.PackID == reqs[0].PackID {
			found = true
			if p.Note != "added A" || p.Name != "Scratch" || p.LatestVersion != 1 {
				t.Errorf("published pack = %+v", p)
			}
		}
	}
	if !found {
		t.Errorf("pack %s not on the server", reqs[0].PackID)
	}
	if n := r.contains("Example Laptop shared Scratch from this PC"); n != 1 {
		t.Errorf("notification count = %d, notes %q", n, r.notesSnapshot())
	}
}

func TestRequestWorkerFailsForMissingInstance(t *testing.T) {
	r := newRig(t)
	r.svc.pass(r.ctx)
	if _, err := r.client().CreateRequest(r.ctx, client.NewShareRequest{
		PCID: testPCID, Instance: "curseforge/Gone", Note: "x", RequestedBy: "Example Laptop",
	}); err != nil {
		t.Fatal(err)
	}
	r.svc.checkRequests(r.ctx)
	reqs := r.ownRequests()
	if len(reqs) != 1 || reqs[0].Status != client.RequestFailed || !strings.Contains(reqs[0].Message, "Gone") {
		t.Fatalf("request = %+v, want failed naming the instance", reqs)
	}
	if r.contains("shared") != 0 {
		t.Errorf("a failed request was announced: %q", r.notesSnapshot())
	}
}

func TestRequestWorkerFailsModrinthWithoutMinecraftVersion(t *testing.T) {
	r := newRig(t)
	writeFiles(t, filepath.Join(r.subMR, "profiles", "Bare"), map[string]string{"mods/a.jar": "a"})
	r.svc.pass(r.ctx)
	if _, err := r.client().CreateRequest(r.ctx, client.NewShareRequest{
		PCID: testPCID, Instance: "modrinth/Bare", Note: "x", RequestedBy: "Example Laptop",
	}); err != nil {
		t.Fatal(err)
	}
	r.svc.checkRequests(r.ctx)
	reqs := r.ownRequests()
	if len(reqs) != 1 || reqs[0].Status != client.RequestFailed || !strings.Contains(reqs[0].Message, "Minecraft version is unknown") {
		t.Fatalf("request = %+v, want failed for the unknown Minecraft version", reqs)
	}
}

// TestRequestWorkerAndUIPublishShareOneLock holds the publish lock, starts a
// request, and checks that it waits: no publish runs while the lock is held.
func TestRequestWorkerAndUIPublishShareOneLock(t *testing.T) {
	r := newRig(t)
	r.addLocalCF("Scratch", map[string]string{"mods/a.jar": "a"})
	r.svc.pass(r.ctx)
	if _, err := r.client().CreateRequest(r.ctx, client.NewShareRequest{
		PCID: testPCID, Instance: "curseforge/Scratch", Note: "x", RequestedBy: "Example Laptop",
	}); err != nil {
		t.Fatal(err)
	}

	r.svc.publishMu.Lock()
	done := make(chan struct{})
	go func() {
		r.svc.checkRequests(r.ctx)
		close(done)
	}()
	waitFor(t, "the request to be marked publishing", func() bool {
		reqs := r.ownRequests()
		return len(reqs) == 1 && reqs[0].Status == client.RequestPublishing
	})
	packs, err := r.client().ListPacks(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(packs) != 0 {
		t.Fatalf("a pack was published while the lock was held: %+v", packs)
	}
	select {
	case <-done:
		t.Fatal("the request finished while the lock was held")
	default:
	}

	r.svc.publishMu.Unlock()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the request did not finish after the lock was released")
	}
	if reqs := r.ownRequests(); reqs[0].Status != client.RequestDone {
		t.Errorf("status = %s, want done", reqs[0].Status)
	}
}

func TestRequestPublishEndpointCSRFGuard(t *testing.T) {
	r := newRig(t)
	r.addLocalCF("Scratch", map[string]string{"mods/a.jar": "a"})
	r.svc.pass(r.ctx)

	body := []byte(`{"pc_id":"` + testPCID + `","instance":"curseforge/Scratch","note":"x"}`)
	cases := []struct {
		name   string
		host   string
		header string
		origin string
		body   []byte
		want   int
	}{
		{"no header", "", "", "", body, http.StatusForbidden},
		{"cross-site origin", "", "1", "http://evil.example", body, http.StatusForbidden},
		{"rebinding host", "evil.example:47800", "1", "", body, http.StatusForbidden},
		{"own origin", "", "1", "http://" + r.uiHost, body, http.StatusAccepted},
		{"missing pc", "", "1", "", []byte(`{"instance":"curseforge/Scratch"}`), http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, r.ui+"/api/request-publish", bytes.NewReader(tc.body))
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
	if n := len(r.ownRequests()); n != 1 {
		t.Errorf("requests stored = %d, want only the one allowed call", n)
	}
}

func TestStateListsOtherPCsAndRequests(t *testing.T) {
	r := newRig(t)
	r.publishCF("Skyblock", "first", map[string]string{"mods/create.jar": "c"})
	r.svc.pass(r.ctx)
	r.svc.notifyWG.Wait()
	sharedID := r.packID(filepath.Join(r.pubCF, "Skyblock"))

	other := client.PCInventory{PCName: "Example Laptop", AppVersion: "0.3.0", Instances: []client.PCInstance{
		{Launcher: "modrinth", Name: "Bare", Minecraft: "1.21.1", Loader: "fabric", ModsCount: 2, Modified: time.Now()},
		{Launcher: "curseforge", Name: "Skyblock", Minecraft: "1.20.1", PackID: sharedID, ModsCount: 1},
	}}
	const otherID = "pcoth001"
	if _, err := r.client().PutPC(r.ctx, otherID, other); err != nil {
		t.Fatal(err)
	}
	created, err := r.client().CreateRequest(r.ctx, client.NewShareRequest{
		PCID: otherID, Instance: "modrinth/Bare", Note: "added Create", RequestedBy: testPCName,
	})
	if err != nil {
		t.Fatal(err)
	}

	st := r.svc.State(r.ctx)
	if len(st.PCs) != 1 || st.PCs[0].PCID != otherID {
		t.Fatalf("pcs = %+v, want only the other PC", st.PCs)
	}
	pc := st.PCs[0]
	if pc.Name != "Example Laptop" || !pc.Online || len(pc.Instances) != 2 {
		t.Errorf("other PC = %+v", pc)
	}
	bare, skyblock := pc.Instances[0], pc.Instances[1]
	if bare.Instance != "modrinth/Bare" || bare.Shared || bare.PackID != "" {
		t.Errorf("unshared instance = %+v", bare)
	}
	if skyblock.Instance != "curseforge/Skyblock" || !skyblock.Shared || skyblock.PublishedVersion != 1 {
		t.Errorf("shared instance = %+v", skyblock)
	}
	found := false
	for _, q := range st.Requests {
		if q.ID == created.ID && q.Status == client.RequestPending {
			found = true
		}
	}
	if !found {
		t.Errorf("request %s missing from state: %+v", created.ID, st.Requests)
	}
}

func TestPCOnlineWithinThreeMinutes(t *testing.T) {
	r := newRig(t)
	now := time.Now()
	pcs := []client.PC{
		{PCID: "pcoff001", PCName: "Example Tablet", LastSeen: now.Add(-10 * time.Minute)},
		{PCID: "pcon0001", PCName: "Example Desk", LastSeen: now.Add(-2 * time.Minute)},
		{PCID: testPCID, PCName: testPCName, LastSeen: now},
	}
	views := r.svc.pcViews(pcs, nil, now)
	if len(views) != 2 {
		t.Fatalf("views = %+v, want the two other PCs", views)
	}
	if views[0].Online || !views[1].Online {
		t.Errorf("online flags = %v, %v; want offline then online", views[0].Online, views[1].Online)
	}
}
