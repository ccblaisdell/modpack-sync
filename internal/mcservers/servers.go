// Package mcservers adds a server to the multiplayer list of a Minecraft
// instance, by editing the instance's servers.dat.
package mcservers

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// FileName is the server list, which lives directly in the instance folder.
const FileName = "servers.dat"

// MaxSize is the largest servers.dat that will be read.
const MaxSize = 4 << 20

// fileMu serializes EnsureServer within the process, so two calls for the same
// instance cannot each read the file before the other writes it.
var fileMu sync.Mutex

// EnsureServer makes sure the server list in dir (an instance's game folder)
// has a server called name at addr. It reports whether the file changed.
//
// A missing file is created with one entry. An entry whose ip matches addr
// (ignoring case) is left alone. An entry with the same name but another ip
// gets the new ip. Otherwise a new entry is added at the end. Other entries,
// their icons and any tags this code does not know are kept as they are.
//
// A file that cannot be parsed is an error and is never overwritten. A change
// is written to a temporary file in dir, then renamed over servers.dat.
func EnsureServer(dir, name, addr string) (bool, error) {
	fileMu.Lock()
	defer fileMu.Unlock()

	path := filepath.Join(dir, FileName)
	mode := fs.FileMode(0o644)
	raw, err := readCapped(path)
	if errors.Is(err, fs.ErrNotExist) {
		f := nbtFile{root: compound{{
			name:  "servers",
			typ:   tagList,
			value: list{elem: tagCompound, items: []any{newEntry(name, addr)}},
		}}}
		return true, writeAtomic(path, f, mode)
	}
	if err != nil {
		return false, err
	}
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}

	f, err := parseNBT(raw)
	if err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	changed, err := updateList(&f, name, addr)
	if err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	if !changed {
		return false, nil
	}
	return true, writeAtomic(path, f, mode)
}

// updateList changes the "servers" list of f as EnsureServer describes. It
// reports whether it changed anything.
func updateList(f *nbtFile, name, addr string) (bool, error) {
	idx := -1
	for i, t := range f.root {
		if t.name == "servers" {
			idx = i
			break
		}
	}
	if idx < 0 {
		f.root = append(f.root, tag{name: "servers", typ: tagList, value: list{elem: tagCompound, items: []any{newEntry(name, addr)}}})
		return true, nil
	}
	if f.root[idx].typ != tagList {
		return false, errors.New(`"servers" is not a list`)
	}
	l, ok := f.root[idx].value.(list)
	if !ok {
		return false, errors.New(`"servers" has no list value`)
	}
	if len(l.items) > 0 && l.elem != tagCompound {
		return false, errors.New(`"servers" is not a list of compounds`)
	}
	entries := make([]compound, len(l.items))
	for i, it := range l.items {
		c, ok := it.(compound)
		if !ok {
			return false, fmt.Errorf("server entry %d is not a compound", i)
		}
		entries[i] = c
	}

	// An entry already at this address means nothing to do.
	for i, c := range entries {
		ip, found, err := stringTag(c, "ip")
		if err != nil {
			return false, fmt.Errorf("server entry %d: %w", i, err)
		}
		if found && strings.EqualFold(ip, addr) {
			return false, nil
		}
	}
	// The same name at another address: point that entry at addr.
	for i, c := range entries {
		n, found, err := stringTag(c, "name")
		if err != nil {
			return false, fmt.Errorf("server entry %d: %w", i, err)
		}
		if !found || n != name {
			continue
		}
		setString(&c, "ip", addr)
		l.items[i] = c
		f.root[idx].value = l
		return true, nil
	}
	l.elem = tagCompound
	l.items = append(l.items, newEntry(name, addr))
	f.root[idx].value = l
	return true, nil
}

// newEntry is a server list entry with the tags a client writes for a new server.
func newEntry(name, addr string) compound {
	return compound{
		{name: "hidden", typ: tagByte, value: int8(0)},
		{name: "ip", typ: tagString, value: addr},
		{name: "name", typ: tagString, value: name},
	}
}

// stringTag returns the value of a string tag in c. It errors when the tag
// exists with another type.
func stringTag(c compound, name string) (string, bool, error) {
	for _, t := range c {
		if t.name != name {
			continue
		}
		if t.typ != tagString {
			return "", false, fmt.Errorf("%q is not a string", name)
		}
		s, _ := t.value.(string)
		return s, true, nil
	}
	return "", false, nil
}

// setString sets the string tag name in *c, adding it if it is missing.
func setString(c *compound, name, value string) {
	for i := range *c {
		if (*c)[i].name == name {
			(*c)[i].value = value
			return
		}
	}
	*c = append(*c, tag{name: name, typ: tagString, value: value})
}

// readCapped reads a file of at most MaxSize bytes.
func readCapped(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, MaxSize+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxSize {
		return nil, fmt.Errorf("%s is larger than %d MiB", path, MaxSize>>20)
	}
	return raw, nil
}

// writeAtomic encodes f and replaces path with it. The data goes to a temporary
// file in the same folder first, so a crash leaves either the old file or the new.
func writeAtomic(path string, f nbtFile, mode fs.FileMode) (err error) {
	data, err := encodeNBT(f)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+FileName+".*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
