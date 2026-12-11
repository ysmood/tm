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

	// Narrow: the path goes in the row below, under the name, rather than
	// being cut.
	n := ansi.Strip(send(m, tea.WindowSizeMsg{Width: minBoxWidth, Height: 24}).View().Content)
	g.Has(n, "|   "+sessWeb+"          |\n|   ~/repos/web        |\n")

	for l := range strings.SplitSeq(n, "\n") {
		g.Eq(ansi.StringWidth(l), minBoxWidth)
	}
}

// A row too long for the list's width wraps: its lines start under its label,
// clear of the cursor's column, and of the hint's when it has one. A
// description is broken between words, a path where the line is full.
func TestPickerRowsWrap(t *testing.T) {
	g := got.T(t)

	view := func(it pickerItem, selected bool, w int) []string {
		g.Helper()

		lines := it.rowView(selected, w)
		for i, l := range lines {
			lines[i] = ansi.Strip(l)
			g.Lte(ansi.StringWidth(l), w)
		}

		return lines
	}

	path := pickerItem{label: "/srv/a/very/long/path/that/goes/on/and/on"}
	g.Eq(view(path, true, 24), []string{"> /srv/a/very/long/path/", "  that/goes/on/and/on"})
	g.Eq(view(path, false, 24), []string{"  /srv/a/very/long/path/", "  that/goes/on/and/on"})
	g.Eq(view(path, false, 60), []string{"  /srv/a/very/long/path/that/goes/on/and/on"})

	// The hint keeps its column, on the first line.
	cmd := pickerItem{label: "/exit", desc: "leave tm; sessions keep running", brief: true, hint: "Ctrl-D", isCmd: true}
	g.Eq(view(cmd, false, 30), []string{"  /exit  leave tm;      Ctrl-D", "  sessions keep running"})

	// In a box too narrow for that it follows the rest.
	g.Eq(view(cmd, false, 20), []string{"  /exit  leave tm;", "  sessions keep", "  running  Ctrl-D"})
}

// A list whose rows wrap still takes at most maxRows lines: it shows the rows
// that fit, down to the cursor's.
func TestPickerListBoundedWhenRowsWrap(t *testing.T) {
	g := got.T(t)

	p := newPicker()
	p.setWidth(12)

	items := make([]pickerItem, 8)
	for i := range items {
		items[i] = pickerItem{label: strconv.Itoa(i) + "-" + strings.Repeat("x", 15)} // two lines each
	}

	p.setItems(items)

	shown := func() []string {
		g.Helper()

		lines := strings.Split(ansi.Strip(p.listView()), "\n")
		g.Lte(len(lines), maxRows)

		var out []string

		for _, l := range lines {
			if !strings.HasPrefix(l, "  x") {
				out = append(out, l[:3])
			}
		}

		return out
	}

	g.Eq(shown(), []string{"> 0", "  1", "  2", "  3", "  4"})

	for range 5 {
		_, _ = p.update(tea.KeyPressMsg{Code: tea.KeyDown})
	}

	g.Eq(shown(), []string{"  1", "  2", "  3", "  4", "> 5"})

	// A row longer than the list by itself: its first lines.
	p.setItems([]pickerItem{{label: strings.Repeat("y", 200)}})
	g.Len(strings.Split(p.listView(), "\n"), maxRows)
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
