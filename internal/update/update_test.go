package update

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// release serves a fake release: files by asset name, signed with key.
type release struct {
	files   map[string][]byte
	version string
	key     ed25519.PrivateKey
	tamper  string // asset whose served bytes differ from the signed checksum
}

func (r release) handler() http.Handler {
	m := Manifest{Version: r.version, Files: map[string]string{}}
	for name, data := range r.files {
		sum := sha256.Sum256(data)
		m.Files[name] = hex.EncodeToString(sum[:])
	}
	body, _ := json.Marshal(m)
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(r.key, body))
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		name := strings.TrimPrefix(req.URL.Path, "/")
		switch {
		case name == "manifest.json":
			w.Write(body)
		case name == "manifest.json.sig":
			w.Write([]byte(sig))
		case name == r.tamper:
			w.Write([]byte("evil"))
		default:
			if data, ok := r.files[name]; ok {
				w.Write(data)
				return
			}
			http.NotFound(w, req)
		}
	})
}

func keys(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func setup(t *testing.T, r release, goos string) (*Updater, string) {
	t.Helper()
	srv := httptest.NewServer(r.handler())
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	exe := filepath.Join(dir, "packshare")
	if goos == "windows" {
		exe = filepath.Join(dir, "packshare-app.exe")
		os.WriteFile(filepath.Join(dir, "packshare.exe"), []byte("old console"), 0o755)
	}
	os.WriteFile(exe, []byte("old"), 0o755)
	return &Updater{BaseURL: srv.URL, Current: "1.0.0", GOOS: goos, GOARCH: "amd64", ExePath: exe}, dir
}

func TestUpdatesWhenSignedAndNewer(t *testing.T) {
	pub, priv := keys(t)
	r := release{version: "1.1.0", key: priv, files: map[string][]byte{"packshare-linux-amd64": []byte("new build")}}
	u, dir := setup(t, r, "linux")
	u.PublicKey = pub
	res, err := u.Check(context.Background())
	if err != nil || !res.Updated || res.Latest != "1.1.0" {
		t.Fatalf("res %+v err %v", res, err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "packshare"))
	if string(got) != "new build" {
		t.Errorf("file = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "packshare.new")); err == nil {
		t.Error("staging file left behind")
	}
}

func TestWindowsReplacesBothBuilds(t *testing.T) {
	pub, priv := keys(t)
	r := release{version: "1.0.1", key: priv, files: map[string][]byte{
		"packshare-windows-amd64.exe":     []byte("new console"),
		"packshare-app-windows-amd64.exe": []byte("new app"),
	}}
	u, dir := setup(t, r, "windows")
	u.PublicKey = pub
	if res, err := u.Check(context.Background()); err != nil || !res.Updated {
		t.Fatalf("res %+v err %v", res, err)
	}
	for file, want := range map[string]string{"packshare.exe": "new console", "packshare-app.exe": "new app", "packshare.exe.old": "old console", "packshare-app.exe.old": "old"} {
		got, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", file, got, err, want)
		}
	}
}

func TestRejectsWrongSignature(t *testing.T) {
	pub, _ := keys(t)
	_, otherPriv := keys(t) // signed by a key the app does not trust
	r := release{version: "9.0.0", key: otherPriv, files: map[string][]byte{"packshare-linux-amd64": []byte("evil")}}
	u, dir := setup(t, r, "linux")
	u.PublicKey = pub
	if _, err := u.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("err = %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "packshare")); string(got) != "old" {
		t.Errorf("file changed to %q", got)
	}
}

func TestRejectsChecksumMismatchAndKeepsOldFiles(t *testing.T) {
	pub, priv := keys(t)
	r := release{version: "1.2.0", key: priv, tamper: "packshare-app-windows-amd64.exe", files: map[string][]byte{
		"packshare-windows-amd64.exe":     []byte("new console"),
		"packshare-app-windows-amd64.exe": []byte("new app"),
	}}
	u, dir := setup(t, r, "windows")
	u.PublicKey = pub
	if _, err := u.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("err = %v", err)
	}
	for _, f := range []string{"packshare.exe", "packshare-app.exe"} {
		if got, _ := os.ReadFile(filepath.Join(dir, f)); !strings.HasPrefix(string(got), "old") {
			t.Errorf("%s changed to %q", f, got)
		}
	}
	for _, f := range []string{"packshare.exe.new", "packshare-app.exe.new"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Errorf("%s left behind", f)
		}
	}
}

func TestIgnoresOlderSameAndDevBuilds(t *testing.T) {
	pub, priv := keys(t)
	for name, tc := range map[string]struct{ latest, current string }{
		"older": {"0.9.0", "1.0.0"}, "same": {"1.0.0", "1.0.0"}, "dev": {"2.0.0", "dev"}, "junk": {"banana", "1.0.0"},
	} {
		r := release{version: tc.latest, key: priv, files: map[string][]byte{"packshare-linux-amd64": []byte("x")}}
		u, dir := setup(t, r, "linux")
		u.PublicKey, u.Current = pub, tc.current
		res, err := u.Check(context.Background())
		if err != nil || res.Updated {
			t.Errorf("%s: res %+v err %v", name, res, err)
		}
		if got, _ := os.ReadFile(filepath.Join(dir, "packshare")); string(got) != "old" {
			t.Errorf("%s: file changed", name)
		}
	}
}

func TestVersionOrdering(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{{"1.0.1", "1.0.0", true}, {"1.10.0", "1.9.9", true}, {"v2.0.0", "1.9.9", true}, {"1.0.0", "1.0.0", false}, {"1.0", "0.9.0", false}} {
		if got := newer(tc.a, tc.b); got != tc.want {
			t.Errorf("newer(%q, %q) = %v", tc.a, tc.b, got)
		}
	}
}

func TestSupervised(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if !supervised("darwin", "com.packshare.app", env(map[string]string{"XPC_SERVICE_NAME": "com.packshare.app"})) {
		t.Error("launchd job not detected")
	}
	if supervised("darwin", "com.packshare.app", env(map[string]string{"XPC_SERVICE_NAME": "0"})) {
		t.Error("a shell launch is not supervised")
	}
	if !supervised("linux", "", env(map[string]string{"INVOCATION_ID": "abc"})) || supervised("windows", "", env(nil)) {
		t.Error("linux/windows detection wrong")
	}
}

func TestReleaseKeyIsValid(t *testing.T) {
	if len(ReleaseKey()) != ed25519.PublicKeySize {
		t.Error("bad key")
	}
}
