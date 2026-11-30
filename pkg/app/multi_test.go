//go:build unix

package app_test

import "testing"

// Two terminals attached to one session drive the same shell: what either
// types, both see, and one leaving doesn't disturb the other.
func TestTwoTerminalsOneSession(t *testing.T) {
	e := setupTM(t)
	e.spawn("aaa")

	a := e.attachRelay("aaa")
	b := e.attachRelay("aaa")

	a.run("from-a")
	b.must("from-a-42")

	b.run("from-b")
	a.must("from-b-42")

	a.detach()
	a.waitExit()

	b.run("still-here")

	b.detach()
	b.waitExit()
}
