package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/attach"
	"github.com/ysmood/tm/pkg/store"
)

// A line with colors in it is wrapped into rows that are each drawn as they
// were in the line: a row starts in the color the one before ended in, and
// leaves none on for what is written after it.
func TestWrapLine(t *testing.T) {
	g := got.T(t)

	red := lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	on, _, _ := strings.Cut(red.Render("x"), "x")

	rows := WrapLine("ab"+red.Render("cdefgh")+"ij", 4)
	g.Eq(rows, []string{"ab" + on + "cd" + ansi.ResetStyle, on + "efgh" + ansi.ResetStyle, "ij"})

	g.Eq(WrapLine("fits", 4), []string{"fits"})
	g.Eq(WrapLine("", 4), []string{""})

	// A notice's colors, which each sequence sets afresh.
	notice := attach.KilledSessionNotice(strings.Repeat("n", 30))
	rows = WrapLine(notice, 20)
	g.Len(rows, 3)

	var plain strings.Builder

	for _, r := range rows {
		g.Lte(ansi.StringWidth(r), 20)
		g.True(strings.HasPrefix(r, "\x1b["))
		g.True(strings.HasSuffix(r, "m")) // a reset: its own, or the line's
		plain.WriteString(ansi.Strip(r))
	}

	g.Eq(plain.String(), ansi.Strip(notice))
}

// A notice longer than the terminal is wide is left in the scrollback whole,
// on as many rows as it takes, each of them recorded: the rows are counted
// when they are moved above a session's prompt.
func TestModelNoticeWraps(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	name := strings.Repeat("doomed-", 8) + "session"
	g.E(st.SaveSession(store.Session{ID: "k1", Name: name, Namespace: nsDefault}))

	m := send(New(newAPI(st).withKill(st.DeleteSession)), tea.WindowSizeMsg{Width: 40, Height: 24})
	m = send(typeStr(m, "ks"), keyEnterMsg)

	next, cmd := m.Update(keyEnterMsg)
	m = next.(Model)

	rows := m.Notices()
	g.Len(rows, 3)
	g.Has(printedLine(cmd), strings.Join(rows, "\n"))

	var plain strings.Builder

	for _, r := range rows {
		g.Lte(ansi.StringWidth(r), 39)
		plain.WriteString(ansi.Strip(r))
	}

	g.Eq(plain.String(), ansi.Strip(attach.KilledSessionNotice(name)))
}

// A line of a box longer than the box is wide goes on in the rows below,
// inside the border.
func TestBoxWrapsLongLines(t *testing.T) {
	g := got.T(t)

	m := send(New(newAPI(newStore(g, t))), tea.WindowSizeMsg{Width: minBoxWidth, Height: 24})
	w := minBoxWidth - boxChrome

	lines := strings.Split(ansi.Strip(m.box("t", []string{strings.Repeat("a", w) + strings.Repeat("b", 3)})), "\n")
	g.Eq(lines[1:3], []string{
		"| " + strings.Repeat("a", w) + " |",
		"| bbb" + strings.Repeat(" ", w-3) + " |",
	})
}
