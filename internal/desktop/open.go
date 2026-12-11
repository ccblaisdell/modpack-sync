package desktop

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

// UIRunning reports whether a Pack Share UI already answers at base, such as
// "http://127.0.0.1:47800". A second copy uses this to open the first one instead.
func UIRunning(base string) bool {
	c := &http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get(base + "/api/state")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// chromiumCandidates lists Chromium-based browsers worth trying on goos, best first.
// Windows 11 always has Edge, so the window mode works there without installing anything.
func chromiumCandidates(goos string, env func(string) string) (paths, names []string) {
	switch goos {
	case "darwin":
		for _, app := range []string{"Google Chrome", "Microsoft Edge", "Brave Browser", "Chromium"} {
			paths = append(paths, "/Applications/"+app+".app/Contents/MacOS/"+app)
		}
	case "windows":
		for _, root := range []string{"ProgramFiles(x86)", "ProgramFiles", "LocalAppData"} {
			base := env(root)
			if base == "" {
				continue
			}
			paths = append(paths,
				filepath.Join(base, "Microsoft", "Edge", "Application", "msedge.exe"),
				filepath.Join(base, "Google", "Chrome", "Application", "chrome.exe"),
				filepath.Join(base, "BraveSoftware", "Brave-Browser", "Application", "brave.exe"))
		}
	default:
		names = []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "microsoft-edge", "brave-browser"}
	}
	return paths, names
}

// findChromium returns the first installed Chromium-based browser, or "".
func findChromium(goos string, env func(string) string, exists func(string) bool, lookPath func(string) (string, error)) string {
	paths, names := chromiumCandidates(goos, env)
	for _, p := range paths {
		if exists(p) {
			return p
		}
	}
	for _, n := range names {
		if p, err := lookPath(n); err == nil {
			return p
		}
	}
	return ""
}

// appWindowCommand opens url as a chromeless app window (no tabs, no address bar)
// using a Chromium-based browser, or returns nil when none is installed.
func appWindowCommand(goos, url string, env func(string) string, exists func(string) bool, lookPath func(string) (string, error)) *exec.Cmd {
	browser := findChromium(goos, env, exists, lookPath)
	if browser == "" {
		return nil
	}
	return exec.Command(browser, "--app="+url, "--window-size=1100,780")
}

// openCommand returns the command that shows url on goos: an app-style window when a
// Chromium browser is installed, otherwise a tab in the default browser.
func openCommand(goos, url string) *exec.Cmd {
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
	if cmd := appWindowCommand(goos, url, os.Getenv, exists, exec.LookPath); cmd != nil {
		return cmd
	}
	return defaultBrowserCommand(goos, url)
}

// defaultBrowserCommand returns the command that opens url in the default browser on goos.
func defaultBrowserCommand(goos, url string) *exec.Cmd {
	switch goos {
	case "darwin":
		return exec.Command("open", url)
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		return exec.Command("xdg-open", url)
	}
}

// revealCommand returns the command that shows a file in the file manager on goos.
func revealCommand(goos, path string) *exec.Cmd {
	switch goos {
	case "darwin":
		return exec.Command("open", "-R", path)
	case "windows":
		return exec.Command("explorer", "/select,"+path)
	default:
		return exec.Command("xdg-open", filepath.Dir(path))
	}
}

// OpenURL shows url in an app-style window when possible, else the default browser.
// It does not wait for the browser.
func OpenURL(url string) error {
	return startDetached(openCommand(runtime.GOOS, url))
}

func revealFile(path string) error {
	return startDetached(revealCommand(runtime.GOOS, path))
}

// startDetached starts cmd and reaps it in the background, so the caller never blocks.
func startDetached(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("starting %s: %w", cmd.Path, err)
	}
	go cmd.Wait()
	return nil
}
