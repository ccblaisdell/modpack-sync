// Package modrinthdb reads the Minecraft version and mod loader of each Modrinth
// App instance from the app's app.db.
//
// The database is never opened for writing. app.db (and its -wal file, when
// present) is copied into a temp folder, the copy is opened read-only, and the
// temp folder is deleted. The copy is only made when app.db or app.db-wal has
// changed since the last read; otherwise the cached result is served.
package modrinthdb

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // pure Go SQLite driver, no cgo
)

// DBFile is the Modrinth App's database, inside its data folder.
const DBFile = "app.db"

// Info is the game version and loader that an instance uses.
type Info struct {
	Minecraft     string
	Loader        string
	LoaderVersion string
	// Created and LastPlayed come from the instances table. Zero means unknown.
	Created    time.Time
	LastPlayed time.Time
	// IconPath is the absolute path of the instance's icon image in app.db, or
	// empty. Only instances with a game version carry it.
	IconPath string
}

// ReadDB copies app.db in dataDir, reads it, and returns the info of every
// instance that has a game version, keyed by the instance folder name
// (instances.path). A data folder without app.db gives an empty map.
func ReadDB(dataDir string) (map[string]Info, error) {
	src := filepath.Join(dataDir, DBFile)
	if _, err := os.Stat(src); errors.Is(err, fs.ErrNotExist) {
		return map[string]Info{}, nil
	} else if err != nil {
		return nil, err
	}

	tmp, err := os.MkdirTemp("", "packshare-appdb-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp) // runs after db.Close below

	for _, suffix := range []string{"", "-wal", "-shm"} {
		err := copyFile(src+suffix, filepath.Join(tmp, DBFile+suffix))
		if suffix != "" && errors.Is(err, fs.ErrNotExist) {
			continue // no write-ahead log or shared memory file: nothing to copy
		}
		if err != nil {
			return nil, fmt.Errorf("copying %s: %w", DBFile+suffix, err)
		}
	}

	db, err := openReadOnly(filepath.Join(tmp, DBFile))
	if err != nil {
		return nil, err
	}
	defer db.Close()
	return queryInstances(db)
}

// openReadOnly opens the SQLite file at path with mode=ro.
func openReadOnly(path string) (*sql.DB, error) {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p // Windows: file:///C:/...
	}
	u := url.URL{Scheme: "file", Path: p, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	return db, nil
}

type contentSet struct {
	instanceID    string
	gameVersion   string
	loader        string
	loaderVersion string
}

// queryInstances maps each instance to the content set it runs: the applied one
// when it has a game version, else the most recently created content set that does.
func queryInstances(db *sql.DB) (map[string]Info, error) {
	type inst struct {
		id, name, applied string
		created, played   int64 // unix seconds; played is 0 when never
	}
	var insts []inst
	// Older app versions may lack the timestamp columns. Without them the
	// versions still matter more, so the query falls back rather than failing.
	withTimes := true
	rows, err := db.Query(`SELECT id, path, COALESCE(applied_content_set_id, ''), created, COALESCE(last_played, 0) FROM instances`)
	if err != nil {
		withTimes = false
		rows, err = db.Query(`SELECT id, path, COALESCE(applied_content_set_id, '') FROM instances`)
	}
	if err != nil {
		return nil, fmt.Errorf("reading instances: %w", err)
	}
	for rows.Next() {
		var i inst
		if withTimes {
			err = rows.Scan(&i.id, &i.name, &i.applied, &i.created, &i.played)
		} else {
			err = rows.Scan(&i.id, &i.name, &i.applied)
		}
		if err != nil {
			rows.Close()
			return nil, err
		}
		insts = append(insts, i)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Content sets, newest first, with their ids kept for the applied lookup.
	byID := map[string]contentSet{}
	byInstance := map[string][]string{}
	rows, err = db.Query(`SELECT id, instance_id, game_version, loader, COALESCE(loader_version, '')
		FROM instance_content_sets ORDER BY created DESC, id`)
	if err != nil {
		return nil, fmt.Errorf("reading instance_content_sets: %w", err)
	}
	for rows.Next() {
		var id string
		var cs contentSet
		if err := rows.Scan(&id, &cs.instanceID, &cs.gameVersion, &cs.loader, &cs.loaderVersion); err != nil {
			rows.Close()
			return nil, err
		}
		byID[id] = cs
		byInstance[cs.instanceID] = append(byInstance[cs.instanceID], id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	icons := queryIcons(db)

	out := map[string]Info{}
	for _, i := range insts {
		var chosen contentSet
		found := false
		if cs, ok := byID[i.applied]; ok && cs.gameVersion != "" {
			chosen, found = cs, true
		}
		for _, id := range byInstance[i.id] {
			if found {
				break
			}
			if cs := byID[id]; cs.gameVersion != "" {
				chosen, found = cs, true
			}
		}
		if !found {
			continue
		}
		out[i.name] = Info{
			Minecraft:     chosen.gameVersion,
			Loader:        strings.ToLower(chosen.loader),
			LoaderVersion: chosen.loaderVersion,
			Created:       unixTime(i.created),
			LastPlayed:    unixTime(i.played),
			IconPath:      icons[i.name],
		}
	}
	return out, nil
}

// queryIcons maps each instance folder name to its icon_path. Older app
// versions may lack the column; then there are no icons.
func queryIcons(db *sql.DB) map[string]string {
	out := map[string]string{}
	rows, err := db.Query(`SELECT path, COALESCE(icon_path, '') FROM instances`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var name, icon string
		if err := rows.Scan(&name, &icon); err == nil && icon != "" {
			out[name] = icon
		}
	}
	return out
}

// unixTime converts the app's unix-seconds column. Zero means unknown.
func unixTime(sec int64) time.Time {
	if sec <= 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// StatFunc reports a file's size and modification time. A missing file's error
// satisfies errors.Is(err, fs.ErrNotExist).
type StatFunc func(path string) (size int64, mtime time.Time, err error)

func osStat(path string) (int64, time.Time, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, time.Time{}, err
	}
	return fi.Size(), fi.ModTime(), nil
}

// Cache keeps the result of a read of app.db and reuses it until app.db or
// app.db-wal changes size or modification time. Nothing is copied while the
// files are unchanged, however long that is. The zero value is ready to use.
// Callers must not modify the maps it returns.
type Cache struct {
	// Stat reports the size and mtime of a database file. Nil means os.Stat.
	Stat StatFunc
	// Read loads the database. Nil means ReadDB, which copies it first.
	Read func(dataDir string) (map[string]Info, error)

	mu      sync.Mutex
	entries map[string]cacheEntry
}

type cacheEntry struct {
	signature string
	infos     map[string]Info
}

// signature identifies the state of the database files in dataDir.
func (c *Cache) signature(dataDir string) (string, error) {
	stat := c.Stat
	if stat == nil {
		stat = osStat
	}
	var b strings.Builder
	for _, name := range []string{DBFile, DBFile + "-wal"} {
		size, mtime, err := stat(filepath.Join(dataDir, name))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			fmt.Fprintf(&b, "%s:missing;", name)
		case err != nil:
			return "", err
		default:
			fmt.Fprintf(&b, "%s:%d:%d;", name, size, mtime.UnixNano())
		}
	}
	return b.String(), nil
}

// Instances returns ReadDB(dataDir), or the cached result if the database files
// have not changed since it was read. Errors are not cached, so the next call tries again.
func (c *Cache) Instances(dataDir string) (map[string]Info, error) {
	// The signature is taken before the read: a write during the read makes the
	// next call read again.
	sig, err := c.signature(dataDir)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entries[dataDir]; ok && e.signature == sig {
		return e.infos, nil
	}
	read := c.Read
	if read == nil {
		read = ReadDB
	}
	infos, err := read(dataDir)
	if err != nil {
		return nil, err
	}
	if c.entries == nil {
		c.entries = map[string]cacheEntry{}
	}
	c.entries[dataDir] = cacheEntry{signature: sig, infos: infos}
	return infos, nil
}

var shared Cache

// Instances is Cache.Instances on the process-wide cache.
func Instances(dataDir string) (map[string]Info, error) {
	return shared.Instances(dataDir)
}

// Lookup returns the info of the instance folder name in dataDir, from the shared cache.
func Lookup(dataDir, name string) (Info, bool, error) {
	infos, err := Instances(dataDir)
	if err != nil {
		return Info{}, false, err
	}
	info, ok := infos[name]
	return info, ok, nil
}
