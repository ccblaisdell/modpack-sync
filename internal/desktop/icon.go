package desktop

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/ccblaisdell/modpack-sync/internal/launcher"
	"github.com/ccblaisdell/modpack-sync/internal/modrinthdb"
)

// maxIconBytes caps the size of an instance icon the UI will serve.
const maxIconBytes = 2 << 20

// iconTypes are the image types the icon endpoint serves, by sniffed content type.
var iconTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true}

// errNoIcon means the instance has no usable icon.
var errNoIcon = errors.New("no icon")

// iconSource returns the path of an instance's icon as its launcher records it,
// or "" when it has none. Nothing here comes from the client: the path is read
// from the launcher's own metadata.
//   - Modrinth App: app.db's icon_path, which must sit inside the app's data folder.
//   - CurseForge App: profileImagePath in the instance's minecraftinstance.json.
func iconSource(inst launcher.Instance) string {
	switch inst.Launcher {
	case launcher.NameModrinth:
		if inst.DataDir == "" {
			return ""
		}
		info, ok, err := modrinthdb.Lookup(inst.DataDir, inst.Name)
		if err != nil || !ok || info.IconPath == "" {
			return ""
		}
		if !within(inst.DataDir, info.IconPath) {
			return ""
		}
		return info.IconPath
	case launcher.NameCurseForge:
		b, err := os.ReadFile(filepath.Join(inst.Dir, "minecraftinstance.json"))
		if err != nil {
			return ""
		}
		var m struct {
			ProfileImagePath string `json:"profileImagePath"`
		}
		if json.Unmarshal(b, &m) != nil {
			return ""
		}
		return m.ProfileImagePath
	}
	return ""
}

// within reports whether path is an absolute path inside dir.
func within(dir, path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// iconFileOK reports whether p has an image extension and is a regular file of
// an allowed size. It does not read the file.
func iconFileOK(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
	default:
		return false
	}
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular() && fi.Size() <= maxIconBytes
}

// HasIcon reports whether an instance has an icon the UI can request. It does
// not read the image itself.
func HasIcon(inst launcher.Instance) bool {
	p := iconSource(inst)
	return p != "" && iconFileOK(p)
}

// Icon returns the image bytes and content type of an instance's icon. Only
// image files up to maxIconBytes are served, judged by their content.
func (s *Service) Icon(instance string) ([]byte, string, error) {
	inst, err := launcher.Find(s.opts.Launchers(), instance)
	if err != nil {
		return nil, "", errNoIcon
	}
	p := iconSource(inst)
	if p == "" || !iconFileOK(p) {
		return nil, "", errNoIcon
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, "", errNoIcon
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxIconBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("reading icon: %w", err)
	}
	if len(b) > maxIconBytes {
		return nil, "", errNoIcon
	}
	ct := http.DetectContentType(b)
	if !iconTypes[ct] {
		return nil, "", errNoIcon
	}
	return b, ct, nil
}
