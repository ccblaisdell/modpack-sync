package pack

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

// processLines returns one line per running process, or per process matching
// windowsFilter (a WMI filter such as "Name='java.exe'"). On Windows each line
// is "<process name> <command line>". Elsewhere it is the command line of every
// process. It is a variable so tests can replace it.
var processLines = func(windowsFilter string) ([]string, error) {
	if runtime.GOOS == "windows" {
		script := fmt.Sprintf(`Get-CimInstance Win32_Process -Filter %q | ForEach-Object { $_.Name + " " + $_.CommandLine }`, windowsFilter)
		cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", script)
		hideWindow(cmd)
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("listing processes: %w", err)
		}
		return strings.Split(string(out), "\n"), nil
	}
	out, err := exec.Command("ps", "-axo", "command").Output()
	if err != nil {
		return nil, fmt.Errorf("listing processes: %w", err)
	}
	lines := strings.Split(string(out), "\n")
	if len(lines) > 0 {
		lines = lines[1:] // header
	}
	return lines, nil
}

// MinecraftRunning reports whether a java process has dir in its command line,
// which is how both launchers start the game.
func MinecraftRunning(dir string) (bool, error) {
	lines, err := processLines(`Name='java.exe' OR Name='javaw.exe'`)
	if err != nil {
		return false, err
	}
	return anyLineHasDir(lines, dir), nil
}

// anyLineHasDir reports whether a java process line mentions dir.
func anyLineHasDir(lines []string, dir string) bool {
	want := normalizePath(dir)
	for _, line := range lines {
		l := normalizePath(line)
		if strings.Contains(l, "java") && strings.Contains(l, want) {
			return true
		}
	}
	return false
}

// ModrinthAppRunning reports whether the Modrinth App itself is running.
func ModrinthAppRunning() (bool, error) {
	lines, err := processLines(`Name='Modrinth App.exe'`)
	if err != nil {
		return false, err
	}
	return matchModrinthApp(lines), nil
}

// matchModrinthApp looks for the app's name in process lines. Lines that
// mention java are skipped: the game's own command line contains the
// ModrinthApp data folder, so it would otherwise look like the app.
func matchModrinthApp(lines []string) bool {
	for _, line := range lines {
		l := strings.ToLower(line)
		if strings.Contains(l, "java") {
			continue
		}
		if strings.Contains(l, "modrinth app") || strings.Contains(l, "modrinthapp") || strings.Contains(l, "theseus") {
			return true
		}
	}
	return false
}

func normalizePath(s string) string {
	return strings.ToLower(strings.ReplaceAll(s, `\`, "/"))
}
