// Package install sets Pack Share up for the current user, without administrator
// rights: it copies the program into a per-user folder, starts it at login, and
// adds a shortcut that opens its window. Uninstall reverses that. Every path and
// every external command is injected, so the tests run in temp folders.
package install

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ccblaisdell/modpack-sync/internal/config"
	"github.com/ccblaisdell/modpack-sync/internal/icon"
)

// Runner runs an external command and returns its combined output.
type Runner func(name string, args ...string) ([]byte, error)

// ExecRunner runs the command for real.
func ExecRunner(name string, args ...string) ([]byte, error) {
	return exec.Command(name, args...).CombinedOutput()
}

// LaunchLabel is the launchd label of the macOS autostart agent.
const LaunchLabel = "com.packshare.app"

// Paths are every location install and uninstall touch.
type Paths struct {
	GOOS         string   // runtime.GOOS on a real run
	Exe          string   // the program being installed; it is copied from here
	AppDir       string   // per-user program folder
	ConfigFile   string   // config.json
	LaunchAgents string   // macOS: ~/Library/LaunchAgents
	UID          int      // macOS: the user ID for launchctl's gui/<uid> domain
	AppFolders   []string // macOS: folders that may already hold "Pack Share.app", checked before Desktop
	Desktop      string   // the Desktop folder; "" on Windows means ask PowerShell
	StartMenu    string   // Windows: the Start menu Programs folder
	Startup      string   // Windows: the Startup folder
	SystemdUser  string   // Linux: ~/.config/systemd/user
	Autostart    string   // Linux: ~/.config/autostart
}

// Options are the settings to write into config.json. A nil field is left as it is.
// A non-nil empty FallbackServers clears the saved fallbacks.
type Options struct {
	Server          *string
	PublishToken    *string
	FallbackServers []string
}

