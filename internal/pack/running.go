package pack

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

// processCommands returns the command line of every running process that could
// be Minecraft. It is a variable so tests can replace it.
var processCommands = func() ([]string, error) {
	if runtime.GOOS == "windows" {
		out, err := exec.Command("powershell", "-NoProfile", "-Command",
			`Get-CimInstance Win32_Process -Filter "Name='java.exe' OR Name='javaw.exe'" | ForEach-Object { $_.CommandLine }`).Output()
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
	lines, err := processCommands()
	if err != nil {
		return false, err
	}
	want := strings.ToLower(strings.ReplaceAll(dir, `\`, "/"))
	for _, line := range lines {
		l := strings.ToLower(strings.ReplaceAll(line, `\`, "/"))
		if strings.Contains(l, "java") && strings.Contains(l, want) {
			return true, nil
		}
	}
	return false, nil
}
