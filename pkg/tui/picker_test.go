package tui

import (
	"strconv"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/store"
)

// sized builds a model with a window size so the bubbles list paginates and
// renders against a real viewport (the unit tests otherwise never call View).
func sized(g got.G, t *testing.T) Model {
	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: "s1", Name: sessWeb, Namespace: nsDefault}))
	g.E(st.SaveSession(store.Session{ID: "s2", Name: sessAPI, Namespace: nsDefault}))

	m := New(newAPI(st))

	return send(m, tea.WindowSizeMsg{Width: 80, Height: 24})
}

// The main menu renders commands and sessions, and narrows as the user types.
func TestPickerTypeToFilter(t *testing.T) {
	g := got.T(t)
	m := sized(g, t)

	v := m.View().Content
	g.Has(v, "/new-session")
	g.Has(v, sessWeb)
	// Sessions are listed ahead of the commands.
	g.True(strings.Index(v, sessWeb) < strings.Index(v, "/new-session"))

	// Typing filters live: the matching session stays, unrelated commands drop.
	typed := typeStr(m, "web")
	g.Eq(typed.pick.input.Value(), "web") // query captured by the textarea
	filtered := typed.View().Content
	g.Has(filtered, sessWeb)
	g.True(!strings.Contains(filtered, "/use-namespace"))

	// A query that matches nothing shows the empty state.
	g.Has(typeStr(m, "zzzz").View().Content, "No matches")
}

// The kill chooser is the same picker, so it filters by typing too.
func TestPickerKillChooserFilters(t *testing.T) {
	g := got.T(t)
	m := sized(g, t)

	m = typeStr(m, "kill")
	m = send(m, keyEnterMsg) // /kill-session -> the session chooser
	g.Eq(m.pickFor, pickKillSession)
	g.Has(m.View().Content, sessAPI)

	m = typeStr(m, "zzzz")
	g.True(!strings.Contains(m.View().Content, sessAPI))
}

// ctrl+n / ctrl+p move the cursor like the arrow and ctrl+j / ctrl+k keys.
func TestPickerEmacsNavKeys(t *testing.T) {
	g := got.T(t)
	m := sized(g, t)

	ctrl := func(r rune) tea.KeyPressMsg {
		return tea.KeyPressMsg{Code: r, Mod: tea.ModCtrl}
	}

	// From the top, ctrl+n moves down one row; ctrl+p moves back up.
	g.Eq(m.pick.list.Index(), 0)
	m = send(m, ctrl('n'))
	g.Eq(m.pick.list.Index(), 1)
	m = send(m, ctrl('p'))
	g.Eq(m.pick.list.Index(), 0)
}

// Session rows show the session's directory after its name, the home directory
// abbreviated to "~" — whether it comes as the home path or, as a shell's live
// directory does, with the home's symlinks resolved — the directories lined up
// in a column whatever the name's length. A path too long for the row is cut
// from the left, keeping its most specific end.
func TestPickerSessionDir(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)

	dirs := map[string]string{
		sessWeb: "/home/u/repos/web", sessAPI: "/srv/api", "root": "/home/u", "linked": "/data/u/notes",
	}
	for name, cwd := range dirs {
		g.E(st.SaveSession(store.Session{ID: name, Name: name, Namespace: nsDefault, Cwd: cwd}))
	}

	m := New(newAPI(st))
	m.home, m.realHome = "/home/u", "/data/u"
	m.showMenu()

	row := func(m Model, name string) string {
		return strings.TrimRight(ansi.Strip(rowOf(g, m.View().Content, name)), " |")
	}

	// The column starts two cells past the longest name, "webserver".
	at := func(r, s string) int {
		before, _, _ := strings.Cut(r, s)

		return ansi.StringWidth(before)
	}
	col := func(m Model, name, dir string) {
		g.Helper()

		r := row(m, name)
		g.Has(r, name+strings.Repeat(" ", len(sessWeb)-len(name)+2)+dir)
		g.Eq(at(r, dir), at(row(m, sessWeb), "~/repos/web"))
	}

	v := send(m, tea.WindowSizeMsg{Width: 80, Height: 24})
	col(v, sessWeb, "~/repos/web")
	col(v, sessAPI, "/srv/api")
	col(v, "root", "~")
	col(v, "linked", "~/notes")

	// The cursor's row keeps the column.
	col(send(v, tea.KeyPressMsg{Code: tea.KeyDown}), "linked", "~/notes")

	// The session choosers show it too.
	k := send(typeStr(v, "kill"), keyEnterMsg)
	col(k, sessAPI, "/srv/api")

	// Narrow: the path is cut from the left to the room the row has left.
	n := send(m, tea.WindowSizeMsg{Width: minBoxWidth, Height: 24})
	web := row(n, sessWeb)
	g.Has(web, sessWeb+"  ...")
	g.Has(web, "/web")
	g.True(!strings.Contains(web, "~/repos/web"))
	g.Lte(ansi.StringWidth(web), minBoxWidth)
}

// Ctrl-H and Ctrl-L move the cursor to the top and the bottom of the page of
// rows shown; pressed again there, to the top of the page before or the
// bottom of the page after.
func TestPickerPageKeys(t *testing.T) {
	g := got.T(t)

	p := newPicker()

	items := make([]pickerItem, 25)
	for i := range items {
		items[i] = pickerItem{label: strconv.Itoa(i)}
	}

	p.setItems(items)
	g.Eq(p.list.Paginator.PerPage, maxRows)

	press := func(code rune, want int) {
		g.Helper()

		_, _ = p.update(ctrlKey(code))
		g.Eq(p.list.Index(), want)
	}

	press('l', 9)  // the bottom of the first page
	press('l', 19) // the bottom of the next
	press('l', 24) // the last page holds fewer
	press('l', 24) // nothing after it
	press('h', 20) // the top of this page
	press('h', 10) // the top of the page before
	press('h', 0)
	press('h', 0) // nothing before it

	// Page Down and Page Up do the same.
	key := func(code rune, want int) {
		g.Helper()

		_, _ = p.update(tea.KeyPressMsg{Code: code})
		g.Eq(p.list.Index(), want)
	}

	key(tea.KeyPgDown, 9)
	key(tea.KeyPgDown, 19)
	key(tea.KeyPgUp, 10)
	key(tea.KeyPgUp, 0)

	// Typed text is left alone.
	g.Eq(p.input.Value(), "")
}
