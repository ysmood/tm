//go:build unix

package app_test

import (
	"strings"
	"testing"

	"github.com/ysmood/tm/pkg/proto"
)

// TestNamespaceSticks picks a namespace with /use-namespace in the real binary:
// it stays on screen after detaching from a session in it, rather than the
// menu falling back to the default namespace, and the next tm opens in it too.
func TestNamespaceSticks(t *testing.T) {
	e := setupTM(t)

	c := e.client()
	work, err := c.CreateNamespace("work")
	e.E(err)
	_, err = c.CreateSession(proto.CreateSession{ID: "wsess", NS: work.ID, Name: "wsess", Shell: testShell})
	e.E(err)

	inWork := func(tm *term) {
		tm.Helper()

		screen := tm.waitScreen(func(v *vt) bool {
			return strings.Contains(v.visible(), "namespace: work")
		}).visible()
		tm.Desc("the menu must be in work: %q", screen).Has(screen, "namespace: work")
	}

	tm := e.start()
	tm.must(menuRow)

	mark := tm.mark()
	tm.write(keyCtrlG)
	tm.mustFrom(mark, "all sessions")

	mark = tm.mark()
	tm.write("work" + keyEnter)
	tm.mustFrom(mark, "wsess") // work's session, now listed
	inWork(tm)

	tm.enter("wsess")
	tm.must(testPrompt)
	tm.menu()
	tm.detachToMenu()
	inWork(tm)

	tm.write(keyEsc)
	tm.waitExit()

	again := e.start()
	again.must(menuRow)
	inWork(again)

	again.write(keyEsc)
	again.waitExit()
}
