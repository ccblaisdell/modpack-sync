//go:build !windows

package update

import (
	"os/exec"
	"syscall"
)

// detach puts the new copy in its own session so it outlives this process.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
