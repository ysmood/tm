package tui

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/sahilm/fuzzy"
	"github.com/ysmood/tm/pkg/client"
)

// A new session is made in two steps: /new-session (Ctrl-T) first asks where
// it starts — a picker of directories, the one the user is in already on top,
// so Enter takes it — then what it is called, the name proposed from that
// directory and selected whole, so Enter takes it too, typing replaces it, and
// the arrows keep it to edit. Esc on the name goes back to the directory.

// dirPayload is the data attached to a row of the directory picker.
type dirPayload struct{ path string }

// dirKey names a directory among the rows used recently (see recentKey), so
// the directories new sessions started in lead the picker next time.
func dirKey(path string) string { return "dir:" + path }

// maxDirRows caps how many rows the directory picker takes from a source that
// can be long — a folder's entries, zoxide's database — so a huge one stays
// quick to filter.
const maxDirRows = 500

// zoxideDirs is the directories zoxide knows, most used first, or none when
// zoxide isn't installed.
func zoxideDirs() []string {
	if _, err := exec.LookPath("zoxide"); err != nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	out, err := exec.CommandContext(ctx, "zoxide", "query", "--list").Output()
	if err != nil {
		return nil
	}

	lines := strings.Split(strings.TrimSpace(string(out)), "\n")

	return lines[:min(len(lines), maxDirRows)]
}

// WithDirHistory replaces where the directory picker learns the directories
// the user goes to often, zoxide's database by default.
func (m Model) WithDirHistory(dirs func() []string) Model {
	m.dirHistory = dirs

	return m
}

// targetIsLocal reports whether a new session would start on this machine,
// where the directory picker can look at the file system and what the user
// visited; a remote namespace's sessions start on another one.
func (m *Model) targetIsLocal() bool {
	ns, ok := m.nsByID(m.targetNamespace())

	return !ok || !ns.IsRemote()
}

// defaultDir is where a new session starts unless another directory is
// picked: where the shell of the session this menu is open over is working
// now, like tmux's new-window -c "#{pane_current_path}", or else where tm was
// started. from says which, for the row's description.
func (m *Model) defaultDir() (dir, from string) {
	if m.curSessionID != "" && m.curSessionNS == m.targetNamespace() {
		sessions, _ := m.api.Sessions(m.curSessionNS)
		for _, s := range sessions {
			if s.ID == m.curSessionID && s.Cwd != "" {
				return s.Cwd, "current session"
			}
		}
	}

	if m.origin.Cwd == "" {
		dir, _ := os.Getwd()

		return dir, "where tm started"
	}

	return m.origin.Cwd, "where tm started"
}

// showNewSessionDir opens the first step of /new-session: the directory
// picker.
func (m *Model) showNewSessionDir() {
	m.mode = modePick
	m.pickFor = pickNewSessionDir
	m.tabbing = false
	m.pick.setItems(m.dirItems())
	m.pick.input.Prompt = "New session in: "
	m.pick.setSource(m.dirRows)
}

// dirItems is what the directory picker lists before anything is typed: the
// default directory pinned on top, where tm was started, the directories the
// target namespace's sessions are in, and — for a session on this machine —
// the directories sessions were started in lately and zoxide's.
func (m *Model) dirItems() []pickerItem {
	l := dirList{m: m, at: map[string]int{}}

	def, from := m.defaultDir()
	l.add(def, from)

	if len(l.items) > 0 {
		l.items[0].pinned = true
	}

	local := m.targetIsLocal()
	if local {
		l.add(m.origin.Cwd, "where tm started")
	}

	sessions, _ := m.api.Sessions(m.targetNamespace())
	names := client.SessionNames(sessions)

	for _, s := range sessions {
		l.add(s.Cwd, sessionDesc+names[s.ID])
	}

	if local {
		for _, key := range m.pick.recent {
			if path, ok := strings.CutPrefix(key, dirKey("")); ok && isDir(path) {
				l.add(path, "recent")
			}
		}

		if m.dirHistory != nil {
			for _, path := range m.dirHistory() {
				if isDir(path) {
					l.add(path, "zoxide")
				}
			}
		}
	}

	alignDescs(l.items)

	return l.items
}

// sessionDesc leads the description of a directory sessions are in, before
// their names.
const sessionDesc = "session: "

// dirList gathers the directory picker's rows, each directory once.
type dirList struct {
	m     *Model
	items []pickerItem
	at    map[string]int
}

// add lists path, desc saying why, unless it is listed already: then a
// directory several sessions are in names them all.
func (l *dirList) add(path, desc string) {
	if path == "" {
		return
	}

	i, ok := l.at[path]
	if !ok {
		l.at[path] = len(l.items)
		l.items = append(l.items, l.m.dirRow(path, desc))

		return
	}

	prev, isSess := strings.CutPrefix(l.items[i].desc, sessionDesc)
	if name, ok := strings.CutPrefix(desc, sessionDesc); ok && isSess {
		l.items[i].desc = sessionDesc + prev + ", " + name
	}
}

