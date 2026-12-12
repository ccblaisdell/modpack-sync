package install

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ccblaisdell/modpack-sync/internal/config"
	"github.com/ccblaisdell/modpack-sync/internal/icon"
)

// fakeRunner records every command and never runs one.
type fakeRunner struct {
	calls   []string
	systemd bool   // whether "systemctl --user" answers
	desktop string // what PowerShell reports as the Desktop folder
}

func (f *fakeRunner) run(name string, args ...string) ([]byte, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, line)
	switch {
	case name == "systemctl" && len(args) > 1 && args[1] == "show-environment":
		if !f.systemd {
			return []byte("Failed to connect to bus"), errors.New("exit status 1")
		}
	case name == "powershell" && strings.Contains(line, "GetFolderPath"):
		return []byte(f.desktop + "\r\n"), nil
	}
	return nil, nil
}

func (f *fakeRunner) called(sub string) bool {
	for _, c := range f.calls {
		if strings.Contains(c, sub) {
			return true
		}
	}
	return false
}

// testPaths puts every location in a temp folder, with a fake program to install.
func testPaths(t *testing.T, goos string) (Paths, string) {
	t.Helper()
	root := t.TempDir()
	src := filepath.Join(root, "download")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(src, ProgramName(goos))
	if err := os.WriteFile(exe, []byte("new program"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := Paths{
		GOOS:         goos,
		Exe:          exe,
		AppDir:       filepath.Join(root, "app", "PackShare"),
		ConfigFile:   filepath.Join(root, "config", "packshare", "config.json"),
		LaunchAgents: filepath.Join(root, "LaunchAgents"),
		UID:          501,
		Desktop:      filepath.Join(root, "Desktop"),
		StartMenu:    filepath.Join(root, "StartMenu"),
		Startup:      filepath.Join(root, "StartMenu", "Startup"),
		SystemdUser:  filepath.Join(root, "systemd", "user"),
		Autostart:    filepath.Join(root, "autostart"),
	}
	return p, root
}

func str(s string) *string { return &s }

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestDarwinInstallAndUninstall(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("path separators")
	}
	p, _ := testPaths(t, "darwin")
	if err := os.MkdirAll(p.Desktop, 0o755); err != nil {
		t.Fatal(err)
	}
	fr := &fakeRunner{}
	var out bytes.Buffer
	opts := Options{Server: str("http://pack.test:8765"), PublishToken: str("tok-1")}
	if err := Install(p, opts, fr.run, &out); err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(p.AppDir, "packshare")
	fi, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o100 == 0 {
		t.Errorf("program is not executable: %v", fi.Mode())
	}
	if mustRead(t, dest) != "new program" {
		t.Error("program content was not copied")
	}

	plist := mustRead(t, filepath.Join(p.LaunchAgents, "com.packshare.app.plist"))
	if plist != LaunchAgentPlist(dest) {
		t.Errorf("plist differs from LaunchAgentPlist")
	}
	for _, want := range []string{"<string>com.packshare.app</string>", "<string>" + dest + "</string>",
		"<string>run</string>", "<key>RunAtLoad</key>\n\t<true/>",
		"<key>KeepAlive</key>\n\t<dict>\n\t\t<key>SuccessfulExit</key>\n\t\t<false/>\n\t</dict>"} {
		if !strings.Contains(plist, want) {
			t.Errorf("plist missing %q", want)
		}
	}
	if !fr.called("launchctl bootstrap gui/501 " + filepath.Join(p.LaunchAgents, "com.packshare.app.plist")) {
		t.Errorf("no bootstrap call in %v", fr.calls)
	}

	app := filepath.Join(p.Desktop, "Pack Share.app")
	if mustRead(t, filepath.Join(app, "Contents", "Info.plist")) != LauncherPlist() {
		t.Error("Info.plist differs from LauncherPlist")
	}
	launcher := filepath.Join(app, "Contents", "MacOS", "PackShare")
	if mustRead(t, launcher) != LauncherScript(dest) {
		t.Error("launcher differs from LauncherScript")
	}
	if fi, err := os.Stat(launcher); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("launcher is not 0755: %v", err)
	}
	if !strings.Contains(mustRead(t, launcher), "exec '"+dest+"' run --open") {
		t.Error("launcher does not run the program with --open")
	}
	if mustRead(t, filepath.Join(app, "Contents", "Resources", "AppIcon.icns")) != string(icon.ICNS) {
		t.Error("AppIcon.icns is not the logo icon")
	}
	if !strings.Contains(LauncherPlist(), "<key>CFBundleIconFile</key>\n\t<string>AppIcon</string>") {
		t.Error("Info.plist does not reference AppIcon")
	}

	cfg, err := config.Load(p.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "http://pack.test:8765" || cfg.PublishToken != "tok-1" {
		t.Errorf("config = %+v", cfg)
	}

	// Install again with no flags: the settings stay.
	if err := Install(p, Options{}, fr.run, &out); err != nil {
		t.Fatal(err)
	}
	cfg, _ = config.Load(p.ConfigFile)
	if cfg.Server != "http://pack.test:8765" || cfg.PublishToken != "tok-1" {
		t.Errorf("settings changed on a plain reinstall: %+v", cfg)
	}

	// Uninstall keeps the program folder and config.
	if err := Uninstall(p, fr.run, false, &out); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(p.LaunchAgents, "com.packshare.app.plist")) || exists(app) {
		t.Error("autostart or shortcut left behind")
	}
	if !fr.called("launchctl bootout gui/501/com.packshare.app") {
		t.Error("service was not stopped")
	}
	if !exists(dest) || !exists(p.ConfigFile) {
		t.Error("uninstall without --purge removed the program or config")
	}

	// Purge removes both.
	if err := Uninstall(p, fr.run, true, &out); err != nil {
		t.Fatal(err)
	}
	if exists(p.AppDir) || exists(p.ConfigFile) {
		t.Error("purge left the program folder or config")
	}
}

