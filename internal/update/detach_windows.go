//go:build windows

package update

import (
	"os/exec"
	"syscall"
)

// detach lets the new copy outlive this process and keeps it from opening a console.
func detach(cmd *exec.Cmd) {
	const detachedProcess, createNoWindow = 0x8, 0x08000000
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: detachedProcess | createNoWindow}
}