// dirRow is the picker row for directory path, desc saying why it is listed.
// Only a directory on this machine is remembered among those used lately: the
// picker lists those only for a session started here.
func (m *Model) dirRow(path, desc string) pickerItem {
	it := pickerItem{label: m.shortPath(path), desc: desc, brief: true, payload: dirPayload{path: path}}
	if m.targetIsLocal() {
		it.key = dirKey(path)
	}

	return it
}

// isPathQuery reports whether the picker's query is a path to browse — it
// starts with "/" or "~" — rather than letters to fuzzy-match the listed
// directories with, as any list is.
func isPathQuery(q string) bool {
	return strings.HasPrefix(q, "/") || strings.HasPrefix(q, "~")
}

// dirRows lists, for a query that is a path (see isPathQuery), the directory
// it names, when there is one, and the subdirectories of its parent its last
// element matches (see subdirs) — what a shell would complete it to. "~" is
// the home directory. A session on another machine can't be looked up here,
// so the path is offered as typed. Any other query is left to the picker.
func (m *Model) dirRows(q string, _ []pickerItem) ([]pickerItem, bool) {
	if !isPathQuery(q) {
		return nil, false
	}

	if !m.targetIsLocal() {
		if !strings.HasPrefix(q, "/") {
			return nil, true
		}

		return []pickerItem{m.dirRow(q, "")}, true
	}

	return m.browse(q), true
}

// browse is dirRows on this machine's file system.
func (m *Model) browse(q string) []pickerItem {
	full := m.expandPath(q)

	// Split as typed, before the path is cleaned: "dir/." asks for dir's
	// hidden directories, not for dir.
	head, last := "", q
	if i := strings.LastIndex(q, "/"); i >= 0 {
		head, last = q[:i+1], q[i+1:]
	}

	dir, prefix := m.expandPath(head), last
	if last == "" || q == "~" {
		dir, prefix = full, ""
	}

	var items []pickerItem
	if last != "." && isDir(full) {
		items = append(items, m.dirRow(full, ""))
	}

	for _, name := range subdirs(dir, full, prefix) {
		items = append(items, m.dirRow(filepath.Join(dir, name), ""))
	}

	return items
}

// subdirs is the names of dir's subdirectories that prefix, the last element
// typed, matches, best first, leaving out full, the typed directory itself.
// prefix is fuzzy-matched: "inf" finds carbon-infra. Hidden ones are left out unless
// it starts with a ".".
func subdirs(dir, full, prefix string) []string {
	var names []string

	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") && !strings.HasPrefix(prefix, ".") {
			continue
		}

		path := filepath.Join(dir, name)
		if path != full && (e.IsDir() || e.Type()&os.ModeSymlink != 0 && isDir(path)) {
			names = append(names, name)
		}
	}

	if prefix != "" {
		found := fuzzy.Find(prefix, names)

		names = make([]string, len(found))
		for i, f := range found {
			names[i] = f.Str
		}
	}

	return names[:min(len(names), maxDirRows)]
}

// expandPath turns a typed path into an absolute one: "~" is the home
// directory, and a relative path — "" too — starts from the default directory.
func (m *Model) expandPath(q string) string {
	switch {
	case q == "~":
		return m.home
	case strings.HasPrefix(q, "~/"):
		return filepath.Join(m.home, q[2:])
	case filepath.IsAbs(q):
		return filepath.Clean(q)
	}

	def, _ := m.defaultDir()

	return filepath.Join(def, q)
}

// shortPath is path with the home directory shown as "~", as the session
// lists show directories.
func (m *Model) shortPath(path string) string {
	for _, home := range []string{m.home, m.realHome} {
		if home == "" {
			continue
		}

		if path == home {
			return "~"
		}

		if rest, ok := strings.CutPrefix(path, home+string(filepath.Separator)); ok {
			return filepath.Join("~", rest)
		}
	}

	return path
}

func isDir(path string) bool {
	info, err := os.Stat(path)

	return err == nil && info.IsDir()
}

// dirPickKey handles the keys the directory picker has of its own: Tab,
// Ctrl-N and Ctrl-P fill a directory into the query, as zsh's completion does
// (see completeDir), and "/" confirms one filled in. It reports whether the
// key is used up; any other key goes on to the picker, and leaves what was
// filled in as typed text.
func (m *Model) dirPickKey(msg tea.KeyPressMsg) bool {
	switch msg.String() {
	case keyTab:
		m.completeDir()

		return true
	case keyCtrlN, keyCtrlJ, keyDown:
		m.stepDir(1)

		return true
	case keyCtrlP, keyCtrlK, keyUp:
		m.stepDir(-1)

		return true
	case keyPageTop, keyPageBottom, keyPgUp, keyPgDown:
		m.pick.pageKey(msg.String())
		m.fillDir()

		return true
	case "/":
		if m.tabbing {
			m.confirmDir()

			return true
		}
	}

	m.tabbing = false

	return false
}

