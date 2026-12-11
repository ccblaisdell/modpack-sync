package desktop

import (
	"errors"
	"strings"
	"testing"
)

func noEnv(string) string { return "" }

func TestAppWindowUsesChromiumWhenInstalled(t *testing.T) {
	chrome := "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
	exists := func(p string) bool { return p == chrome }
	cmd := appWindowCommand("darwin", "http://127.0.0.1:47800", noEnv, exists, nil)
	if cmd == nil || cmd.Args[0] != chrome {
		t.Fatalf("cmd = %v", cmd)
	}
	if cmd.Args[1] != "--app=http://127.0.0.1:47800" {
		t.Errorf("args = %q", cmd.Args)
	}
}

func TestWindowsFindsEdgeFirst(t *testing.T) {
	env := func(k string) string {
		if k == "ProgramFiles(x86)" {
			return `C:\Program Files (x86)`
		}
		return ""
	}
	exists := func(string) bool { return true }
	got := findChromium("windows", env, exists, nil)
	if !strings.HasSuffix(got, "msedge.exe") {
		t.Errorf("got %q, want Edge", got)
	}
}

func TestLinuxLooksOnPath(t *testing.T) {
	look := func(n string) (string, error) {
		if n == "chromium" {
			return "/usr/bin/chromium", nil
		}
		return "", errors.New("not found")
	}
	if got := findChromium("linux", noEnv, func(string) bool { return false }, look); got != "/usr/bin/chromium" {
		t.Errorf("got %q", got)
	}
}

func TestFallsBackToDefaultBrowser(t *testing.T) {
	look := func(string) (string, error) { return "", errors.New("none") }
	if cmd := appWindowCommand("linux", "http://x", noEnv, func(string) bool { return false }, look); cmd != nil {
		t.Fatalf("expected nil, got %v", cmd)
	}
	for goos, want := range map[string]string{"darwin": "open", "windows": "rundll32", "linux": "xdg-open"} {
		if got := defaultBrowserCommand(goos, "http://x"); !strings.Contains(got.Args[0], want) {
			t.Errorf("%s: %v", goos, got.Args)
		}
	}
}
