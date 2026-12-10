//go:build unix

package app_test

import (
	"strings"
	"testing"

	"github.com/ysmood/tm/pkg/config"
)

// connect has b connect to the namespace a shares at addr, and waits for the
// namespace's tunnel to come up.
func connect(a, b *tmEnv, addr string) {
	b.Helper()

	c := b.client()

	_, err := c.Connect(addr)
	b.E(err)

	b.True(gone(func() bool {
		_, err := c.Sessions(a.ns)

		return err == nil
	}))
}

// /history on a session of another machine opens at once on the recent end of
// a long history, at its bottom, and has the whole of it as the pager's next
// file.
func TestRemoteHistoryOpensOnTheRecentEnd(t *testing.T) {
	a, b, addr := sharedPair(t)
	connect(a, b, addr)

	// Far more history than is fetched first.
	sess := a.attachRelay("aaa")
	sess.write("echo FIRST-$((1+1)); seq 1 90000; echo LAST-$((2+2))" + keyEnter)
	sess.must("LAST-4")
	sess.detach()
	sess.waitExit()

	b.env = append(b.env, "TERM=xterm-256color", config.EnvNamespace+"="+a.ns)

	tm := b.start()
	tm.must(renameRow)

	chooser := tm.mark()
	tm.write("/hi" + keyEnter)
	tm.mustFrom(chooser, "aaa")

	pager := tm.mark()
	tm.write(keyEnter)
	tm.mustFrom(pager, "recent history - :n for all of it")

	recent := tm.since(pager)
	b.Has(recent, "LAST-4")
	b.Desc("the recent end must not hold the start of the history").False(strings.Contains(recent, "FIRST-2"))

	whole := tm.mark()
	tm.write(":n")
	tm.mustFrom(whole, "all history")
	b.Has(tm.since(whole), "FIRST-2")

	menu := tm.mark()
	tm.write("q")
	tm.mustFrom(menu, renameRow)
	tm.write(keyEsc)
	tm.waitExit()
}
