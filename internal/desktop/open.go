package desktop

import (
	"fmt"
	"net/http"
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

// openCommand returns the command that opens url in the default browser on goos.
func openCommand(goos, url string) *exec.Cmd {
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

// OpenURL opens url in the default browser. It does not wait for the browser.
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
