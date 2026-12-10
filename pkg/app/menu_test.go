//go:build unix

package app_test

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestMenuRendersUnderPTY runs the real binary inside a pseudo-terminal so Bubble
// Tea starts in full TTY mode, confirms the command palette renders, then quits
// with Ctrl-C.
func TestMenuRendersUnderPTY(t *testing.T) {
	e := setupTM(t)

	tm := e.start()
	tm.must(menuRow)

	tm.write(keyCtrlC)
	tm.waitExit()
}

// TestMenuCreateAttachDetach drives the real menu through the whole flow: create a
// session, attach, run a command in its shell, then detach — which leaves tm for
// the launching shell while the session keeps running. The assertion matches
// executed output ("ok-42" from "$((6*7))"), not the echoed input, so it proves
// the shell actually ran.
func TestMenuCreateAttachDetach(t *testing.T) {
	e := setupTM(t)

	tm := e.start()
	tm.newSession()
	tm.run("ok")

	tm.detach()
	tm.waitExit()
}

// TestNewSessionShowsInitialPrompt creates a new session through the real binary
// and asserts the shell's first prompt is visible immediately, without typing
// anything. The worker reports ready as soon as the shell starts, which can be
// after the shell has already written its prompt into the log (common on Linux,
// rare on macOS); a new session must therefore replay its window so that captured
// prompt is shown, instead of opening to a blank screen until the user presses
// Enter.
func TestNewSessionShowsInitialPrompt(t *testing.T) {
	e := setupTM(t)

	tm := e.start()
	tm.must(menuRow)
	tm.send("ns" + keyEnter) // fuzzy-filter to /new-session and select it
	tm.must(dirPrompt)
	tm.send(keyEnter) // accept the default directory -> the name prompt
	tm.must(namePrompt)

	mark := tm.mark()

	tm.write(keyEnter) // accept the default name -> spawn + attach

	// The prompt must appear on its own, with no command typed.
	tm.mustFrom(mark, testPrompt)

	tm.detach()
	tm.waitExit()
}

// TestMenuReattachCycle drives the real menu through repeated detach/re-attach
// cycles to prove a session survives detaching and can be picked back out of the
// menu's session list more than once. It creates a session and runs a command,
// then detaches, and twice more relaunches tm — each launch is the user running
// tm again, so it gets its own terminal — selects the session from the list, and
// runs another command. Each marker is executed output from the session's own
// shell, not the echoed input, so it only appears if that attach actually reached
// the still-live session.
func TestMenuReattachCycle(t *testing.T) {
	e := setupTM(t)

	tm := e.start()
	tm.newSession()
	tm.run("step1")

	// The worker recorded the session under its generated name; the name is what
	// identifies its row when we come back to the menu.
	sessions, err := e.st.ListSessions()
	e.E(err)
	e.Len(sessions, 1)
	name := sessions[0].Name

	tm.detach()
	tm.waitExit()

	for _, marker := range []string{"step2", "step3"} {
		tm = e.start()
		tm.enter(name)
		tm.run(marker)

		tm.detach()
		tm.waitExit()
	}
}

// TestMenuRestartsDeadSession: a session whose worker dies without ending it
// (SIGKILL here) is restarted, and stays in an open menu. The server sees the
// worker's control connection close without an Exit and starts a new worker. A
// worker that dies again right after a restart can't stay up, so that session is
// removed instead — and drops out of the menu, so it can't be picked and bounce
// back to it.
func TestMenuRestartsDeadSession(t *testing.T) {
	e := setupTM(t)
	pid := e.spawn("victim")

	tm := e.start()
	tm.must("victim") // the live session is listed in the menu

	e.E(syscall.Kill(pid, syscall.SIGKILL))
	e.True(pidGone(pid))

	var restarted int

	e.True(gone(func() bool {
		s, err := e.st.GetSession("victim")
		restarted = s.PID

		return err == nil && s.PID > 0 && s.PID != pid && alive(s.PID)
	}))
	e.Has(tm.screen().visible(), "victim")

	e.E(syscall.Kill(restarted, syscall.SIGKILL))

	screen := tm.waitScreen(func(v *vt) bool { return !strings.Contains(v.visible(), "victim") })
	e.Desc("the dead session is still listed: %s", screen.visible()).
		False(strings.Contains(screen.visible(), "victim"))

	e.True(e.recordGone("victim"))

	tm.write(keyCtrlC)
	tm.waitExit()
}

