// Package modrinthdb reads the Minecraft version and mod loader of each Modrinth
// App instance from the app's app.db.
//
// The database is never opened for writing. app.db (and its -wal and -shm files,
// when present) is copied into a temp folder, the copy is opened read-only, and
// the temp folder is deleted. Reads are cached for CacheTTL.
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

// CacheTTL is how long a read of app.db is reused.
const CacheTTL = 60 * time.Second

// Info is the game version and loader that an instance uses.
type Info struct {
	Minecraft     string
	Loader        string
	LoaderVersion string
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
	type inst struct{ id, name, applied string }
	var insts []inst
	rows, err := db.Query(`SELECT id, path, COALESCE(applied_content_set_id, '') FROM instances`)
	if err != nil {
		return nil, fmt.Errorf("reading instances: %w", err)
	}
	for rows.Next() {
		var i inst
		if err := rows.Scan(&i.id, &i.name, &i.applied); err != nil {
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
		}
	}
	return out, nil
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

// Cache remembers ReadDB results for TTL. The zero value is ready to use, with
// CacheTTL and the real clock. Callers must not modify the maps it returns.
type Cache struct {
	TTL time.Duration    // zero means CacheTTL
	Now func() time.Time // nil means time.Now

	mu      sync.Mutex
	entries map[string]cacheEntry
}

type cacheEntry struct {
	at    time.Time
	infos map[string]Info
	err   error
}

// Instances returns ReadDB(dataDir), reusing a result read less than TTL ago.
func (c *Cache) Instances(dataDir string) (map[string]Info, error) {
	now := c.Now
	if now == nil {
		now = time.Now
	}
	ttl := c.TTL
	if ttl == 0 {
		ttl = CacheTTL
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entries[dataDir]; ok && now().Sub(e.at) < ttl {
		return e.infos, e.err
	}
	infos, err := ReadDB(dataDir)
	if c.entries == nil {
		c.entries = map[string]cacheEntry{}
	}
	c.entries[dataDir] = cacheEntry{at: now(), infos: infos, err: err}
	return infos, err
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
