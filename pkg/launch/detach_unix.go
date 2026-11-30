//go:build !windows

package launch

import (
	"os/exec"
	"syscall"
)

// Detach detaches a background process (a worker, the server) from the
// launching terminal by putting it in a new session (Setsid), so closing that
// terminal won't send it SIGHUP. Neither has a controlling terminal of its own;
// only the shell a worker runs (via go-pty) gets one, on the PTY slave.
func Detach(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}

	cmd.SysProcAttr.Setsid = true
}