// completeDir is Tab in the directory picker, which works as zsh's
// completion does: the first press fills the query in with the highlighted
// directory and a trailing "/" that is not confirmed yet — drawn dim, the rows
// staying as they were — and the next confirms it, listing what is inside (see
// confirmDir), as typing "/" does too. Typing anything else goes on from the
// "/", and Enter takes the directory filled in. Ctrl-N and Ctrl-P move through
// the rows filling each in (see stepDir).
func (m *Model) completeDir() {
	if m.tabbing {
		m.confirmDir()

		return
	}

	m.fillDir()
}

// stepDir is Ctrl-N, Ctrl-J or Down (step 1) and Ctrl-P, Ctrl-K or Up (step -1)
// in the directory picker: it
// moves to the next or previous row, round and round, and fills that one in
// as Tab does, the rows staying as they were.
func (m *Model) stepDir(step int) {
	n := len(m.pick.list.Items())
	if n == 0 {
		return
	}

	m.pick.list.Select((m.pick.list.Index() + step + n) % n)
	m.fillDir()
}

// fillDir fills the query in with the highlighted directory and a "/" not
// confirmed yet.
func (m *Model) fillDir() {
	it, ok := m.pick.selected()
	if !ok {
		return
	}

	p, ok := it.payload.(dirPayload)
	if !ok {
		return
	}

	m.tabbing = true
	m.pick.input.SetValue(strings.TrimSuffix(m.shortPath(p.path), "/") + "/")
	m.pick.input.CursorEnd()
}

// confirmDir confirms the "/" Tab filled in, listing what is inside the
// directory.
func (m *Model) confirmDir() {
	m.tabbing = false
	m.pick.setQuery(m.pick.input.Value())
}

// dirInputView is the directory picker's query line while Tab has filled a
// directory in: its "/" dim, as it is not confirmed yet (see completeDir).
func (m Model) dirInputView() string {
	th := styles()
	q := m.pick.input.Value()
	prompt := m.pick.input.Styles().Focused.Prompt.Render(m.pick.input.Prompt)
	cursor := lipgloss.NewStyle().Reverse(true).Render(" ")

	return prompt + strings.TrimSuffix(q, "/") + th.dim.Render("/") + cursor
}

// selectNewSessionDir takes the directory picked in the first step (its row's
// payload) and opens the second: the name prompt, with a name proposed from
// that directory and selected whole.
func (m Model) selectNewSessionDir(payload any) (tea.Model, tea.Cmd) {
	p, ok := payload.(dirPayload)
	if !ok {
		return m, nil
	}

	m.newDir = p.path

	name, err := m.api.ProposeName(m.targetNamespace(), p.path)
	if err != nil {
		m.status = err.Error()
	}

	m.enterInput(inputNewSession, "New session name:", name)
	m.nameSelected = name != ""

	return m, nil
}

// selectionKey handles a key pressed while the proposed name is selected
// whole, as a text field's selection does: typing or pasting replaces it, a
// delete clears it, and moving the cursor keeps it — Left and Home at its
// start, Right, End and Tab at its end, a word motion from there. It reports
// whether the key is used up; otherwise it goes on to the prompt.
func (m *Model) selectionKey(msg tea.KeyPressMsg) bool {
	m.nameSelected = false

	switch msg.String() {
	case "left", "home", "ctrl+a":
		m.input.CursorStart()

		return true
	case "right", "end", "ctrl+e", keyTab:
		m.input.CursorEnd()

		return true
	case "backspace", "delete", "ctrl+w", "ctrl+u", keyCtrlK, keyPageTop,
		"alt+backspace", "ctrl+backspace", "meta+backspace",
		"alt+delete", "alt+d", "ctrl+delete", "meta+delete":
		m.input.SetValue("")

		return true
	}

	if msg.Text != "" {
		m.input.SetValue("")
	}

	return false
}

// viewNewSessionName is the name prompt of /new-session, the name drawn
// selected while it is, and the directory picked under it.
func (m Model) viewNewSessionName() string {
	th := styles()

	line := m.input.View()
	if m.nameSelected {
		prompt := m.input.Styles().Focused.Prompt.Render(m.input.Prompt)
		line = prompt + lipgloss.NewStyle().Reverse(true).Render(m.input.Value())
	}

	return m.box(m.headerTitle(), []string{line + "\n" + th.dim.Render("in ") + th.desc.Render(m.shortPath(m.newDir))})
}
