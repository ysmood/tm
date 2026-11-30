//go:build !windows

package server

import (
	"os/exec"
	"syscall"
)

// configureWorkerSysProc detaches the worker from the launching terminal by
// putting it in a new session (Setsid), so closing that terminal won't send it
// SIGHUP. The worker has no controlling terminal of its own; only the shell it
// runs (via go-pty) gets one, on the PTY slave.
func configureWorkerSysProc(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}

	cmd.SysProcAttr.Setsid = true
}
