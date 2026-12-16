package mcservers

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

// writeServers puts data in dir as servers.dat and returns its path.
func writeServers(t *testing.T, dir string, data []byte) string {
	t.Helper()
	p := filepath.Join(dir, FileName)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func readServers(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// serverEntries returns the entries of the servers list in the file at p.
func serverEntries(t *testing.T, p string) []compound {
	t.Helper()
	f, err := parseNBT(readServers(t, p))
	if err != nil {
		t.Fatal(err)
	}
	var out []compound
	for _, tg := range f.root {
		if tg.name == "servers" {
			for _, it := range tg.value.(list).items {
				out = append(out, it.(compound))
			}
		}
	}
	return out
}

func entryString(t *testing.T, c compound, name string) string {
	t.Helper()
	s, _, err := stringTag(c, name)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestEnsureServerCreatesMissingFile(t *testing.T) {
	dir := t.TempDir()
	changed, err := EnsureServer(dir, "Family", "mc.example.test:25565")
	if err != nil || !changed {
		t.Fatalf("EnsureServer = %v, %v; want true, nil", changed, err)
	}
	p := filepath.Join(dir, FileName)
	entries := serverEntries(t, p)
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}
	if entryString(t, entries[0], "name") != "Family" || entryString(t, entries[0], "ip") != "mc.example.test:25565" {
		t.Errorf("entry = %+v", entries[0])
	}
	if h := entries[0][0]; h.name != "hidden" || h.value != int8(0) {
		t.Errorf("hidden tag = %+v", h)
	}
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("mode = %v, %v", fi, err)
	}
}

func TestEnsureServerUnchangedWhenAddressPresent(t *testing.T) {
	dir := t.TempDir()
	p := writeServers(t, dir, fixture())
	before := readServers(t, p)
	changed, err := EnsureServer(dir, "Renamed", "MC.EXAMPLE.TEST:25565")
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Error("changed = true, want false for an address already listed")
	}
	if !bytes.Equal(readServers(t, p), before) {
		t.Error("file changed")
	}
}

func TestEnsureServerUpdatesIPOfSameName(t *testing.T) {
	dir := t.TempDir()
	p := writeServers(t, dir, fixture())
	orig, err := parseNBT(fixture())
	if err != nil {
		t.Fatal(err)
	}
	changed, err := EnsureServer(dir, "Family", "new.example.test:25565")
	if err != nil || !changed {
		t.Fatalf("EnsureServer = %v, %v; want true, nil", changed, err)
	}
	// The expected file is the original with only the first ip changed.
	want := orig.root
	first := want[0].value.(list).items[0].(compound)
	for i := range first {
		if first[i].name == "ip" {
			first[i].value = "new.example.test:25565"
		}
	}
	got, err := parseNBT(readServers(t, p))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.root, want) {
		t.Errorf("updated file differs from expected:\n got %+v\nwant %+v", got.root, want)
	}
}

func TestEnsureServerAppendsNewName(t *testing.T) {
	dir := t.TempDir()
	p := writeServers(t, dir, fixture())
	orig, err := parseNBT(fixture())
	if err != nil {
		t.Fatal(err)
	}
	changed, err := EnsureServer(dir, "Friends", "friends.example.test:25565")
	if err != nil || !changed {
		t.Fatalf("EnsureServer = %v, %v; want true, nil", changed, err)
	}
	entries := serverEntries(t, p)
	if len(entries) != 3 {
		t.Fatalf("got %d entries, want 3", len(entries))
	}
	origItems := orig.root[0].value.(list).items
	for i := range origItems {
		if !reflect.DeepEqual(entries[i], origItems[i].(compound)) {
			t.Errorf("existing entry %d changed", i)
		}
	}
	added := entries[2]
	if len(added) != 3 || added[0].name != "hidden" || entryString(t, added, "ip") != "friends.example.test:25565" || entryString(t, added, "name") != "Friends" {
		t.Errorf("new entry = %+v", added)
	}
	// Root tags after the list are still there, in order.
	f, err := parseNBT(readServers(t, p))
	if err != nil {
		t.Fatal(err)
	}
	if f.root[1].name != "DataVersion" || f.root[len(f.root)-1].name != "la" {
		t.Errorf("root tags after the list were disturbed")
	}
}

func TestEnsureServerAddsMissingServersTag(t *testing.T) {
	dir := t.TempDir()
	p := writeServers(t, dir, encodeOrFail(t, nbtFile{root: compound{{name: "DataVersion", typ: tagInt, value: int32(1)}}}))
	if changed, err := EnsureServer(dir, "Family", "mc.example.test:25565"); err != nil || !changed {
		t.Fatalf("EnsureServer = %v, %v", changed, err)
	}
	if n := len(serverEntries(t, p)); n != 1 {
		t.Errorf("got %d entries, want 1", n)
	}
}

func encodeOrFail(t *testing.T, f nbtFile) []byte {
	t.Helper()
	b, err := encodeNBT(f)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestEnsureServerMalformedIsNeverOverwritten(t *testing.T) {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write(fixture())
	zw.Close()

	notList := encodeOrFail(t, nbtFile{root: compound{{name: "servers", typ: tagString, value: "x"}}})
	badEntry := encodeOrFail(t, nbtFile{root: compound{{name: "servers", typ: tagList,
		value: list{elem: tagCompound, items: []any{compound{{name: "ip", typ: tagInt, value: int32(1)}}}}}}})

	cases := map[string][]byte{
		"garbage":             []byte("this is not nbt at all"),
		"empty file":          {},
		"gzip, not nbt":       gz.Bytes(),
		"truncated":           fixture()[:40],
		"servers string":      notList,
		"entry ip wrong type": badEntry,
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			p := writeServers(t, dir, data)
			changed, err := EnsureServer(dir, "Family", "mc.example.test:25565")
			if err == nil {
				t.Fatal("EnsureServer succeeded on a malformed file")
			}
			if changed {
				t.Error("changed = true on error")
			}
			if !bytes.Equal(readServers(t, p), data) {
				t.Error("malformed file was overwritten")
			}
			if matches, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(matches) != 0 {
				t.Errorf("temporary files left behind: %v", matches)
			}
		})
	}
}

func TestEnsureServerRejectsOversizedFile(t *testing.T) {
	dir := t.TempDir()
	p := writeServers(t, dir, make([]byte, MaxSize+1))
	before := readServers(t, p)
	if _, err := EnsureServer(dir, "Family", "mc.example.test:25565"); err == nil {
		t.Fatal("EnsureServer succeeded on a file over the size cap")
	}
	if !bytes.Equal(readServers(t, p), before) {
		t.Error("oversized file was overwritten")
	}
}

func TestEnsureServerMissingDirIsAnError(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "no-such-instance")
	if _, err := EnsureServer(dir, "Family", "mc.example.test:25565"); err == nil {
		t.Fatal("EnsureServer succeeded in a folder that does not exist")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the instance folder was created: %v", err)
	}
}

func TestEnsureServerConcurrentWrites(t *testing.T) {
	dir := t.TempDir()
	writeServers(t, dir, fixture())
	const n = 24
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := "Server " + string(rune('A'+i))
			addr := name + ".example.test:25565"
			if _, err := EnsureServer(dir, name, addr); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	entries := serverEntries(t, filepath.Join(dir, FileName))
	if len(entries) != 2+n {
		t.Errorf("got %d entries, want %d: no write may be lost", len(entries), 2+n)
	}
	all, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		var names []string
		for _, e := range all {
			names = append(names, e.Name())
		}
		t.Errorf("folder has extra files after the writes: %v", names)
	}
}
