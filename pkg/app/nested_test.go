//go:build unix

package app_test

import (
	"strings"
	"testing"

	"github.com/ysmood/tm/pkg/config"
	"github.com/ysmood/tm/pkg/proto"
)

// mustScreen waits for want to be on the rendered screen, failing the test
// with what is there instead if it never is.
func (tm *term) mustScreen(want string) {
	tm.Helper()

	screen := tm.waitScreen(func(v *vt) bool { return strings.Contains(v.visible(), want) }).visible()
	tm.Desc("the screen must show %q: %q", want, screen).Has(screen, want)
}

// startInNS runs tm in namespace ns, as TM_NAMESPACE picks it.
func (e *tmEnv) startInNS(ns string) *term {
	e.Helper()

	return e.startIn("", []string{config.EnvNamespace + "=" + ns}, e.bin)
}

// enterRemote is enter for a session of a namespace that lives on another
// machine: its list and its attach both cross tailcat.
func (tm *term) enterRemote(name string) {
	tm.Helper()

	mark := tm.mark()
	tm.mustFromRemote(0, name)
	tm.write(name + keyEnter)
	tm.mustFromRemote(mark, enteredMsg)
	tm.mustFromRemote(mark, testPrompt)
	tm.quiet()
}

// useNamespace switches the open menu to the namespace called name, which the
// menu's header then shows as label — after an "@" for one on another machine.
func (tm *term) useNamespace(name, label string) {
	tm.Helper()

	mark := tm.mark()
	tm.write(keyCtrlG)
	tm.mustFrom(mark, "all sessions")

	mark = tm.mark()
	tm.write(name + keyEnter)
	tm.mustFrom(mark, "namespace: ")
	tm.mustScreen("namespace: " + label)
}

// mustBeIn checks the attached shell is session id's, by asking it.
func (tm *term) mustBeIn(id string) {
	tm.Helper()

	mark := tm.mark()
	tm.write("echo WHO=$" + config.EnvSession + keyEnter)
	tm.mustFromRemote(mark, "WHO="+id)
}

// leaveNested leaves the tm nested in the attached session's shell: Ctrl-\
// opens its menu over the session it shows, /detach-session drops to its
// top-level menu, and esc there leaves it for the shell it runs in.
func (tm *term) leaveNested(showing string) {
	tm.Helper()

	tm.menu()
	tm.mustScreen("session: " + showing)
	tm.detachToMenu()

	mark := tm.mark()
	tm.write(keyEsc)
	tm.mustFrom(mark, exitedMsg)
	tm.mustFrom(mark, testPrompt)
	tm.quiet()
}

// A terminal that came in through a shared namespace can't be switched outside
// it, so tm run in one of its sessions attaches such a session itself, nested
// like ssh. While a tm runs inside the session, Ctrl-\ is that tm's; once it
// leaves, the outer tm's again.
func TestNestOutsideSharedNamespace(t *testing.T) {
	a, b, addr := sharedPair(t)

	_, err := b.client().Connect(addr)
	b.E(err)

	c := a.client()
	work, err := c.CreateNamespace("work")
	a.E(err)
	_, err = c.CreateSession(proto.CreateSession{ID: "www", NS: work.ID, Name: "www", Shell: testShell})
	a.E(err)

	tm := b.startInNS(a.ns)
	tm.enterRemote("aaa")
	tm.mustBeIn("aaa")

	// Ctrl-\ in the menu of the tm run inside aaa closes that menu — it is
	// /detach-session there — instead of opening b's own over it.
	tm.innerTM()

	mark := tm.mark()
	tm.write(keyMenu)
	tm.mustFrom(mark, testPrompt)
	tm.quiet()
	tm.mustBeIn("aaa")

	// www is outside the shared namespace: picking it nests a tm in aaa.
	tm.innerTM()
	tm.useNamespace("work", "work")

	mark = tm.mark()
	tm.write("www" + keyEnter)
	tm.mustFromRemote(mark, enteredMsg)
	tm.mustFromRemote(mark, testPrompt)
	tm.quiet()
	tm.mustBeIn("www")

	// Ctrl-\ is the nested tm's: its menu opens over www. Leaving it puts the
	// terminal back in aaa's shell.
	tm.leaveNested("www")
	tm.mustBeIn("aaa")

	// With nothing running inside aaa, Ctrl-\ is b's own again.
	tm.menu()
	tm.mustScreen("session: aaa")
	tm.detachFromMenu()
	tm.waitExit()
}

// Nesting chains across machines: x uses y's shared namespace, and from a
// session there reaches z's, which y connected. tm run in z's session drives
// the relay nested on y, as it would a local one, and each Ctrl-\ goes to the
// innermost tm.
func TestNestAcrossMachines(t *testing.T) {
	z := setupTM(t)
	opt := z.withRelay(t)

	y := z.otherHome()
	y.useRelay(opt)

	x := z.otherHome()
	x.useRelay(opt)

	// Every home here is on one machine, so their default namespaces share its
	// name: z's gets its own, for y's menu to pick it by.
	zc := z.client()
	z.E(zc.RenameNamespace(z.ns, "zeta"))
	z.spawn("zz1", "zz2")

	addr, err := zc.ShareNamespace(z.ns)
	z.E(err)
	_, err = y.client().Connect(addr)
	y.E(err)

	y.spawn("yyy")

	addr, err = y.client().ShareNamespace(y.ns)
	y.E(err)
	_, err = x.client().Connect(addr)
	x.E(err)

	tm := x.startInNS(y.ns)
	tm.enterRemote("yyy")
	tm.mustBeIn("yyy")

	// z's namespace is outside the one x came in through: tm in yyy nests.
	tm.innerTM()
	tm.useNamespace("zeta", "@ zeta")
	tm.mustScreen("zz1")

	mark := tm.mark()
	tm.write("zz1" + keyEnter)
	tm.mustFromRemote(mark, enteredMsg)
	tm.mustFromRemote(mark, testPrompt)
	tm.quiet()
	tm.mustBeIn("zz1")

	// tm in zz1 runs on z. Its menu takes Ctrl-\ through both relays.
	tm.innerTM()

	mark = tm.mark()
	tm.write(keyMenu)
	tm.mustFrom(mark, testPrompt)
	tm.quiet()
	tm.mustBeIn("zz1")

	// zz2 is in the namespace y came in through, so picking it switches the
	// relay nested on y, rather than nesting again.
	tm.innerTM()

	mark = tm.mark()
	tm.write("zz2" + keyEnter)
	tm.mustFromRemote(mark, switchedMsg)
	tm.mustFromRemote(mark, testPrompt)
	tm.quiet()
	tm.mustBeIn("zz2")

	// Back out one tm at a time: the one nested on y, then x's own.
	tm.leaveNested("zz2")
	tm.mustBeIn("yyy")

	tm.menu()
	tm.mustScreen("session: yyy")
	tm.detachFromMenu()
	tm.waitExit()
}

// After tm run inside a session switched the relay to another, the menu opens
// over the session the terminal is now on, and esc resumes that one.
func TestMenuAfterSwitchIsOverTarget(t *testing.T) {
	e := setupTM(t)
	e.spawn("aaa", "bbb")

	tm := e.attachRelay("aaa")
	tm.innerTM()
	tm.switchTo("bbb")
	tm.must(testPrompt)
	tm.quiet()

	tm.menu()
	tm.mustScreen("session: bbb")
	tm.resume()
	tm.mustBeIn("bbb")

	tm.detach()
	tm.waitExit()
}