// A menu opened on leaving a session follows the server like the first one: a
// session made meanwhile shows up in it. The menu left for the session must
// stop waiting for change events, or it takes this one from the menu after it.
func TestMenuFollowsChangesAfterSession(t *testing.T) {
	e := setupTM(t)
	e.spawn("aaa")

	tm := e.start()
	tm.enter("aaa")
	tm.run("IN-SHELL")

	tm.menu()
	tm.detachToMenu()
	tm.quiet()

	e.spawn("bbb")

	tm.mustMenu(func(menu string) bool { return strings.Contains(menu, "bbb") }, "list bbb")

	tm.write(keyEsc)
	tm.waitExit()
}

// The menu opens on the session used last — the next tm too — so Enter goes
// back to it.
func TestMenuOpensOnLastUsedSession(t *testing.T) {
	e := setupTM(t)
	e.spawn("aaa", "bbb")

	tm := e.start()
	tm.mustMenu(func(menu string) bool { return strings.Contains(menu, cursorGlyph+" aaa") }, "open on aaa")

	tm.enter("bbb")
	tm.run("IN-BBB")
	tm.menu()
	tm.detachToMenu()

	tm.mustMenu(func(menu string) bool { return strings.Contains(menu, cursorGlyph+" bbb") }, "open on bbb")

	tm.write(keyEsc)
	tm.waitExit()

	tm = e.start()
	tm.mustMenu(func(menu string) bool { return strings.Contains(menu, cursorGlyph+" bbb") }, "open on bbb")

	tm.write(keyEsc)
	tm.waitExit()
}

// cursorGlyph marks the menu's highlighted row.
const cursorGlyph = ">"

// menuOn is the menu last drawn on screen v, from its header down: the menus
// and notices above it may name sessions it no longer lists.
func menuOn(v *vt) string {
	s := v.visible()
	if i := strings.LastIndex(s, "namespace:"); i >= 0 {
		return s[i:]
	}

	return ""
}

// mustMenu waits for the menu on screen to satisfy ok, failing the test with
// the screen if it never does: it must what.
func (tm *term) mustMenu(ok func(menu string) bool, what string) {
	tm.Helper()

	screen := tm.waitScreen(func(v *vt) bool { return ok(menuOn(v)) }).visible()
	tm.Desc("the menu must %s: %s", what, screen).True(ok(menuOn(tm.screen())))
}

// A session's row shows where its shell is now, not where it started: where a cd
// took it, and while a program runs in its foreground, where that program works.
func TestSessionRowShowsLiveCwd(t *testing.T) {
	e := setupTM(t)
	e.spawn("live")

	moved, job := e.tempDir("tmcd"), e.tempDir("tmjob")

	tm := e.attachRelay("live")
	tm.write("cd " + moved + keyEnter)
	tm.run("moved") // the cd ran before this did

	tm.menu()
	mark := tm.detachToMenu()
	tm.mustFrom(mark, filepath.Base(moved))

	tm.enter("live")
	tm.write("(cd " + job + " && exec sleep 60)" + keyEnter)

	// Nothing on screen says the job is running; the server's listing does.
	e.True(gone(func() bool {
		s, err := e.client().Session(e.ns, "live")

		return err == nil && filepath.Base(s.Cwd) == filepath.Base(job)
	}))

	tm.menu()
	mark = tm.detachToMenu()
	tm.mustFrom(mark, filepath.Base(job))

	tm.write(keyCtrlC)
	tm.waitExit()
}

// tempDir is a fresh directory, named from prefix, removed when the test ends.
func (e *tmEnv) tempDir(prefix string) string {
	dir, err := os.MkdirTemp("", prefix)
	e.E(err)
	e.Cleanup(func() { _ = os.RemoveAll(dir) })

	return dir
}