// DefaultPaths returns the real per-user locations for goos.
func DefaultPaths(goos string) (Paths, error) {
	exe, err := os.Executable()
	if err != nil {
		return Paths{}, err
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	cfgPath, err := config.DefaultPath()
	if err != nil {
		return Paths{}, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return Paths{}, err
	}
	p := Paths{GOOS: goos, Exe: exe, ConfigFile: cfgPath, UID: os.Getuid(), Desktop: filepath.Join(home, "Desktop")}
	switch goos {
	case "darwin":
		p.AppDir = filepath.Join(home, "Library", "Application Support", "PackShare")
		p.LaunchAgents = filepath.Join(home, "Library", "LaunchAgents")
		p.AppFolders = []string{"/Applications", filepath.Join(home, "Applications")}
	case "windows":
		local := os.Getenv("LOCALAPPDATA")
		if local == "" {
			local = filepath.Join(home, "AppData", "Local")
		}
		appData, err := os.UserConfigDir() // %APPDATA%
		if err != nil {
			return Paths{}, err
		}
		p.AppDir = filepath.Join(local, "PackShare")
		p.Desktop = "" // the real Desktop folder is asked for, it may be redirected
		p.StartMenu = filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs")
		p.Startup = filepath.Join(p.StartMenu, "Startup")
	default: // linux and other unix
		p.AppDir = filepath.Join(home, ".local", "share", "packshare")
		cfgHome := os.Getenv("XDG_CONFIG_HOME")
		if cfgHome == "" {
			cfgHome = filepath.Join(home, ".config")
		}
		p.SystemdUser = filepath.Join(cfgHome, "systemd", "user")
		p.Autostart = filepath.Join(cfgHome, "autostart")
	}
	return p, nil
}

// ProgramName is the file name of the program in AppDir.
func ProgramName(goos string) string {
	if goos == "windows" {
		return "packshare.exe"
	}
	return "packshare"
}

// windowAppName is the windowless Windows build, used by the Startup and menu shortcuts.
const windowAppName = "packshare-app.exe"

// launcherName is the macOS app bundle on the Desktop, and the old .webloc it replaces.
const (
	launcherName = "Pack Share.app"
	oldWebLoc    = "Pack Share.webloc"
)

// Install copies the program, writes any settings given in opts, and sets up
// autostart and the shortcuts. Progress lines go to out.
func Install(p Paths, opts Options, run Runner, out io.Writer) error {
	if p.AppDir == "" {
		return errors.New("no per-user program folder")
	}
	if opts.Server != nil || opts.PublishToken != nil || opts.FallbackServers != nil {
		if err := writeSettings(p.ConfigFile, opts); err != nil {
			return err
		}
		fmt.Fprintln(out, "settings saved to", p.ConfigFile)
	}

	if err := os.MkdirAll(p.AppDir, 0o755); err != nil {
		return err
	}
	dest := filepath.Join(p.AppDir, ProgramName(p.GOOS))
	if err := replaceProgram(p.GOOS, p.Exe, dest); err != nil {
		return fmt.Errorf("copying the program: %w", err)
	}
	fmt.Fprintln(out, "program:", dest)

	// On Windows the windowless build sits next to the console build, when present.
	target := dest
	if p.GOOS == "windows" {
		sibling := filepath.Join(filepath.Dir(p.Exe), windowAppName)
		if _, err := os.Stat(sibling); err == nil {
			appDest := filepath.Join(p.AppDir, windowAppName)
			if err := replaceProgram(p.GOOS, sibling, appDest); err != nil {
				return fmt.Errorf("copying %s: %w", windowAppName, err)
			}
			target = appDest
		}
	}

	switch p.GOOS {
	case "darwin":
		return installDarwin(p, dest, run, out)
	case "windows":
		return installWindows(p, target, run, out)
	default:
		return installLinux(p, dest, run, out)
	}
}

// Uninstall stops Pack Share, removes autostart and the shortcuts, and keeps the
// program folder and config unless purge is set.
func Uninstall(p Paths, run Runner, purge bool, out io.Writer) error {
	if p.AppDir == "" {
		return errors.New("no per-user program folder")
	}
	switch p.GOOS {
	case "darwin":
		uninstallDarwin(p, run, out)
	case "windows":
		uninstallWindows(p, run, out)
	default:
		uninstallLinux(p, run, out)
	}
	if !purge {
		fmt.Fprintln(out, "kept the program folder and config; add --purge to remove them too")
		return nil
	}
	if err := os.RemoveAll(p.AppDir); err != nil {
		return err
	}
	if err := os.Remove(p.ConfigFile); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	os.Remove(filepath.Dir(p.ConfigFile)) // only if now empty
	fmt.Fprintln(out, "removed", p.AppDir, "and the config")
	return nil
}

func writeSettings(path string, opts Options) error {
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	if opts.Server != nil {
		if strings.TrimSpace(*opts.Server) == "" {
			return errors.New("--server needs a URL")
		}
		cfg.Server = strings.TrimSpace(*opts.Server)
	}
	if opts.PublishToken != nil {
		cfg.PublishToken = strings.TrimSpace(*opts.PublishToken)
	}
	if opts.FallbackServers != nil {
		for _, s := range opts.FallbackServers {
			u, err := url.Parse(s)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return fmt.Errorf("--fallback-server needs an http:// or https:// URL, got %q", s)
			}
		}
		cfg.FallbackServers = opts.FallbackServers
	}
	return config.Save(path, cfg)
}

// replaceProgram copies src to dst, replacing dst even when it is running. On
// Windows a running file cannot be overwritten or deleted, but it can be renamed,
// so the old copy is moved to dst.old first.
func replaceProgram(goos, src, dst string) error {
	if same(src, dst) {
		return nil
	}
	tmp := dst + ".new"
	if err := copyExecutable(src, tmp); err != nil {
		return err
	}
	if goos == "windows" {
		old := dst + ".old"
		os.Remove(old) // an older leftover; fails silently if still in use
		if _, err := os.Stat(dst); err == nil {
			if err := os.Rename(dst, old); err != nil {
				os.Remove(tmp)
				return fmt.Errorf("moving the old copy aside: %w", err)
			}
		}
	}
	return os.Rename(tmp, dst)
}

func same(a, b string) bool {
	fa, err := os.Stat(a)
	if err != nil {
		return false
	}
	fb, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(fa, fb)
}

