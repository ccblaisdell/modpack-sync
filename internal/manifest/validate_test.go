package manifest

import (
	"encoding/json"
	"strings"
	"testing"
)

const goodSHA = "0000000000000000000000000000000000000000000000000000000000000001"

func goodManifest() Manifest {
	return Manifest{
		PackID:   "k3x9q2",
		Name:     "Skyblock Adventure",
		Launcher: LauncherModrinth,
		Files: []File{
			{Path: "mods/create-1.20.1-0.5.1.jar", SHA256: goodSHA, Size: 123},
			{Path: "options.txt", SHA256: goodSHA, Size: 1},
		},
	}
}

func TestValidatePath(t *testing.T) {
	tests := []struct {
		path string
		ok   bool
	}{
		{"mods/a.jar", true},
		{"config/sub/dir/x.toml", true},
		{"defaultconfigs/x.cfg", true},
		{"kubejs/server_scripts/a.js", true},
		{"resourcepacks/pack.zip", true},
		{"shaderpacks/s.zip", true},
		{"scripts/a.zs", true},
		{"options.txt", true},
		{"", false},
		{"/etc/passwd", false},
		{"mods/../../etc/passwd", false},
		{"mods/a..jar", false},
		{`mods\a.jar`, false},
		{"mods//a.jar", false},
		{"./mods/a.jar", false},
		{"mods/", false},
		{"mods", false},
		{"saves/world/level.dat", false},
		{"logs/latest.log", false},
		{"options.txt.bak", false},
		{"modsx/a.jar", false},
	}
	for _, tt := range tests {
		err := ValidatePath(tt.path)
		if (err == nil) != tt.ok {
			t.Errorf("ValidatePath(%q) error = %v, want ok=%v", tt.path, err, tt.ok)
		}
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(m *Manifest)
		wantErr string // substring; empty means no error expected
	}{
		{name: "good", mutate: func(m *Manifest) {}},
		{name: "empty pack id", mutate: func(m *Manifest) { m.PackID = "" }, wantErr: "pack_id"},
		{name: "short pack id", mutate: func(m *Manifest) { m.PackID = "ab" }, wantErr: "pack_id"},
		{name: "uppercase pack id", mutate: func(m *Manifest) { m.PackID = "ABC" }, wantErr: "pack_id"},
		{name: "long pack id", mutate: func(m *Manifest) { m.PackID = strings.Repeat("a", 41) }, wantErr: "pack_id"},
		{name: "launcher prism", mutate: func(m *Manifest) { m.Launcher = "prism" }, wantErr: "launcher"},
		{name: "launcher curseforge", mutate: func(m *Manifest) { m.Launcher = LauncherCurseForge }},
		{name: "absolute path", mutate: func(m *Manifest) { m.Files[0].Path = "/mods/a.jar" }, wantErr: "absolute"},
		{name: "dotdot path", mutate: func(m *Manifest) { m.Files[0].Path = "mods/../x.jar" }, wantErr: "'..'"},
		{name: "backslash path", mutate: func(m *Manifest) { m.Files[0].Path = `mods\a.jar` }, wantErr: "backslash"},
		{name: "outside roots", mutate: func(m *Manifest) { m.Files[0].Path = "saves/x.dat" }, wantErr: "synced root"},
		{name: "bad sha uppercase", mutate: func(m *Manifest) { m.Files[0].SHA256 = "A" + goodSHA[1:] }, wantErr: "sha256"},
		{name: "bad sha short", mutate: func(m *Manifest) { m.Files[0].SHA256 = "abc" }, wantErr: "sha256"},
		{name: "negative size", mutate: func(m *Manifest) { m.Files[0].Size = -1 }, wantErr: "size"},
		{name: "duplicate path", mutate: func(m *Manifest) { m.Files[1].Path = m.Files[0].Path }, wantErr: "duplicate"},
		{name: "launcher meta ok", mutate: func(m *Manifest) {
			m.LauncherMeta = json.RawMessage(`{"installedAddons":[],"gameVersion":"1.20.1"}`)
		}},
		{name: "launcher meta invalid json", mutate: func(m *Manifest) { m.LauncherMeta = json.RawMessage(`{"a":`) }, wantErr: "valid JSON"},
		{name: "launcher meta too big", mutate: func(m *Manifest) {
			m.LauncherMeta = json.RawMessage(`"` + strings.Repeat("a", MaxLauncherMetaBytes) + `"`)
		}, wantErr: "launcher_meta is"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := goodManifest()
			tt.mutate(&m)
			err := m.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Validate() = nil, want error containing %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate() = %v, want error containing %q", err, tt.wantErr)
			}
		})
	}
}
