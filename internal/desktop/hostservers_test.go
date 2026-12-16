package desktop

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestHostServerAddr(t *testing.T) {
	good := map[string]string{
		"http://192.0.2.10:8766":    "192.0.2.10:25565",
		"https://mc.example.test/":  "mc.example.test:25565",
		"http://[2001:db8::1]:8766": "[2001:db8::1]:25565",
	}
	for in, want := range good {
		if got, ok := hostServerAddr(in); !ok || got != want {
			t.Errorf("hostServerAddr(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "%zz", "http://:8766", "not a url"} {
		if got, ok := hostServerAddr(in); ok {
			t.Errorf("hostServerAddr(%q) = %q, want no address", in, got)
		}
	}
}

// makeInstance creates an instance folder the launcher will list. A
// CurseForge instance needs minecraftinstance.json; a Modrinth profile is a
// folder under profiles/.
func makeInstance(t *testing.T, r *rig, launcherName, name string) string {
	t.Helper()
	var dir string
	if launcherName == "curseforge" {
		dir = filepath.Join(r.subCF, name)
		writeFiles(t, dir, map[string]string{"minecraftinstance.json": "{}"})
	} else {
		dir = filepath.Join(r.subMR, "profiles", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func serversFile(dir string) string { return filepath.Join(dir, "servers.dat") }

func TestEnsureHostServersAddsToEveryInstance(t *testing.T) {
	r := newRig(t)
	registerHost(t, r, "host1", "http://192.0.2.10:8766")
	cf := makeInstance(t, r, "curseforge", "Family CF")
	mr := makeInstance(t, r, "modrinth", "Family MR")
	running := makeInstance(t, r, "curseforge", "Running CF")
	r.svc.opts.Running = func(dir string) (bool, error) { return dir == running, nil }

	r.svc.ensureHostServers(r.ctx)

	for _, dir := range []string{cf, mr} {
		if _, err := os.Stat(serversFile(dir)); err != nil {
			t.Errorf("%s: no servers.dat: %v", dir, err)
		}
	}
	if _, err := os.Stat(serversFile(running)); !os.IsNotExist(err) {
		t.Errorf("running instance was touched: %v", err)
	}
	for _, dir := range []string{cf, mr} {
		b, err := os.ReadFile(serversFile(dir))
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range []string{"Minecraft server", "192.0.2.10:25565"} {
			if !bytes.Contains(b, []byte(s)) {
				t.Errorf("%s: servers.dat does not contain %q", dir, s)
			}
		}
	}

	// A second pass changes nothing.
	before, _ := os.ReadFile(serversFile(cf))
	r.svc.ensureHostServers(r.ctx)
	if after, _ := os.ReadFile(serversFile(cf)); string(after) != string(before) {
		t.Error("second pass changed servers.dat")
	}
}

func TestEnsureHostServersSkipsWhenOptedOut(t *testing.T) {
	r := newRig(t)
	registerHost(t, r, "host1", "http://192.0.2.10:8766")
	dir := makeInstance(t, r, "curseforge", "Family CF")
	off := false
	r.svc.opts.Config.AddHostServers = &off

	r.svc.ensureHostServers(r.ctx)

	if _, err := os.Stat(serversFile(dir)); !os.IsNotExist(err) {
		t.Errorf("opted-out pass wrote servers.dat: %v", err)
	}
}

func TestEnsureHostServersLogsErrorOnce(t *testing.T) {
	r := newRig(t)
	registerHost(t, r, "host1", "http://192.0.2.10:8766")
	dir := makeInstance(t, r, "curseforge", "Broken CF")
	bad := []byte("not nbt")
	if err := os.WriteFile(serversFile(dir), bad, 0o644); err != nil {
		t.Fatal(err)
	}

	r.svc.ensureHostServers(r.ctx)
	if _, ok := r.svc.hsErrs[dir]; !ok {
		t.Fatal("error not remembered")
	}
	r.svc.ensureHostServers(r.ctx)
	if got, _ := os.ReadFile(serversFile(dir)); string(got) != string(bad) {
		t.Error("malformed servers.dat was overwritten")
	}

	// Once the file is fixed, the error is forgotten.
	if err := os.Remove(serversFile(dir)); err != nil {
		t.Fatal(err)
	}
	r.svc.ensureHostServers(r.ctx)
	if _, ok := r.svc.hsErrs[dir]; ok {
		t.Error("error still remembered after the instance recovered")
	}
}
