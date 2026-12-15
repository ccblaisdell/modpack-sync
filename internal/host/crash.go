package host

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// ErrNoCrashReport means the named crash report does not exist.
var ErrNoCrashReport = errors.New("no crash report with that name")

const maxCrashReportBytes = 2 << 20

var crashNameRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,120}\.txt$`)

func (h *Host) crashDir() string { return filepath.Join(h.dataDir(), "crash-reports") }

// ListCrashReports returns the server's crash reports, newest first.
func (h *Host) ListCrashReports() ([]WorldInfo, error) {
	entries, err := os.ReadDir(h.crashDir())
	if errors.Is(err, fs.ErrNotExist) {
		return []WorldInfo{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []WorldInfo{}
	for _, e := range entries {
		if e.IsDir() || !crashNameRE.MatchString(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, WorldInfo{Name: e.Name(), Size: info.Size(), Modified: info.ModTime().UTC()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name > out[j].Name })
	return out, nil
}

// ReadCrashReport returns the text of one crash report, up to 2 MiB.
func (h *Host) ReadCrashReport(name string) (string, error) {
	if !crashNameRE.MatchString(name) {
		return "", ErrNoCrashReport
	}
	f, err := os.Open(filepath.Join(h.crashDir(), name))
	if errors.Is(err, fs.ErrNotExist) {
		return "", ErrNoCrashReport
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxCrashReportBytes))
	if err != nil {
		return "", err
	}
	return strings.ToValidUTF8(string(b), "?"), nil
}
