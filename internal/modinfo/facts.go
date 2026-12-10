package modinfo

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// DBTimes are the created and last-played times a launcher's own database gives
// for an instance. The Modrinth App keeps them in app.db. Zero means unknown.
type DBTimes struct {
	Created    time.Time
	LastPlayed time.Time
}

// Facts are the per-instance numbers Pack Share shows. Zero times mean unknown
// (for LastPlayed, that the instance has never been played as far as anyone can tell).
type Facts struct {
	Created    time.Time
	LastPlayed time.Time
	Worlds     int   // folders under saves/
	SizeBytes  int64 // mods/, config/, resourcepacks/ and shaderpacks/ (not saves/)
	MemoryMB   int   // CurseForge allocatedMemory, 0 if not set
}

// sizeRoots are the folders that count toward SizeBytes. Saves are left out on purpose.
var sizeRoots = []string{"mods", "config", "resourcepacks", "shaderpacks"}

// InstanceFacts reads the facts of one instance folder. launcher is the launcher
// name. db holds what the launcher's database said (Modrinth), which wins over
// the launcher's own files. Where that is unknown, the fallbacks are: the folder's
// modification time for the created time, and logs/latest.log's modification time
// for the last played time.
func InstanceFacts(dir, launcher string, db DBTimes) Facts {
	f := Facts{Created: db.Created, LastPlayed: db.LastPlayed}
	if launcher == "curseforge" {
		cf := curseForgeFacts(dir)
		if f.Created.IsZero() {
			f.Created = cf.Created
		}
		if f.LastPlayed.IsZero() {
			f.LastPlayed = cf.LastPlayed
		}
		f.MemoryMB = cf.MemoryMB
	}
	if f.Created.IsZero() {
		f.Created = mtimeOf(dir)
	}
	if f.LastPlayed.IsZero() {
		f.LastPlayed = mtimeOf(filepath.Join(dir, "logs", "latest.log"))
	}
	f.Worlds = countDirs(filepath.Join(dir, "saves"))
	f.SizeBytes = folderSize(dir)
	return f
}

// curseForgeFacts reads installDate, lastPlayed and allocatedMemory from
// minecraftinstance.json. Missing or unreadable values come back zero.
func curseForgeFacts(dir string) Facts {
	var out Facts
	data, err := os.ReadFile(filepath.Join(dir, "minecraftinstance.json"))
	if err != nil {
		return out
	}
	var src struct {
		InstallDate     string          `json:"installDate"`
		LastPlayed      string          `json:"lastPlayed"`
		AllocatedMemory json.RawMessage `json:"allocatedMemory"`
	}
	if json.Unmarshal(data, &src) != nil {
		return out
	}
	out.Created = parseCFTime(src.InstallDate)
	out.LastPlayed = parseCFTime(src.LastPlayed)
	out.MemoryMB = parseMemory(src.AllocatedMemory)
	return out
}

// parseCFTime reads a CurseForge timestamp. Empty, unparseable and year-1 values
// ("0001-01-01...", which CurseForge writes for "never") give the zero time.
func parseCFTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05"} {
		t, err := time.Parse(layout, s)
		if err != nil {
			continue
		}
		if t.Year() <= 1 {
			return time.Time{}
		}
		return t.UTC()
	}
	return time.Time{}
}

// parseMemory reads allocatedMemory, which is a number of megabytes (sometimes a string).
func parseMemory(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 0
	}
	var n int
	if json.Unmarshal(raw, &n) == nil {
		return max(n, 0)
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if v, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return max(v, 0)
		}
	}
	return 0
}

// mtimeOf returns a path's modification time, or the zero time if it is missing.
func mtimeOf(path string) time.Time {
	fi, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}

// countDirs counts the folders directly inside dir. A missing folder counts as zero.
func countDirs(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() {
			n++
		}
	}
	return n
}

type sizeEntry struct {
	sig  string
	size int64
}

var sizeCache = struct {
	sync.Mutex
	m map[string]sizeEntry
}{m: map[string]sizeEntry{}}

// sizeWalks counts full size walks, so tests can check the cache is used.
var sizeWalks atomic.Int64

// folderSize totals the regular files under the size roots of an instance. The
// result is cached per instance and reused while the folder tree's signature (the
// modification time of every folder in those roots) is unchanged. Adding,
// removing or renaming a file changes its folder's time, so the total follows.
// An in-place edit that keeps the folder the same can lag until the next change.
func folderSize(instDir string) int64 {
	roots := make([]string, 0, len(sizeRoots))
	for _, r := range sizeRoots {
		roots = append(roots, filepath.Join(instDir, r))
	}
	sig := treeSignature(roots)

	sizeCache.Lock()
	e, ok := sizeCache.m[instDir]
	sizeCache.Unlock()
	if ok && e.sig == sig {
		return e.size
	}

	sizeWalks.Add(1)
	var total int64
	for _, root := range roots {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !d.Type().IsRegular() {
				return nil
			}
			if fi, err := d.Info(); err == nil {
				total += fi.Size()
			}
			return nil
		})
	}

	sizeCache.Lock()
	sizeCache.m[instDir] = sizeEntry{sig: sig, size: total}
	sizeCache.Unlock()
	return total
}

// treeSignature describes the folders under roots by their modification times.
// It walks folders only, so it costs one stat per folder rather than per file.
func treeSignature(roots []string) string {
	var b strings.Builder
	for _, root := range roots {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d == nil {
				b.WriteString(p + ":missing;")
				return nil
			}
			if !d.IsDir() {
				return nil
			}
			if fi, err := d.Info(); err == nil {
				b.WriteString(p + ":" + strconv.FormatInt(fi.ModTime().UnixNano(), 36) + ";")
			}
			return nil
		})
	}
	return b.String()
}