func copyExecutable(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chmod(dst, 0o755)
}

// ---- macOS ----

func installDarwin(p Paths, program string, run Runner, out io.Writer) error {
	if err := os.MkdirAll(p.LaunchAgents, 0o755); err != nil {
		return err
	}
	plistPath := filepath.Join(p.LaunchAgents, LaunchLabel+".plist")
	if err := os.WriteFile(plistPath, []byte(LaunchAgentPlist(program)), 0o644); err != nil {
		return err
	}
	domain := fmt.Sprintf("gui/%d", p.UID)
	run("launchctl", "bootout", domain+"/"+LaunchLabel) // not loaded yet is fine
	if output, err := run("launchctl", "bootstrap", domain, plistPath); err != nil {
		return fmt.Errorf("starting the agent: %w: %s", err, strings.TrimSpace(string(output)))
	}
	fmt.Fprintln(out, "autostart:", plistPath)

	if p.Desktop != "" {
		if _, err := os.Stat(p.Desktop); err == nil {
			os.Remove(filepath.Join(p.Desktop, oldWebLoc)) // replaced by the app bundle
		}
	}
	// An existing bundle is updated where it lives (for example in /Applications);
	// only when there is none is a new one made on the Desktop.
	app := findLauncher(p)
	if app == "" && p.Desktop != "" {
		if _, err := os.Stat(p.Desktop); err == nil {
			app = filepath.Join(p.Desktop, launcherName)
		}
	}
	if app != "" {
		if err := writeLauncher(app, program); err != nil {
			return err
		}
		fmt.Fprintln(out, "shortcut:", app)
	}
	return nil
}

// findLauncher returns the first existing "Pack Share.app" in AppFolders, then on
// the Desktop, or "" when there is none.
func findLauncher(p Paths) string {
	for _, dir := range append(append([]string{}, p.AppFolders...), p.Desktop) {
		if dir == "" {
			continue
		}
		app := filepath.Join(dir, launcherName)
		if fi, err := os.Stat(app); err == nil && fi.IsDir() {
			return app
		}
	}
	return ""
}

