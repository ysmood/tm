//go:build unix

package app_test

import (
	"path/filepath"
	"testing"
)

// keyCtrlT is Ctrl-T: /new-session.
const keyCtrlT = "\x14"

// A session made from the menu opened over another starts where that
// session's shell is working, not where tm was started — the default the
// directory step offers on top, so Ctrl-T, Enter, Enter is all it takes.
func TestNewSessionStartsInCurrentSessionDir(t *testing.T) {
	e := setupTM(t)

	dir, err := filepath.EvalSymlinks(t.TempDir())
	e.E(err)

	tm := e.start()
	tm.newSession()
	tm.write("cd " + dir + keyEnter)
	tm.run("moved")

	mark := tm.menu()
	tm.send(keyCtrlT)
	tm.mustFrom(mark, dirPrompt)
	tm.mustFrom(mark, "> "+dir) // on top, highlighted

	mark = tm.mark()
	tm.send(keyEnter) // the current session's directory -> the name prompt
	tm.mustFrom(mark, namePrompt)

	mark = tm.mark()
	tm.write(keyEnter) // the proposed name -> spawn + switch
	tm.mustFrom(mark, switchedMsg)

	mark = tm.mark()
	tm.write("echo cwd=$(pwd)" + keyEnter)
	tm.mustFrom(mark, "cwd="+dir)
}
