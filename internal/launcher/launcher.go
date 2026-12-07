// Package launcher finds the instances of the Modrinth App and the CurseForge
// App on this PC. It only reads; writing is done by package pack.
package launcher

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
)

// Launcher names. They match manifest.LauncherModrinth and manifest.LauncherCurseForge.
const (
	NameModrinth   = "modrinth"
	NameCurseForge = "curseforge"
)

// Launcher is one installed launcher and the instances it manages.
type Launcher interface {
	Name() string
	Instances() ([]Instance, error)
}

// Instance is one Minecraft instance folder inside a launcher.
type Instance struct {
	Launcher string // NameModrinth or NameCurseForge
	Name     string // folder name
	Dir      string // absolute path to the instance folder
	DataDir  string // Modrinth only: the app's data folder, which holds app.db. Empty if unknown.
}

// Modrinth is the Modrinth App. DataDir holds profiles/, one folder per instance.
type Modrinth struct {
	DataDir string
}

// Name returns "modrinth".
func (Modrinth) Name() string { return NameModrinth }

// Instances lists the folders under profiles/. A missing directory is not an error.
// app.db is never opened.
func (m Modrinth) Instances() ([]Instance, error) {
	return listDirs(filepath.Join(m.DataDir, "profiles"), NameModrinth, m.DataDir, nil)
}

// CurseForge is the CurseForge App. InstancesDir holds one folder per instance.
type CurseForge struct {
	InstancesDir string
}

// Name returns "curseforge".
func (CurseForge) Name() string { return NameCurseForge }

// Instances lists the folders under InstancesDir that contain minecraftinstance.json.
func (c CurseForge) Instances() ([]Instance, error) {
	return listDirs(c.InstancesDir, NameCurseForge, "", func(dir string) bool {
		_, err := os.Stat(filepath.Join(dir, "minecraftinstance.json"))
		return err == nil
	})
}

// listDirs returns the subdirectories of root that pass keep (all of them if keep is nil).
func listDirs(root, launcher, dataDir string, keep func(dir string) bool) ([]Instance, error) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Instance
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(root, e.Name())
		if keep != nil && !keep(dir) {
			continue
		}
		out = append(out, Instance{Launcher: launcher, Name: e.Name(), Dir: dir, DataDir: dataDir})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// DefaultModrinth returns the Modrinth App at its default location on this OS.
func DefaultModrinth() (Modrinth, error) {
	switch runtime.GOOS {
	case "windows":
		cfg, err := os.UserConfigDir() // %APPDATA%
		if err != nil {
			return Modrinth{}, err
		}
		return Modrinth{DataDir: filepath.Join(cfg, "ModrinthApp")}, nil
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil {
			return Modrinth{}, err
		}
		return Modrinth{DataDir: filepath.Join(home, "Library", "Application Support", "ModrinthApp")}, nil
	default:
		if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
			return Modrinth{DataDir: filepath.Join(xdg, "ModrinthApp")}, nil
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return Modrinth{}, err
		}
		return Modrinth{DataDir: filepath.Join(home, ".local", "share", "ModrinthApp")}, nil
	}
}

// DefaultCurseForge returns the CurseForge App's instances folder on this OS.
func DefaultCurseForge() (CurseForge, error) {
	home, err := os.UserHomeDir() // %USERPROFILE% on Windows
	if err != nil {
		return CurseForge{}, err
	}
	if runtime.GOOS == "darwin" {
		return CurseForge{InstancesDir: filepath.Join(home, "Documents", "curseforge", "minecraft", "Instances")}, nil
	}
	return CurseForge{InstancesDir: filepath.Join(home, "curseforge", "minecraft", "Instances")}, nil
}

// Defaults returns both launchers at their default locations. A launcher whose
// location cannot be determined is left out, and its error is returned too.
func Defaults() ([]Launcher, error) {
	var out []Launcher
	var errs []error
	if m, err := DefaultModrinth(); err != nil {
		errs = append(errs, err)
	} else {
		out = append(out, m)
	}
	if c, err := DefaultCurseForge(); err != nil {
		errs = append(errs, err)
	} else {
		out = append(out, c)
	}
	return out, errors.Join(errs...)
}