func TestDarwinReplacesOldWebLoc(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("path separators")
	}
	p, _ := testPaths(t, "darwin")
	if err := os.MkdirAll(p.Desktop, 0o755); err != nil {
		t.Fatal(err)
	}
	oldLoc := filepath.Join(p.Desktop, "Pack Share.webloc")
	if err := os.WriteFile(oldLoc, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	fr := &fakeRunner{}
	if err := Install(p, Options{}, fr.run, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if exists(oldLoc) {
		t.Error("old Pack Share.webloc left behind")
	}
	if !exists(filepath.Join(p.Desktop, "Pack Share.app", "Contents", "MacOS", "PackShare")) {
		t.Error("app bundle not written")
	}
	if err := Uninstall(p, fr.run, false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(p.Desktop, "Pack Share.app")) {
		t.Error("app bundle left behind")
	}
}

func TestDarwinUpdatesBundleInAppFolderWithoutDesktopCopy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("path separators")
	}
	p, root := testPaths(t, "darwin")
	if err := os.MkdirAll(p.Desktop, 0o755); err != nil {
		t.Fatal(err)
	}
	apps := filepath.Join(root, "Applications")
	existing := filepath.Join(apps, "Pack Share.app")
	if err := os.MkdirAll(filepath.Join(existing, "Contents", "MacOS"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(existing, "Contents", "Info.plist"), []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	p.AppFolders = []string{apps}
	fr := &fakeRunner{}
	if err := Install(p, Options{}, fr.run, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if mustRead(t, filepath.Join(existing, "Contents", "Info.plist")) != LauncherPlist() {
		t.Error("bundle in the app folder was not updated")
	}
	if mustRead(t, filepath.Join(existing, "Contents", "Resources", "AppIcon.icns")) != string(icon.ICNS) {
		t.Error("bundle in the app folder has no icon")
	}
	if exists(filepath.Join(p.Desktop, "Pack Share.app")) {
		t.Error("a Desktop copy was made although the app already exists in an app folder")
	}

	if err := Uninstall(p, fr.run, false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if exists(existing) {
		t.Error("bundle in the app folder left behind after uninstall")
	}
}

func TestDarwinFindsBundleOnDesktopWhenNotInAppFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("path separators")
	}
	p, root := testPaths(t, "darwin")
	if err := os.MkdirAll(p.Desktop, 0o755); err != nil {
		t.Fatal(err)
	}
	p.AppFolders = []string{filepath.Join(root, "Applications")} // does not exist
	desk := filepath.Join(p.Desktop, "Pack Share.app")
	if err := os.MkdirAll(desk, 0o755); err != nil {
		t.Fatal(err)
	}
	fr := &fakeRunner{}
	if err := Install(p, Options{}, fr.run, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if mustRead(t, filepath.Join(desk, "Contents", "Info.plist")) != LauncherPlist() {
		t.Error("Desktop bundle was not updated")
	}
	if exists(filepath.Join(root, "Applications", "Pack Share.app")) {
		t.Error("a bundle was created in a missing app folder")
	}
}

func TestInstallFromInstalledCopyDoesNotCopyOntoItself(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("path separators")
	}
	p, _ := testPaths(t, "darwin")
	dest := filepath.Join(p.AppDir, "packshare")
	if err := os.MkdirAll(p.AppDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, []byte("already here"), 0o755); err != nil {
		t.Fatal(err)
	}
	p.Exe = dest
	fr := &fakeRunner{}
	if err := Install(p, Options{}, fr.run, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if mustRead(t, dest) != "already here" {
		t.Error("program was rewritten although it is the running copy")
	}
	if exists(dest + ".new") {
		t.Error("a temp copy was left behind")
	}
}

func TestSettingsFlagsKeepOtherValues(t *testing.T) {
	p, _ := testPaths(t, "linux")
	fr := &fakeRunner{}
	if err := Install(p, Options{PublishToken: str("secret")}, fr.run, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if err := Install(p, Options{Server: str("http://other.test:8765")}, fr.run, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(p.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "http://other.test:8765" || cfg.PublishToken != "secret" {
		t.Errorf("config = %+v, want the new server and the kept token", cfg)
	}
	if err := Install(p, Options{Server: str("  ")}, fr.run, &bytes.Buffer{}); err == nil {
		t.Error("an empty --server was accepted")
	}
}

func TestFallbackServersSetKeepAndClear(t *testing.T) {
	p, _ := testPaths(t, "linux")
	fr := &fakeRunner{}
	fallbacks := func(t *testing.T) []string {
		t.Helper()
		cfg, err := config.Load(p.ConfigFile)
		if err != nil {
			t.Fatal(err)
		}
		return cfg.FallbackServers
	}

	opts := Options{FallbackServers: []string{"http://100.64.0.1:8765", "https://pack.example.test"}}
	if err := Install(p, opts, fr.run, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if got := fallbacks(t); len(got) != 2 || got[0] != "http://100.64.0.1:8765" || got[1] != "https://pack.example.test" {
		t.Errorf("fallback_servers = %q", got)
	}

	// Leaving the flag out keeps the saved fallbacks.
	if err := Install(p, Options{PublishToken: str("secret")}, fr.run, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if got := fallbacks(t); len(got) != 2 {
		t.Errorf("fallback_servers = %q after an install without the flag, want them kept", got)
	}

	// A bad URL is refused and nothing is saved.
	err := Install(p, Options{FallbackServers: []string{"100.64.0.1:8765"}}, fr.run, &bytes.Buffer{})
	if err == nil {
		t.Fatal("a fallback without a scheme was accepted")
	}
	if got := fallbacks(t); len(got) != 2 {
		t.Errorf("fallback_servers = %q after a refused value, want them kept", got)
	}

	// An empty, non-nil list clears them.
	if err := Install(p, Options{FallbackServers: []string{}}, fr.run, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if got := fallbacks(t); len(got) != 0 {
		t.Errorf("fallback_servers = %q, want none after clearing", got)
	}
}

func TestLinuxWithSystemd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("path separators")
	}
	p, _ := testPaths(t, "linux")
	if err := os.MkdirAll(p.Desktop, 0o755); err != nil {
		t.Fatal(err)
	}
	fr := &fakeRunner{systemd: true}
	if err := Install(p, Options{}, fr.run, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(p.AppDir, "packshare")
	unit := mustRead(t, filepath.Join(p.SystemdUser, "packshare.service"))
	if unit != SystemdUnit(dest) {
		t.Errorf("unit differs from SystemdUnit")
	}
	if !strings.Contains(unit, "ExecStart="+dest+" run\n") || !strings.Contains(unit, "WantedBy=default.target") {
		t.Errorf("unit = %s", unit)
	}
	if !fr.called("systemctl --user enable --now packshare.service") {
		t.Errorf("service not enabled: %v", fr.calls)
	}
	if exists(filepath.Join(p.Autostart, "packshare.desktop")) {
		t.Error("XDG autostart written although systemd is used")
	}
	iconPath := filepath.Join(p.AppDir, "packshare.png")
	if mustRead(t, iconPath) != string(icon.PNG(256)) {
		t.Error("packshare.png is not the 256 px logo")
	}
	if fi, err := os.Stat(iconPath); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("icon is not 0644: %v", err)
	}
	link := mustRead(t, filepath.Join(p.Desktop, "pack-share.desktop"))
	if link != ShortcutEntry(dest, iconPath) || !strings.Contains(link, "Type=Application") || !strings.Contains(link, "Exec="+dest+" run --open\n") {
		t.Errorf("link = %s", link)
	}
	if !strings.Contains(link, "Icon="+iconPath+"\n") {
		t.Errorf("desktop entry does not reference the logo: %s", link)
	}
	if fi, err := os.Stat(filepath.Join(p.Desktop, "pack-share.desktop")); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("desktop entry is not 0755: %v", err)
	}

	if err := Uninstall(p, fr.run, false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(p.SystemdUser, "packshare.service")) || exists(filepath.Join(p.Desktop, "pack-share.desktop")) {
		t.Error("unit or link left behind")
	}
	if !fr.called("systemctl --user disable --now packshare.service") {
		t.Error("service not stopped")
	}
}

func TestLinuxWithoutSystemdFallsBackToXDGAutostart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("path separators")
	}
	p, _ := testPaths(t, "linux") // Desktop folder not created
	fr := &fakeRunner{systemd: false}
	if err := Install(p, Options{}, fr.run, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if fr.called("enable") {
		t.Error("tried to enable a service without a user systemd")
	}
	entry := mustRead(t, filepath.Join(p.Autostart, "packshare.desktop"))
	if entry != AutostartEntry(filepath.Join(p.AppDir, "packshare")) {
		t.Errorf("autostart entry differs from AutostartEntry")
	}
	if !strings.Contains(entry, "Exec="+filepath.Join(p.AppDir, "packshare")+" run\n") {
		t.Errorf("entry = %s", entry)
	}
	if exists(filepath.Join(p.SystemdUser, "packshare.service")) {
		t.Error("service unit written without systemd")
	}
	if exists(filepath.Join(p.Desktop, "pack-share.desktop")) {
		t.Error("desktop link written although ~/Desktop does not exist")
	}
}

func TestWindowsInstallAndUninstall(t *testing.T) {
	p, root := testPaths(t, "windows")
	// The windowless build sits next to the console build, so both are copied.
	if err := os.WriteFile(filepath.Join(filepath.Dir(p.Exe), "packshare-app.exe"), []byte("app build"), 0o755); err != nil {
		t.Fatal(err)
	}
	desktop := filepath.Join(root, "OneDrive", "Desktop")
	if err := os.MkdirAll(desktop, 0o755); err != nil {
		t.Fatal(err)
	}
	p.Desktop = ""
	fr := &fakeRunner{desktop: desktop}

	// An older copy that is still in place (it may be running): renamed aside.
	if err := os.MkdirAll(p.AppDir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(p.AppDir, "packshare.exe")
	if err := os.WriteFile(old, []byte("old program"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := Install(p, Options{Server: str("http://pack.test:8765")}, fr.run, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if mustRead(t, old) != "new program" {
		t.Error("program not replaced")
	}
	if mustRead(t, old+".old") != "old program" {
		t.Error("old copy was not kept as .old")
	}
	appExe := filepath.Join(p.AppDir, "packshare-app.exe")
	if mustRead(t, appExe) != "app build" {
		t.Error("windowless build not copied")
	}

	icoPath := filepath.Join(p.AppDir, "packshare.ico")
	if mustRead(t, icoPath) != string(icon.ICO) {
		t.Error("packshare.ico is not the logo icon")
	}

	lnkScript := ""
	for _, c := range fr.calls {
		if strings.Contains(c, "WScript.Shell") && strings.Contains(c, "CreateShortcut('"+filepath.Join(p.Startup, "Pack Share.lnk")+"')") {
			lnkScript = c
		}
	}
	for _, want := range []string{"WindowStyle = 7", "TargetPath = '" + appExe + "'", "Arguments = 'run';", "CreateShortcut('" + filepath.Join(p.Startup, "Pack Share.lnk") + "')", "IconLocation = '" + icoPath + "'"} {
		if !strings.Contains(lnkScript, want) {
			t.Errorf("Startup shortcut script missing %q: %s", want, lnkScript)
		}
	}
	if !fr.called(`schtasks /create /tn PackShareStartNow /tr "`+appExe+`" run /sc once /st 23:59 /it /f`) || !fr.called("schtasks /run /tn PackShareStartNow") {
		t.Errorf("service not started: %v", fr.calls)
	}

	for _, lnk := range []string{filepath.Join(desktop, "Pack Share.lnk"), filepath.Join(p.StartMenu, "Pack Share.lnk")} {
		script := ""
		for _, c := range fr.calls {
			if strings.Contains(c, "WScript.Shell") && strings.Contains(c, "CreateShortcut('"+lnk+"')") {
				script = c
			}
		}
		for _, want := range []string{"TargetPath = '" + appExe + "'", "Arguments = 'run --open'", "WindowStyle = 1", "IconLocation = '" + icoPath + "'"} {
			if !strings.Contains(script, want) {
				t.Errorf("shortcut %s missing %q: %s", lnk, want, script)
			}
		}
	}

	// Earlier .url shortcuts are replaced.
	oldDesk := filepath.Join(desktop, "Pack Share.url")
	if err := os.WriteFile(oldDesk, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Install(p, Options{}, fr.run, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if exists(oldDesk) {
		t.Error("old Pack Share.url left behind after install")
	}

	// Uninstall removes autostart and shortcuts, keeps the program folder.
	if err := Uninstall(p, fr.run, false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(p.Startup, "Pack Share.lnk"),
		filepath.Join(p.StartMenu, "Pack Share.lnk"),
		filepath.Join(p.StartMenu, "Pack Share.url"),
		filepath.Join(desktop, "Pack Share.lnk"),
		oldDesk,
		old + ".old",
	} {
		if exists(path) {
			t.Errorf("%s left behind", path)
		}
	}
	if !exists(appExe) {
		t.Error("uninstall without --purge removed the program")
	}
}

func TestPlistAndNamesAreEscaped(t *testing.T) {
	plist := LaunchAgentPlist("/Users/a&b/<x>/packshare")
	if !strings.Contains(plist, "<string>/Users/a&amp;b/&lt;x&gt;/packshare</string>") {
		t.Errorf("program path not escaped: %s", plist)
	}
	if got := systemdQuote("/home/a b/packshare"); got != `"/home/a b/packshare"` {
		t.Errorf("systemdQuote = %s", got)
	}
	if got := desktopQuote("/home/a b/packshare"); got != `"/home/a b/packshare"` {
		t.Errorf("desktopQuote = %s", got)
	}
	if got := psQuote("it's"); got != "'it''s'" {
		t.Errorf("psQuote = %s", got)
	}
}

// TestAutostartNeverOpensBrowser checks that every autostart entry runs "run"
// without --open, since only --open or the desktop shortcut may show the window.
func TestAutostartNeverOpensBrowser(t *testing.T) {
	for name, text := range map[string]string{
		"plist":         LaunchAgentPlist("/x/packshare"),
		"systemd":       SystemdUnit("/x/packshare"),
		"xdg autostart": AutostartEntry("/x/packshare"),
		"startup lnk":   startupShortcutScript(`C:\s\Pack Share.lnk`, `C:\a\packshare-app.exe`, `C:\a`, `C:\a\packshare.ico`),
	} {
		if strings.Contains(text, "--open") || strings.Contains(text, "OpenURL") {
			t.Errorf("%s opens a browser at login: %s", name, text)
		}
		if !strings.Contains(text, "run") {
			t.Errorf("%s does not run the app: %s", name, text)
		}
	}
	if !strings.Contains(startupShortcutScript("l", "t", "d", "i"), "$s.Arguments = 'run'") {
		t.Error("Startup shortcut does not pass run")
	}
}

func TestLauncherText(t *testing.T) {
	plist := LauncherPlist()
	for _, want := range []string{
		"<key>CFBundleName</key>\n\t<string>Pack Share</string>",
		"<key>CFBundleExecutable</key>\n\t<string>PackShare</string>",
		"<key>CFBundleIdentifier</key>\n\t<string>com.packshare.launcher</string>",
		"<key>CFBundlePackageType</key>\n\t<string>APPL</string>",
		"<key>LSUIElement</key>\n\t<true/>",
	} {
		if !strings.Contains(plist, want) {
			t.Errorf("Info.plist missing %q", want)
		}
	}
	if got := LauncherScript("/Apps/Pack Share/packshare"); got != "#!/bin/sh\nexec '/Apps/Pack Share/packshare' run --open\n" {
		t.Errorf("LauncherScript = %q", got)
	}
	if got := LauncherScript("/x/it's/packshare"); got != "#!/bin/sh\nexec '/x/it'\\''s/packshare' run --open\n" {
		t.Errorf("LauncherScript quoting = %q", got)
	}
}

func TestShortcutScripts(t *testing.T) {
	menu := windowShortcutScript(`C:\m\Pack Share.lnk`, `C:\a\packshare-app.exe`, `C:\a`, `C:\a\packshare.ico`)
	for _, want := range []string{"Arguments = 'run --open'", "WindowStyle = 1", "TargetPath = 'C:\\a\\packshare-app.exe'", "IconLocation = 'C:\\a\\packshare.ico'"} {
		if !strings.Contains(menu, want) {
			t.Errorf("window shortcut missing %q: %s", want, menu)
		}
	}
	startup := startupShortcutScript(`C:\s\Pack Share.lnk`, `C:\a\packshare-app.exe`, `C:\a`, `C:\a\packshare.ico`)
	if !strings.Contains(startup, "Arguments = 'run';") || !strings.Contains(startup, "WindowStyle = 7") {
		t.Errorf("startup shortcut = %s", startup)
	}
	if !strings.Contains(startup, "IconLocation = 'C:\\a\\packshare.ico'") {
		t.Errorf("startup shortcut has no icon: %s", startup)
	}
}

func TestShortcutEntryContent(t *testing.T) {
	got := ShortcutEntry("/home/a b/packshare", "/home/a b/packshare.png")
	for _, want := range []string{
		"Type=Application\n", "Name=Pack Share\n", `Exec="/home/a b/packshare" run --open` + "\n",
		"Terminal=false\n", "Icon=/home/a b/packshare.png\n", "Categories=Game;\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("ShortcutEntry missing %q: %s", want, got)
		}
	}
}
