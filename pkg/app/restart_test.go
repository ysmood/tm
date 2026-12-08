//go:build unix

package app_test

// What a reboot leaves of tm's sessions: every process is gone, but the
// sessions' records are not, so the next tm restarts them.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A reboot kills every worker and shell, the server too. The next tm restarts
// each session in the directory its shell last worked in, with its history —
// what had scrolled off and what was still on its screen — kept above a note.
func TestRebootRestartsSession(t *testing.T) {
	e := setupTM(t)
	e.spawn("aaa")

	dir, err := filepath.EvalSymlinks(t.TempDir()) // the physical path the kernel reports
	e.E(err)

	tm := e.start()
	tm.enter("aaa")
	tm.write("cd " + dir + keyEnter)
	tm.run("before")

	// The worker saves the shell's directory and screen every few seconds.
	e.True(gone(func() bool {
		cwd, _ := os.ReadFile(e.paths.CwdFile("aaa"))
		screen, _ := os.ReadFile(e.paths.ScreenFile("aaa"))

		return string(cwd) == dir && strings.Contains(string(screen), "before-42")
	}))

	tm.detach()
	tm.waitExit()

	sess, err := e.st.GetSession("aaa")
	e.E(err)

	// The reboot: the server stops, and every process dies without a word.
	stop := exec.Command(e.bin, "server", "--stop")
	stop.Env = e.env
	e.E(stop.Run())
	e.E(syscall.Kill(sess.PID, syscall.SIGKILL))
	e.E(syscall.Kill(sess.ShellPID, syscall.SIGKILL))
	e.True(pidGone(sess.PID))

	tm = e.start()
	tm.enter("aaa")
	tm.must("before-42")
	tm.must("[tm restarted this session]")

	mark := tm.mark()
	tm.write("pwd" + keyEnter)
	tm.mustFrom(mark, dir)

	tm.detach()
	tm.waitExit()
}
