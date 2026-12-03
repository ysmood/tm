package attach

import (
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/ysmood/got"
)

// The exit notice counts the sessions left running, in the right number —
// apart, when other machines' connected namespaces have some.
func TestExitedNotice(t *testing.T) {
	g := got.T(t)

	for n, want := range map[[2]int]string{
		{0, 0}: "[tm exited, no sessions running]\r\n",
		{1, 0}: "[tm exited, 1 session still running]\r\n",
		{3, 0}: "[tm exited, 3 sessions still running]\r\n",
		{1, 2}: "[tm exited, 1 local, 2 remote sessions still running]\r\n",
		{0, 1}: "[tm exited, 0 local, 1 remote session still running]\r\n",
	} {
		g.Eq(ansi.Strip(string(ExitedNotice(n[0], n[1]))), want)
	}
}

// Entering a session says how to open the menu over it.
func TestEnteredNotice(t *testing.T) {
	g := got.T(t)

	g.Eq(ansi.Strip(string(EnteredNotice("ysmood/tm"))),
		"[tm entered session ysmood/tm, press Ctrl+\\ to open the menu]\r\n")
}
