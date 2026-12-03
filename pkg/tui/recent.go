package tui

import "slices"

// What each menu row is, among the rows used recently, which lead every list
// (see rankItems): a session is used when attached or picked, a namespace
// when switched to or picked, a command or an action when picked from its
// list. A command's shortcut doesn't count, as in VS Code.
func sessionKey(id string) string { return "session:" + id }

func nsKey(id string) string { return "namespace:" + id }

// commandKey is "" for the commands never remembered: those that leave
// (/exit, /detach-session) or stop the server — the next menu would open with
// the cursor on them, an Enter away. The share and service rows that can't be
// undone (rotating, stopping sharing, uninstalling) have no key for the same
// reason.
func commandKey(c paletteCmd) string {
	switch c.id {
	case cmdExit, cmdDetachSession, cmdStopServer:
		return ""
	default:
		return "command:" + c.label
	}
}

// WithRecent gives the menu the keys of the rows used lately, most recent
// first, and what remembers a new use.
func (m Model) WithRecent(list []string, use func(key string)) Model {
	m.pick.recent, m.useRecent = list, use
	m.showMenu() // rebuild the list in that order

	return m
}

// use notes that the row with key was used now ("" for one never remembered).
func (m *Model) use(key string) {
	if key == "" || (len(m.pick.recent) > 0 && m.pick.recent[0] == key) {
		return
	}

	rest := slices.DeleteFunc(slices.Clone(m.pick.recent), func(k string) bool { return k == key })
	m.pick.recent = append([]string{key}, rest...)

	if m.useRecent != nil {
		m.useRecent(key)
	}
}
