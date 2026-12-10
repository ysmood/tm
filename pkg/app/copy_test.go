//go:build unix

package app_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ysmood/tm/pkg/store"
)

// keyDown is the Down arrow: to the next row.
const keyDown = "\x1b[B"

// shortDir is a new directory with a path short enough for a row and a notice
// to show whole on the test terminal.
func (e *tmEnv) shortDir() string {
	e.Helper()

	dir, err := os.MkdirTemp("/tmp", "tmc")
	e.E(err)
	e.Cleanup(func() { _ = os.RemoveAll(dir) })

	return dir
}

// put writes a file, and the directories it is in.
func (e *tmEnv) put(path, text string) {
	e.Helper()
	e.E(os.MkdirAll(filepath.Dir(path), 0o755))
	e.E(os.WriteFile(path, []byte(text), 0o644))
}

// read is what the file at path holds.
func (e *tmEnv) read(path string) string {
	e.Helper()

	data, err := os.ReadFile(path)
	e.E(err)

	return string(data)
}

// copyMenu opens /copy on a menu that is up and picks the way: to the other
// machine, or from it. What it waits for is the end of each prompt: the menu
// redraws only the cells that changed, and every prompt starts with "Copy".
func (tm *term) copyMenu(upload bool) {
	tm.Helper()

	mark := tm.mark()
	tm.write("/copy" + keyEnter)
	tm.mustFrom(mark, "Copy:")

	from := "here:"

	if !upload {
		from = store.HostName() + ":"

		tm.send(keyDown)
	}

	mark = tm.mark()
	tm.write(keyEnter)
	tm.mustFrom(mark, from)
}

// A file is copied to the machine of a connected namespace with /copy, and a
// folder back from it: what to copy and where to are picked as a new
// session's directory is, on either machine, and what came of it stays in the
// scrollback. Something of the name there already is replaced only when asked.
func TestCopyBetweenMachines(t *testing.T) {
	a, b, addr := sharedPair(t)

	_, err := b.client().Connect(addr)
	b.E(err)

	here, there, back := b.shortDir(), a.shortDir(), b.shortDir()

	b.put(filepath.Join(here, "notes.txt"), "first")
	a.put(filepath.Join(there, "proj", "a"), "aaa")
	a.put(filepath.Join(there, "proj", "sub", "b"), "bbb")
	a.put(filepath.Join(there, "zzmark", "x"), "")

	tm := b.start()
	tm.must(menuRow)

	upload := func(replace bool) {
		tm.Helper()
		tm.copyMenu(true)

		mark := tm.mark()
		tm.send(filepath.Join(here, "notes.txt"))
		tm.write(keyEnter)
		tm.mustFrom(mark, "notes.txt to")

		// The other machine's directory is listed once it has answered.
		mark = tm.mark()
		tm.write(there + "/")
		tm.mustFromRemote(mark, "zzmark")
		tm.quiet()

		mark = tm.mark()
		tm.write(keyEnter)

		if replace {
			tm.mustFromRemote(mark, "replace notes.txt")
			tm.send(keyDown)
			tm.write(keyEnter)
		}

		tm.mustFromRemote(mark, "tm copied")
		tm.mustFrom(mark, "(1 file, 5 B)")
		tm.mustFrom(mark, menuRow)
	}

	upload(false)
	a.Eq(a.read(filepath.Join(there, "notes.txt")), "first")

	b.put(filepath.Join(here, "notes.txt"), "again")
	upload(true)
	a.Eq(a.read(filepath.Join(there, "notes.txt")), "again")

	// A folder, from the other machine: its directories end in "/" where
	// files are listed beside them.
	tm.copyMenu(false)

	mark := tm.mark()
	tm.write(filepath.Join(there, "proj"))
	tm.mustFromRemote(mark, "proj/")
	tm.quiet()

	mark = tm.mark()
	tm.write(keyEnter)
	tm.mustFrom(mark, "proj to here:")

	tm.send(back + "/")

	mark = tm.mark()
	tm.write(keyEnter)
	tm.mustFromRemote(mark, "tm copied")
	tm.mustFrom(mark, "(2 files, 6 B)")
	tm.mustFrom(mark, menuRow)

	b.Eq(b.read(filepath.Join(back, "proj", "a")), "aaa")
	b.Eq(b.read(filepath.Join(back, "proj", "sub", "b")), "bbb")

	// Nothing temporary is left beside what was copied.
	entries, err := os.ReadDir(there)
	a.E(err)
	a.Len(entries, 3)

	tm.write(keyEsc)
	tm.waitExit()
}

