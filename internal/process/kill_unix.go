//go:build !windows

package process

import (
	"os/exec"
	"syscall"
)

// isolate makes the child lead a session and process group of its own, so the group can be killed
// even when the configured binary is a wrapper script.
func isolate(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

// kill SIGKILLs the group. Called while the child has not been collected, or just after: a group
// id equal to a collected child's pid only matters if the pid was reused, which cannot happen
// before Wait returns; afterwards the signal reaches only stray members of the group.
func kill(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Process.Kill()
	}
}
