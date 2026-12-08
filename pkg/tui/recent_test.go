package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/store"
)

const (
	cmdStatusLabel = "/status"
	cmdRenameLabel = "/rename-session"
)

// labels is the labels of items in the order rankItems gives.
func labels(items []pickerItem, order []int) []string {
	out := make([]string, len(order))
	for i, idx := range order {
		out[i] = items[idx].label
	}

	return out
}

func sess(name string, recent int) pickerItem {
	return pickerItem{label: name, text: name, recent: recent}
}

func cmd(label string, recent int) pickerItem {
	return pickerItem{label: label, isCmd: true, recent: recent}
}

// With nothing typed, the recently used sessions lead the sessions and the
// recently used commands the commands, most recent first; the rest keep their
// order, and the sessions stay above the commands.
func TestRankRecentFirstWithinGroups(t *testing.T) {
	g := got.T(t)

	items := []pickerItem{
		sess("api", 0), sess("web", 2), sess("db", 1),
		cmd("/new-session", 0), cmd("/help", 0), cmd(cmdStatusLabel, 1),
	}

	g.Eq(labels(items, rankItems(items, "")), []string{"db", "web", "api", cmdStatusLabel, "/new-session", "/help"})
}

// With a query typed, a recently used item it matches from the start of a word
// goes first; one it only matches letters scattered through stays where its
// match ranks it.
func TestRankRecentLiftedOnWordMatch(t *testing.T) {
	g := got.T(t)

	items := []pickerItem{sess("sandbox", 2), cmd("/help", 0), cmd("/share-namespace", 1), cmd(cmdStatusLabel, 0)}

	// h is in share, not at a word's start: /help keeps the lead.
	g.Eq(labels(items, rankItems(items, "h"))[0], "/help")

	// s starts both recent items, the session first; /status follows.
	g.Eq(labels(items, rankItems(items, "s")), []string{"sandbox", "/share-namespace", cmdStatusLabel})

	// A word in the middle counts: "na" starts namespace.
	g.Eq(labels(items, rankItems(items, "na"))[0], "/share-namespace")
}

func TestMatchesWord(t *testing.T) {
	g := got.T(t)

	g.True(matchesWord("/clear-history", "hi"))
	g.True(matchesWord("/help", "/h"))
	g.True(matchesWord("Web-Server", "se"))
	g.True(matchesWord("/share-namespace", "sn"))
	g.False(matchesWord("/share-namespace", "h"))
	g.False(matchesWord("/help", "x"))
}

// rows is the labels of the menu's rows, top first.
func rows(m Model) []string {
	items := m.pick.list.Items()
	out := make([]string, len(items))

	for i, it := range items {
		out[i] = it.(listAdapter).label
	}

	return out
}

// The menu opens with what was used last on top of each group, and the cursor
// on the session used last.
func TestModelListsRecentFirst(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)

	for _, id := range []string{"a", "b", "c"} {
		g.E(st.SaveSession(store.Session{ID: id, Name: id, Namespace: nsDefault}))
	}

	m := New(newAPI(st)).WithRecent([]string{sessionKey("c"), "command:" + cmdStatusLabel, sessionKey("b")}, nil)

	got := rows(m)
	g.Eq(got[:4], []string{"c", "b", "a", cmdStatusLabel})

	res := send(m, keyEnterMsg).Result()
	g.Eq(res.ID, "c")
}

// A session counts as used when it is attached — picked, or created — and a
// command when it is picked from the list; a command's shortcut doesn't count,
// nor does leaving with /exit.
func TestModelRemembersUses(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: "a", Name: "a", Namespace: nsDefault}))

	var used []string

	use := func(key string) { used = append(used, key) }

	dir := t.TempDir()
	m := New(newAPI(st)).WithOrigin(Origin{Cwd: dir}).WithDirHistory(nil).WithRecent(nil, use)

	m = typeStr(m, "rename-s")
	m = send(m, keyEnterMsg)

	g.Eq(used, []string{"command:" + cmdRenameLabel})

	// Back on the main menu, /rename-session now leads the commands.
	m = send(m, tea.KeyPressMsg{Code: tea.KeyEscape})
	g.Eq(rows(m)[1], cmdRenameLabel)

	// Ctrl-T opens /new-session without counting it; the directory picked
	// counts, and the session it makes once attached.
	send(send(send(m, ctrlKey('t')), keyEnterMsg), keyEnterMsg)
	g.Eq(used, []string{"command:" + cmdRenameLabel, dirKey(dir), sessionKey("id")})

	send(typeStr(New(newAPI(st)).WithRecent(nil, use), "/exit"), keyEnterMsg)
	g.Eq(used, []string{"command:" + cmdRenameLabel, dirKey(dir), sessionKey("id")})
}

// The menus a command opens order their rows the same way: the session
// choosers by the sessions used last, the namespace picker by the namespaces
// switched to last — and switching to one counts as using it.
func TestSubMenusListRecentFirst(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	seedNamespace(g, st, nsWork)

	for _, id := range []string{"a", "b"} {
		g.E(st.SaveSession(store.Session{ID: id, Name: id, Namespace: nsDefault}))
	}

	var used []string

	m := New(newAPI(st)).WithRecent([]string{sessionKey("b"), nsKey(nsWork)}, func(k string) { used = append(used, k) })

	m.showSessions(pickRenameSession)
	g.Eq(rows(m), []string{"b", "a"})

	m.showNamespaces(pickUseNamespace)
	g.Eq(rows(m)[0], nsWork)

	// Picking the default namespace switches to it, and it leads next time.
	m = typeStr(m, nsDefault)
	m = send(m, keyEnterMsg)

	g.Eq(used, []string{nsKey(nsDefault)})

	m.showNamespaces(pickUseNamespace)
	g.Eq(rows(m)[:2], []string{nsDefault, nsWork})
}

// The rows an Enter out of habit would regret are never remembered, so they
// never come first: leaving, stopping the server, rotating or no longer sharing
// a namespace's address, uninstalling the service.
func TestRegrettableRowsNotRemembered(t *testing.T) {
	g := got.T(t)

	for _, c := range palette {
		switch c.id {
		case cmdExit, cmdDetachSession, cmdStopServer:
			g.Eq(commandKey(c), "")
		default:
			g.Has(commandKey(c), c.label)
		}
	}

	keys := func(m Model) map[string]string {
		out := map[string]string{}
		for _, it := range m.pick.all {
			out[it.label] = it.key
		}

		return out
	}

	st := newStore(g, t)
	g.E(st.SaveNamespace(store.Namespace{ID: nsDefault, Name: nsDefault, Default: true, Shared: true}))

	m := New(newAPI(st))
	m.showShare()
	g.Eq(keys(m), map[string]string{
		"show the address of " + nsDefault: "share:show",
		"rotate the address":               "",
		"stop sharing " + nsDefault:        "",
	})

	m = m.WithService(&fakeService{})
	m.showService()
	g.Eq(keys(m), map[string]string{"status": "service:status", "install": "service:install", "uninstall": ""})
}
