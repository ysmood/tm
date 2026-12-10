package attach

import "strconv"

// Status notices are the one-line messages tm prints on the terminal when it
// changes what the terminal is showing: switching to a session, a session's
// shell exiting, detaching back to the menu, or leaving for the launching shell.
// The session name is
// drawn in the tm accent color (azure #00e6cb, matching the menu's prompt) and
// the surrounding text in grey, so the name stands out at a glance.
const (
	noticeGrey   = "\x1b[38;5;245m"       // grey framing text
	noticeAccent = "\x1b[38;2;0;230;203m" // azure #00e6cb, the tm accent
	noticeReset  = "\x1b[0m"
)

// notice renders a status line: before and after in grey, with name (if any) in
// the accent color between them. It ends with CRLF so it prints on its own line
// whether the terminal is in raw or cooked mode.
func notice(before, name, after string) []byte {
	return []byte(noticeLine(before, name, after) + "\r\n")
}

// noticeLine is notice without the trailing CRLF, for callers that own the line
// break themselves (the menu prints through Bubble Tea, which adds it).
func noticeLine(before, name, after string) string {
	if name == "" {
		return noticeGrey + before + after + noticeReset
	}

	return noticeGrey + before + noticeAccent + name + noticeGrey + after + noticeReset
}

// EnteredNotice is shown when the terminal attaches to session name from the
// top-level menu (a fresh attach, as opposed to switching between sessions). It
// names the key that opens the menu over the session, since the session's
// screen gives no other hint of how to get back to tm.
func EnteredNotice(name string) []byte {
	return notice("[tm entered session ", name, ", press Ctrl+\\ to open the menu]")
}

// SwitchedNotice is shown after the terminal switches to session name.
func SwitchedNotice(name string) []byte { return notice("[tm switched to session ", name, "]") }

// exitedSessionNotice is shown when session name's shell exits. Unexported: the
// relay's own teardown is the only thing that reports it (see rawTerminal).
func exitedSessionNotice(name string) []byte { return notice("[tm exited session ", name, "]") }

// ExitedNotice is shown when tm leaves for the launching shell (the /exit
// command, or esc/Ctrl-C at the top level). It says how many sessions are left
// running — leaving tm stops none of them — on this machine, and when there
// are any in the connected namespaces of other machines, there: "1 local, 2
// remote sessions still running". The counts are in the accent color, the way
// the other notices pick out a session's name.
func ExitedNotice(local, remote int) []byte {
	noun := " sessions still running]"
	if local+remote == 1 {
		noun = " session still running]"
	}

	switch {
	case remote > 0:
		return []byte(noticeGrey + "[tm exited, " +
			noticeAccent + strconv.Itoa(local) + noticeGrey + " local, " +
			noticeAccent + strconv.Itoa(remote) + noticeGrey + " remote" + noun + noticeReset + "\r\n")
	case local == 0:
		return notice("[tm exited, no sessions running]", "", "")
	default:
		return notice("[tm exited, ", strconv.Itoa(local), noun)
	}
}

// DetachedSessionNotice is shown when tm detaches from session name and drops
// back to the top-level menu (rather than leaving tm), with the session still
// running in the background.
func DetachedSessionNotice(name string) []byte { return notice("[tm detached session ", name, "]") }

// RenamedSessionNotice is shown after /rename-session renames old to name. It
// names both sides of the change, since neither alone identifies what happened.
// Unlike the others it is a string, not bytes: the menu is still on screen when a
// rename lands, so it is printed through Bubble Tea (which appends the line break
// and keeps the line above the picker) rather than written to the terminal.
func RenamedSessionNotice(old, name string) string {
	return noticeLine("[tm renamed session ", old+" -> "+name, "]")
}

// KilledSessionNotice is shown after /kill-session ends session name. Like
// RenamedSessionNotice it is a string: the menu is still on screen when the kill
// lands, so it is printed through Bubble Tea rather than written to the terminal.
func KilledSessionNotice(name string) string {
	return noticeLine("[tm killed session ", name, "]")
}

// ClearedHistoryNotice is shown after /clear-history wipes session name's
// recorded scrollback (its log file). Like
// RenamedSessionNotice it is a string: the menu is still on screen when the
// clear lands, so it is printed through Bubble Tea rather than written to the
// terminal.
func ClearedHistoryNotice(name string) string {
	return noticeLine("[tm cleared history of session ", name, "]")
}

// KilledCurrentSessionNotice is KilledSessionNotice for when /kill-session ends
// the session the menu was opened over: the menu has already quit (the relay is
// torn down around the kill), so the notice is written straight to the terminal
// like the attach/detach notices, before the top-level menu redraws.
func KilledCurrentSessionNotice(name string) []byte {
	return notice("[tm killed session ", name, "]")
}

// CopiedNotice is shown after /copy copied name: detail says where to and how
// much. Like RenamedSessionNotice it is a string: the caller owns the line it
// goes on, which showed the copy's progress until then.
func CopiedNotice(name, detail string) string {
	return noticeLine("[tm copied ", name, " "+detail+"]")
}

// CopyFailedNotice is shown when /copy could not copy name, with why.
func CopyFailedNotice(name, reason string) string {
	return noticeLine("[tm did not copy ", name, ": "+reason+"]")
}

// CopyingNotice is the line a /copy under way shows: how far it is with name.
func CopyingNotice(name, progress string) string {
	return noticeLine("[tm copying ", name, " "+progress+"]")
}

// ReconnectingNotice is shown when the relay lost its stream — the server
// crashed — and is reconnecting to the same session.
func ReconnectingNotice() []byte { return notice("[tm reconnecting...]", "", "") }

// ServerStoppedNotice is shown when tm leaves because its server was stopped on
// purpose (`tm server --stop`).
func ServerStoppedNotice() []byte { return notice("[tm server stopped]", "", "") }

// UpgradedNotice is shown when /self-upgrade installed release version and tm
// starts again from it.
func UpgradedNotice(version string) []byte { return notice("[tm upgraded to ", version, "]") }

// NamespaceGoneNotice is shown when the namespace of the session the relay is on
// went away under it: a remote namespace whose address was rotated or
// unshared, or whose server stopped.
func NamespaceGoneNotice(reason string) []byte {
	return notice("[tm left the namespace: ", reason, "]")
}