// writeLauncher writes the app bundle that runs "<program> run --open".
func writeLauncher(app, program string) error {
	os.RemoveAll(app) // replace any earlier bundle cleanly
	macOS := filepath.Join(app, "Contents", "MacOS")
	resources := filepath.Join(app, "Contents", "Resources")
	if err := os.MkdirAll(macOS, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(resources, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(app, "Contents", "Info.plist"), []byte(LauncherPlist()), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(resources, "AppIcon.icns"), icon.ICNS, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(macOS, "PackShare"), []byte(LauncherScript(program)), 0o755)
}

// LauncherPlist is the Info.plist of the app bundle. LSUIElement keeps it out of the Dock.
func LauncherPlist() string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleName</key>
	<string>Pack Share</string>
	<key>CFBundleDisplayName</key>
	<string>Pack Share</string>
	<key>CFBundleExecutable</key>
	<string>PackShare</string>
	<key>CFBundleIdentifier</key>
	<string>com.packshare.launcher</string>
	<key>CFBundlePackageType</key>
	<string>APPL</string>
	<key>CFBundleVersion</key>
	<string>1</string>
	<key>CFBundleIconFile</key>
	<string>AppIcon</string>
	<key>LSUIElement</key>
	<true/>
</dict>
</plist>
`
}

// LauncherScript is the app's executable: it runs the program and shows its window.
func LauncherScript(program string) string {
	return "#!/bin/sh\nexec " + shQuote(program) + " run --open\n"
}

// shQuote quotes s as one POSIX shell word.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// LaunchAgentPlist is the launchd agent that runs "<program> run" at login and keeps it running.
func LaunchAgentPlist(program string) string {
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + LaunchLabel + `</string>
	<key>ProgramArguments</key>
	<array>
		<string>` + xmlEscape(program) + `</string>
		<string>run</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>StandardOutPath</key>
	<string>` + xmlEscape(filepath.Join(filepath.Dir(program), "launchd.log")) + `</string>
	<key>StandardErrorPath</key>
	<string>` + xmlEscape(filepath.Join(filepath.Dir(program), "launchd.log")) + `</string>
</dict>
</plist>
`)
	return b.String()
}

func uninstallDarwin(p Paths, run Runner, out io.Writer) {
	run("launchctl", "bootout", fmt.Sprintf("gui/%d/%s", p.UID, LaunchLabel)) // stops it
	removeFile(filepath.Join(p.LaunchAgents, LaunchLabel+".plist"), out)
	for _, dir := range append(append([]string{}, p.AppFolders...), p.Desktop) {
		if dir != "" {
			removeAll(filepath.Join(dir, launcherName), out)
		}
	}
	if p.Desktop != "" {
		removeFile(filepath.Join(p.Desktop, oldWebLoc), out)
	}
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

// ---- Windows ----

func installWindows(p Paths, target string, run Runner, out io.Writer) error {
	desktopDir, err := windowsDesktop(p, run)
	if err != nil {
		return err
	}
	icoPath := filepath.Join(p.AppDir, windowIcon)
	if err := os.WriteFile(icoPath, icon.ICO, 0o644); err != nil {
		return fmt.Errorf("writing the icon: %w", err)
	}
	if err := os.MkdirAll(p.Startup, 0o755); err != nil {
		return err
	}
	lnk := filepath.Join(p.Startup, windowLnk)
	if output, err := run("powershell", "-NoProfile", "-NonInteractive", "-Command",
		startupShortcutScript(lnk, target, filepath.Dir(target), icoPath)); err != nil {
		return fmt.Errorf("creating the Startup shortcut: %w: %s", err, strings.TrimSpace(string(output)))
	}
	fmt.Fprintln(out, "autostart:", lnk)

	if err := os.MkdirAll(p.StartMenu, 0o755); err != nil {
		return err
	}
	os.Remove(filepath.Join(p.StartMenu, oldURLFile)) // replaced by the .lnk below
	menu := filepath.Join(p.StartMenu, windowLnk)
	if output, err := run("powershell", "-NoProfile", "-NonInteractive", "-Command",
		windowShortcutScript(menu, target, filepath.Dir(target), icoPath)); err != nil {
		return fmt.Errorf("creating the Start menu shortcut: %w: %s", err, strings.TrimSpace(string(output)))
	}
	fmt.Fprintln(out, "start menu:", menu)

	if desktopDir != "" {
		os.Remove(filepath.Join(desktopDir, oldURLFile)) // replaced by the .lnk below
		desk := filepath.Join(desktopDir, windowLnk)
		if output, err := run("powershell", "-NoProfile", "-NonInteractive", "-Command",
			windowShortcutScript(desk, target, filepath.Dir(target), icoPath)); err != nil {
			return fmt.Errorf("creating the Desktop shortcut: %w: %s", err, strings.TrimSpace(string(output)))
		}
		fmt.Fprintln(out, "shortcut:", desk)
	}

	// Start it now as well, so the user does not have to sign out first. A one-off
	// interactive scheduled task starts it in the signed-in user's desktop session
	// even when install runs over SSH, where Start-Process would die with the session.
	const task = "PackShareStartNow"
	if output, err := run("schtasks", "/create", "/tn", task, "/tr", `"`+target+`" run`,
		"/sc", "once", "/st", "23:59", "/it", "/f"); err != nil {
		fmt.Fprintf(out, "could not start Pack Share now (it will start at next sign-in): %v: %s\n", err, strings.TrimSpace(string(output)))
		return nil
	}
	if output, err := run("schtasks", "/run", "/tn", task); err != nil {
		fmt.Fprintf(out, "could not start Pack Share now (it will start at next sign-in): %v: %s\n", err, strings.TrimSpace(string(output)))
	} else {
		fmt.Fprintln(out, "started Pack Share")
	}
	_, _ = run("schtasks", "/delete", "/tn", task, "/f")
	return nil
}

// windowLnk is the name of the Pack Share shortcut in the Start menu, Desktop and Startup folders.
// oldURLFile is the internet shortcut an earlier version wrote there.
// windowIcon is the icon file in the program folder that the shortcuts point at.
const (
	windowLnk  = "Pack Share.lnk"
	oldURLFile = "Pack Share.url"
	windowIcon = "packshare.ico"
)

// startupShortcutScript builds the PowerShell that creates the Startup .lnk: it
// runs "run" in a minimized window, the closest a console-less launch gets.
func startupShortcutScript(lnk, target, workDir, icon string) string {
	return shortcutScript(lnk, target, "run", workDir, icon, 7)
}

// windowShortcutScript builds the PowerShell that creates a Start menu or Desktop
// .lnk: it runs "run --open", which shows the Pack Share window in a normal window.
func windowShortcutScript(lnk, target, workDir, icon string) string {
	return shortcutScript(lnk, target, "run --open", workDir, icon, 1)
}

// shortcutScript builds the PowerShell that creates a .lnk running target with args,
// showing the icon file at icon. windowStyle is the WindowStyle of the shortcut:
// 1 normal, 7 minimized.
func shortcutScript(lnk, target, args, workDir, icon string, windowStyle int) string {
	return "$s = (New-Object -ComObject WScript.Shell).CreateShortcut(" + psQuote(lnk) + "); " +
		"$s.TargetPath = " + psQuote(target) + "; " +
		"$s.Arguments = " + psQuote(args) + "; " +
		"$s.WorkingDirectory = " + psQuote(workDir) + "; " +
		"$s.WindowStyle = " + strconv.Itoa(windowStyle) + "; " +
		"$s.IconLocation = " + psQuote(icon) + "; " +
		"$s.Description = 'Pack Share'; " +
		"$s.Save()"
}

// windowsDesktop returns the real Desktop folder, which may be redirected to OneDrive.
func windowsDesktop(p Paths, run Runner) (string, error) {
	if p.Desktop != "" {
		return p.Desktop, nil
	}
	output, err := run("powershell", "-NoProfile", "-NonInteractive", "-Command", "[Environment]::GetFolderPath('Desktop')")
	if err != nil {
		return "", fmt.Errorf("finding the Desktop folder: %w", err)
	}
	return strings.TrimSpace(string(output)), nil
}

func psQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func uninstallWindows(p Paths, run Runner, out io.Writer) {
	run("powershell", "-NoProfile", "-NonInteractive", "-Command",
		"Get-Process -Name packshare,packshare-app -ErrorAction SilentlyContinue | Stop-Process -Force")
	removeFile(filepath.Join(p.Startup, windowLnk), out)
	removeFile(filepath.Join(p.StartMenu, windowLnk), out)
	removeFile(filepath.Join(p.StartMenu, oldURLFile), out)
	if desktopDir, err := windowsDesktop(p, run); err == nil && desktopDir != "" {
		removeFile(filepath.Join(desktopDir, windowLnk), out)
		removeFile(filepath.Join(desktopDir, oldURLFile), out)
	}
	removeFile(filepath.Join(p.AppDir, "packshare.exe.old"), out)
	removeFile(filepath.Join(p.AppDir, windowAppName+".old"), out)
}

// ---- Linux ----

// linuxIcon is the logo PNG in the program folder that the application entry points at.
const linuxIcon = "packshare.png"

// systemdAvailable reports whether a systemd user manager answers.
func systemdAvailable(run Runner) bool {
	_, err := run("systemctl", "--user", "show-environment")
	return err == nil
}

func installLinux(p Paths, program string, run Runner, out io.Writer) error {
	if err := os.MkdirAll(p.AppDir, 0o755); err != nil {
		return err
	}
	iconPath := filepath.Join(p.AppDir, linuxIcon)
	if err := os.WriteFile(iconPath, icon.PNG(256), 0o644); err != nil {
		return fmt.Errorf("writing the icon: %w", err)
	}
	if systemdAvailable(run) {
		if err := os.MkdirAll(p.SystemdUser, 0o755); err != nil {
			return err
		}
		unit := filepath.Join(p.SystemdUser, "packshare.service")
		if err := os.WriteFile(unit, []byte(SystemdUnit(program)), 0o644); err != nil {
			return err
		}
		if output, err := run("systemctl", "--user", "daemon-reload"); err != nil {
			return fmt.Errorf("systemctl daemon-reload: %w: %s", err, strings.TrimSpace(string(output)))
		}
		if output, err := run("systemctl", "--user", "enable", "--now", "packshare.service"); err != nil {
			return fmt.Errorf("enabling the service: %w: %s", err, strings.TrimSpace(string(output)))
		}
		fmt.Fprintln(out, "autostart:", unit)
	} else {
		// No user systemd: an XDG autostart entry runs the app at the next login.
		if err := os.MkdirAll(p.Autostart, 0o755); err != nil {
			return err
		}
		entry := filepath.Join(p.Autostart, "packshare.desktop")
		if err := os.WriteFile(entry, []byte(AutostartEntry(program)), 0o644); err != nil {
			return err
		}
		fmt.Fprintln(out, "autostart (starts at next login):", entry)
	}

	if p.Desktop != "" {
		if fi, err := os.Stat(p.Desktop); err == nil && fi.IsDir() {
			link := filepath.Join(p.Desktop, "pack-share.desktop")
			if err := os.WriteFile(link, []byte(ShortcutEntry(program, iconPath)), 0o755); err != nil {
				return err
			}
			fmt.Fprintln(out, "shortcut:", link)
		}
	}
	return nil
}

// SystemdUnit is the user service that runs "<program> run" and restarts it on failure.
func SystemdUnit(program string) string {
	return `[Unit]
Description=Pack Share
After=network-online.target

[Service]
ExecStart=` + systemdQuote(program) + ` run
Restart=on-failure

[Install]
WantedBy=default.target
`
}

// AutostartEntry is the XDG autostart file used when systemd is not available.
func AutostartEntry(program string) string {
	return `[Desktop Entry]
Type=Application
Name=Pack Share
Exec=` + desktopQuote(program) + ` run
Terminal=false
X-GNOME-Autostart-enabled=true
`
}

// ShortcutEntry is the Desktop launcher that runs "<program> run --open", which shows the window.
// icon is the absolute path of the logo image.
func ShortcutEntry(program, icon string) string {
	return `[Desktop Entry]
Type=Application
Name=Pack Share
Exec=` + desktopQuote(program) + ` run --open
Terminal=false
Icon=` + icon + `
Categories=Game;
`
}

// systemdQuote quotes an ExecStart word when it has spaces.
func systemdQuote(s string) string {
	if !strings.ContainsAny(s, " \t\"\\") {
		return s
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// desktopQuote quotes an Exec word when it has spaces, as the desktop entry spec asks.
func desktopQuote(s string) string {
	if !strings.ContainsAny(s, " \t\"\\`$") {
		return s
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`", `$`, `\$`).Replace(s) + `"`
}

func uninstallLinux(p Paths, run Runner, out io.Writer) {
	if systemdAvailable(run) {
		run("systemctl", "--user", "disable", "--now", "packshare.service")
		removeFile(filepath.Join(p.SystemdUser, "packshare.service"), out)
		run("systemctl", "--user", "daemon-reload")
	}
	removeFile(filepath.Join(p.Autostart, "packshare.desktop"), out)
	if p.Desktop != "" {
		removeFile(filepath.Join(p.Desktop, "pack-share.desktop"), out)
	}
}

// removeFile deletes path if it exists and says so. Other errors are not fatal:
// uninstall keeps going and reports what it could not do.
func removeFile(path string, out io.Writer) {
	err := os.Remove(path)
	switch {
	case err == nil:
		fmt.Fprintln(out, "removed", path)
	case errors.Is(err, fs.ErrNotExist):
	default:
		fmt.Fprintln(out, "could not remove", path+":", err)
	}
}

// removeAll deletes a folder tree if it exists and says so, like removeFile.
func removeAll(path string, out io.Writer) {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err := os.RemoveAll(path); err != nil {
		fmt.Fprintln(out, "could not remove", path+":", err)
		return
	}
	fmt.Fprintln(out, "removed", path)
}