// Ctrl-C stops a copy under way, and tm goes back to its menu: nothing of the
// copy is left where it was going.
func TestCopyStopped(t *testing.T) {
	a, b, addr := sharedPair(t)

	_, err := b.client().Connect(addr)
	b.E(err)

	here, there := b.shortDir(), a.shortDir()
	a.put(filepath.Join(there, "zzmark", "x"), "")

	// Large, so the copy is still under way when it is stopped, and all
	// zeros, which takes no room here: a hole.
	big, err := os.Create(filepath.Join(here, "big"))
	b.E(err)
	b.E(big.Truncate(4 << 30))
	b.E(big.Close())

	tm := b.start()
	tm.must(menuRow)
	tm.copyMenu(true)

	mark := tm.mark()
	tm.send(filepath.Join(here, "big"))
	tm.write(keyEnter)
	tm.mustFrom(mark, "big to")

	mark = tm.mark()
	tm.write(there + "/")
	tm.mustFromRemote(mark, "zzmark")
	tm.quiet()

	mark = tm.mark()
	tm.write(keyEnter)
	tm.mustFromRemote(mark, "of 4.0 GiB")
	tm.write(keyCtrlC)
	tm.mustFrom(mark, "tm did not copy")
	tm.mustFrom(mark, "stopped")
	tm.mustFrom(mark, menuRow)

	// The other machine removes what had arrived once it sees the stream end.
	left := func() int {
		entries, err := os.ReadDir(there)
		a.E(err)

		return len(entries)
	}

	for deadline := time.Now().Add(waitTimeout); left() > 1 && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)
	}

	a.Eq(left(), 1)

	tm.write(keyEsc)
	tm.waitExit()
}

// A copy started from the menu open over a session leaves that session's
// screen as it was: what came of the copy goes above its prompt, and esc goes
// back to a shell that still answers.
func TestCopyFromMenuOverSession(t *testing.T) {
	a, b, addr := sharedPair(t)

	_, err := b.client().Connect(addr)
	b.E(err)

	here, there := b.shortDir(), a.shortDir()
	b.put(filepath.Join(here, "notes.txt"), "first")
	a.put(filepath.Join(there, "zzmark", "x"), "")

	b.spawn("loc")

	tm := b.attachRelay("loc")
	tm.run("BEFORE")
	tm.menu()
	tm.copyMenu(true)

	mark := tm.mark()
	tm.send(filepath.Join(here, "notes.txt"))
	tm.write(keyEnter)
	tm.mustFrom(mark, "notes.txt to")

	mark = tm.mark()
	tm.write(there + "/")
	tm.mustFromRemote(mark, "zzmark")
	tm.quiet()

	mark = tm.mark()
	tm.write(keyEnter)
	tm.mustFromRemote(mark, "tm copied")
	tm.mustFrom(mark, sessionHint) // the menu is back, over the session
	tm.quiet()

	a.Eq(a.read(filepath.Join(there, "notes.txt")), "first")

	// The notice is on the screen above the prompt, and the shell goes on.
	// Esc is the menu's only once it is known not to start a key's sequence:
	// the cursor going back to the prompt says the menu is gone.
	mark = tm.mark()
	tm.write(keyEsc)
	tm.mustFrom(mark, "\x1b8")
	tm.quiet()
	tm.run("AFTER")

	screen := tm.screen().visible()
	tm.Desc("%s", screen).True(strings.Contains(screen, "tm copied"))
	tm.Desc("%s", screen).True(strings.Index(screen, "BEFORE-42") < strings.Index(screen, "tm copied"))
	tm.Desc("%s", screen).True(strings.Index(screen, "tm copied") < strings.Index(screen, "AFTER-42"))

	tm.detach()
	tm.waitExit()
}
