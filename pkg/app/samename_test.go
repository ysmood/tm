//go:build unix

package app_test

import (
	"strings"
	"testing"

	"github.com/ysmood/tm/pkg/proto"
)

// TestSameNameSessions drives the real binary: two sessions of a namespace that
// share a name are each listed with the start of their id, typing that picks the
// one it names, and the notices name it the same way. Once one is gone, the
// other reads by its name alone again.
func TestSameNameSessions(t *testing.T) {
	e := setupTM(t)

	c := e.client()
	for _, id := range []string{"dup-a", "dup-b"} {
		_, err := c.CreateSession(proto.CreateSession{ID: id, NS: e.ns, Name: "dup", Shell: testShell})
		e.E(err)
	}

	tm := e.start()
	tm.must("dup (dup-a)")
	tm.must("dup (dup-b)")

	mark := tm.mark()
	tm.write("dup-b" + keyEnter)
	tm.mustFrom(mark, enteredMsg)

	entered := enteredMsg + " dup (dup-b),"
	screen := tm.waitScreen(func(v *vt) bool { return strings.Contains(v.visible(), entered) })
	tm.Desc("the session typed must be the one attached:\n%s", screen.visible()).
		Has(screen.visible(), entered)

	// Kill the other one from the menu opened over this session.
	tm.menu()
	tm.send("ks" + keyEnter) // fuzzy-filter to /kill-session and select it
	tm.must("dup (dup-a)")

	mark = tm.mark()
	tm.write("dup-a" + keyEnter)
	tm.mustFrom(mark, killedMsg)

	killed := killedMsg + " dup (dup-a)]"
	screen = tm.waitScreen(func(v *vt) bool { return strings.Contains(v.visible(), killed) })
	tm.Desc("the notice must name the killed session by its id:\n%s", screen.visible()).
		Has(screen.visible(), killed)

	// With its twin gone, the session left is plain "dup" again, header included.
	header := sessionHint + " dup ·"
	screen = tm.waitScreen(func(v *vt) bool { return strings.Contains(v.visible(), header) })
	tm.Desc("the header must drop the id once the name is unique:\n%s", screen.visible()).
		Has(screen.visible(), header)
}
