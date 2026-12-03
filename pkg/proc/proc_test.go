//go:build linux || darwin

package proc_test

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/proc"
	"github.com/ysmood/tm/pkg/pty"
)

// realDir is a fresh directory by the physical path the kernel reports for it
// (macOS's temp directory sits behind the /var -> /private/var symlink).
func realDir(g got.G) string {
	dir, err := os.MkdirTemp("", "tmproc")
	g.E(err)
	g.Cleanup(func() { _ = os.RemoveAll(dir) })

	dir, err = filepath.EvalSymlinks(dir)
	g.E(err)

	return dir
}

// A process with no terminal is reported where it works.
func TestForegroundCwdNoTerminal(t *testing.T) {
	g := got.T(t)
	dir := realDir(g)

	cmd := exec.Command("sleep", "30")
	cmd.Dir = dir
	// Its own session, so it has no controlling terminal whatever the test's.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	g.E(cmd.Start())
	g.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	g.Eq(proc.ForegroundCwd(cmd.Process.Pid), dir)
}

// A shell is reported where it works at its prompt, and where the program it
// runs in the foreground works while that runs.
func TestForegroundCwdFollowsForegroundJob(t *testing.T) {
	g := got.T(t)
	home, job := realDir(g), realDir(g)

	sh, err := pty.Start("/bin/sh", []string{"-i"}, []string{"PATH=" + os.Getenv("PATH"), "PS1=$ "}, home, 80, 24)
	g.E(err)
	// Ctrl-C ends the job first: a shell waiting on one may not take the hangup
	// the close sends until it finishes.
	g.Cleanup(func() { _, _ = sh.Write([]byte("\x03")); _ = sh.Close(); _ = sh.Wait() })

	go func() { _, _ = io.Copy(io.Discard, sh) }()

	g.True(eventually(func() bool { return proc.ForegroundCwd(sh.PID()) == home }))

	_, err = sh.Write([]byte("(cd " + job + " && exec sleep 30)\n"))
	g.E(err)

	g.True(eventually(func() bool { return proc.ForegroundCwd(sh.PID()) == job }))
}

func TestForegroundCwdNoProcess(t *testing.T) {
	g := got.T(t)
	g.Eq(proc.ForegroundCwd(0), "")
}

// eventually polls ok until it holds or a generous deadline passes.
func eventually(ok func() bool) bool {
	deadline := time.Now().Add(10 * time.Second)

	for !ok() {
		if time.Now().After(deadline) {
			return false
		}

		time.Sleep(20 * time.Millisecond)
	}

	return true
}
