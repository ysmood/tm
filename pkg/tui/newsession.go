package tui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/sahilm/fuzzy"
	"github.com/ysmood/tm/pkg/client"
	"github.com/ysmood/tm/pkg/dirs"
	"github.com/ysmood/tm/pkg/proto"
)

// A new session is made in two steps: /new-session (Ctrl-T) first asks where
// it starts — a picker of directories, the one the user is in already on top,
// so Enter takes it — then what it is called, the name proposed from that
// directory and selected whole, so Enter takes it too, typing replaces it, and
// the arrows keep it to edit. Esc on the name goes back to the directory.

// dirPayload is the data attached to a row of the directory picker: the
// directory, or — where the picker lists them — the file.
type dirPayload struct {
	path string
	file bool
}

// dirKey names a directory among the rows used recently (see recentKey), so
// the directories new sessions started in lead the picker next time.
func dirKey(path string) string { return dirs.RecentKey(path) }

// WithDirHistory replaces where the directory picker learns the directories
// the user goes to often, zoxide's database by default.
func (m Model) WithDirHistory(dirs func() []string) Model {
	m.dirHistory = dirs

	return m
}

// The directory picker looks at one machine: this one, whose file system and
// visited directories it reads itself, or — dirNS — the one a namespace lives
// on, which it asks that machine's server about (see farDirs). It backs where
// a new session starts, and what /copy copies and where to (see copy.go),
// which lists files beside the directories (pickFiles).

// dirPicking reports whether the picker open is a directory picker.
func (m *Model) dirPicking() bool {
	switch m.pickFor {
	case pickNewSessionDir, pickCopySource, pickCopyDest:
		return true
	case pickMenu, pickRenameSession, pickKillSession, pickClearHistory, pickHistory, pickUseNamespace,
		pickDropNamespace, pickRenameNamespace, pickShare, pickService, pickCopyWay, pickCopyOverwrite:
	}

	return false
}

// remoteNS is ns when it is a namespace on another machine, else "".
func (m *Model) remoteNS(ns string) string {
	if n, ok := m.nsByID(ns); ok && n.IsRemote() {
		return ns
	}

	return ""
}

// dirSessionsNS is the namespace whose sessions' directories the picker
// lists: the one it looks at the machine of, else the one new sessions land
// in — or, when that one is on another machine, this machine's default.
func (m *Model) dirSessionsNS() string {
	if m.dirNS != "" {
		return m.dirNS
	}

	if ns := m.targetNamespace(); m.remoteNS(ns) == "" {
		return ns
	}

	return m.defaultNamespace()
}

// defaultDir is the directory the picker opens on, which a new session starts
// in unless another is picked: where the shell of the session this menu is
// open over is working now, like tmux's new-window -c "#{pane_current_path}",
// or else where tm was started. from says which, for the row's description.
// Another machine has no directory tm was started in: there it is "" unless
// the menu is open over one of its sessions.
func (m *Model) defaultDir() (dir, from string) {
	if m.curSessionID != "" && m.curSessionNS == m.dirSessionsNS() {
		sessions, _ := m.api.Sessions(m.curSessionNS)
		for _, s := range sessions {
			if s.ID == m.curSessionID && s.Cwd != "" {
				return s.Cwd, "current session"
			}
		}
	}

	if m.dirNS != "" {
		return "", ""
	}

	if m.origin.Cwd == "" {
		dir, _ := os.Getwd()

		return dir, "where tm started"
	}

	return m.origin.Cwd, "where tm started"
}

// showNewSessionDir opens the first step of /new-session: the directory
// picker, on the machine the session starts on.
func (m *Model) showNewSessionDir() {
	m.dirNS, m.pickFiles = m.remoteNS(m.targetNamespace()), false
	m.openDirPicker(pickNewSessionDir, "New session in: ")
}

// openDirPicker opens the directory picker for p, on the machine dirNS says.
func (m *Model) openDirPicker(p pickPurpose, prompt string) {
	m.mode = modePick
	m.pickFor = p
	m.tabbing = false
	m.far.retry()
	m.pick.setItems(m.dirItems())
	m.pick.input.Prompt = prompt
	m.pick.setSource(m.dirRows)
}

// dirItems is what the directory picker lists before anything is typed: the
// default directory pinned on top, where tm was started, the directories the
// sessions are in, those sessions were started in lately and zoxide's. On
// another machine the last two are that machine's, listed once it has said
// them, after its home directory.
func (m *Model) dirItems() []pickerItem {
	l := dirList{m: m, at: map[string]int{}}

	def, from := m.defaultDir()
	l.add(def, from)

	if len(l.items) > 0 {
		l.items[0].pinned = true
	}

	if m.dirNS == "" {
		l.add(m.origin.Cwd, "where tm started")
	}

	sessions, _ := m.api.Sessions(m.dirSessionsNS())
	names := client.SessionNames(sessions)

	for _, s := range sessions {
		l.add(s.Cwd, sessionDesc+names[s.ID])
	}

	home, recent, often := m.knownDirs()
	l.add(home, "home")

	for _, path := range recent {
		l.add(path, "recent")
	}

	for _, path := range often {
		l.add(path, "zoxide")
	}

	alignDescs(l.items)

	return l.items
}

// knownDirs is the directories the user of the machine the picker looks at
// goes to often: where sessions were started lately, and zoxide's. Another
// machine's come with its home directory — on this one "~" is quicker — and
// are none until it has said them (see farDirs).
func (m *Model) knownDirs() (home string, recent, often []string) {
	if m.dirNS != "" {
		known := m.far.get(farAsk{ns: m.dirNS, known: true}).dirs

		return known.Home, known.Recent, known.Often
	}

	for _, key := range m.pick.recent {
		if path, ok := dirs.FromRecentKey(key); ok && dirs.IsDir(path) {
			recent = append(recent, path)
		}
	}

	if m.dirHistory != nil {
		for _, path := range m.dirHistory() {
			if dirs.IsDir(path) {
				often = append(often, path)
			}
		}
	}

	return "", recent, often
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
// picker lists those only for this machine. Where the picker lists files too,
// a directory ends in "/", to read apart from them.
func (m *Model) dirRow(path, desc string) pickerItem {
	it := pickerItem{label: m.shortPath(path), desc: desc, brief: true, payload: dirPayload{path: path}}
	if m.dirNS == "" {
		it.key = dirKey(path)
	}

	if m.pickFiles && !strings.HasSuffix(it.label, "/") {
		it.label += "/"
	}

	return it
}

// fileRow is the picker row for file path.
func (m *Model) fileRow(path string) pickerItem {
	return pickerItem{label: m.shortPath(path), payload: dirPayload{path: path, file: true}}
}

// isPathQuery reports whether the picker's query is a path to browse — it
// starts with "/" or "~" — rather than letters to fuzzy-match the listed
// directories with, as any list is.
func isPathQuery(q string) bool {
	return strings.HasPrefix(q, "/") || strings.HasPrefix(q, "~")
}

// dirRows lists, for a query that is a path (see isPathQuery), what it names,
// when there is such a thing, and what in its parent directory its last
// element matches (see matching) — what a shell would complete it to. "~" is
// the home directory. Any other query is left to the picker.
func (m *Model) dirRows(q string, _ []pickerItem) ([]pickerItem, bool) {
	if !isPathQuery(q) {
		return nil, false
	}

	return m.browse(q), true
}

// How far the picker is with a directory it wants listed.
type listState int

const (
	// listed: what the directory holds is known.
	listed listState = iota
	// listMissing: there is no such directory.
	listMissing
	// listAsking: another machine was asked, and has yet to answer.
	listAsking
	// listUnknown: another machine couldn't be asked, or couldn't say.
	listUnknown
)

// listing is what the directory a typed path's head names holds, on the
// machine the picker looks at.
func (m *Model) listing(head string) (proto.DirList, listState) {
	if m.dirNS == "" {
		dir := m.expandPath(head)

		l, err := dirs.ListAll(dir)
		if err != nil {
			return proto.DirList{Path: dir}, listMissing
		}

		return l, listed
	}

	// The other machine reads the path as typed, "~" and all; only the "/"
	// that ends it goes, which is the root when it is all there is.
	dir := strings.TrimRight(head, "/")
	if dir == "" && head != "" {
		dir = "/"
	}

	if dir == "" {
		return proto.DirList{}, listUnknown
	}

	switch a := m.far.get(farAsk{ns: m.dirNS, dir: dir}); {
	case !a.done:
		return proto.DirList{}, listAsking
	case a.err != nil:
		return proto.DirList{}, listUnknown
	default:
		return a.list, listed
	}
}

// browse is dirRows for a query that is a path.
func (m *Model) browse(q string) []pickerItem {
	// Split as typed, before the path is cleaned: "dir/." asks for dir's
	// hidden entries, not for dir.
	head, last := q, ""
	if q != "~" {
		head, last = "", q
		if i := strings.LastIndex(q, "/"); i >= 0 {
			head, last = q[:i+1], q[i+1:]
		}
	}

	l, state := m.listing(head)
	if state != listed {
		return m.unlisted(state, q)
	}

	// What the path names itself comes first.
	items, named := m.named(l, last)

	for _, e := range matching(l, last, m.pickFiles) {
		if named && e.name == last {
			continue
		}

		if path := m.join(l.Path, e.name); e.file {
			items = append(items, m.fileRow(path))
		} else {
			items = append(items, m.dirRow(path, ""))
		}
	}

	return items
}

// unlisted is the rows for path q while what its directory holds isn't
// listed, state saying why not.
func (m *Model) unlisted(state listState, q string) []pickerItem {
	switch state {
	case listAsking:
		// Not a row to pick: what the path names is known in a moment.
		return []pickerItem{{label: ellipsis, desc: "asking " + m.where(), brief: true}}
	case listUnknown:
		// A machine that can't be asked gets the path as typed, which it
		// makes what it can of.
		if strings.HasPrefix(q, "/") {
			return []pickerItem{m.dirRow(q, "")}
		}
	case listMissing, listed:
	}

	return nil
}

// named is the row for what a typed path names itself, when there is such a
// thing: the directory l lists, for a path that ends there, or the entry of
// it called last, the path's last element.
func (m *Model) named(l proto.DirList, last string) ([]pickerItem, bool) {
	switch full := m.join(l.Path, last); {
	case last == "":
		return []pickerItem{m.dirRow(l.Path, "")}, true
	case last == ".":
	case m.isDirIn(l, last):
		return []pickerItem{m.dirRow(full, "")}, true
	case m.pickFiles && slices.Contains(l.Files, last):
		return []pickerItem{m.fileRow(full)}, true
	}

	return nil, false
}

// isDirIn reports whether name is a directory in the one l lists. On this
// machine the file system is asked, so "..", which no listing holds, is one.
func (m *Model) isDirIn(l proto.DirList, name string) bool {
	if m.dirNS == "" {
		return dirs.IsDir(filepath.Join(l.Path, name))
	}

	return slices.Contains(l.Dirs, name)
}

// join is the path of name in directory dir, on the machine the picker looks
// at: another machine's paths are joined as they come, since its separator is
// its own business.
func (m *Model) join(dir, name string) string {
	if m.dirNS == "" {
		return filepath.Join(dir, name)
	}

	if strings.HasSuffix(dir, "/") || strings.HasSuffix(dir, `\`) {
		return dir + name
	}

	return dir + "/" + name
}

// entry is one entry of a directory listed.
type entry struct {
	name string
	file bool
}

// matching is the entries of the directory l lists that prefix, the last
// element typed, matches, best first: its subdirectories, and with files its
// files too. prefix is fuzzy-matched: "inf" finds carbon-infra. Hidden ones
// are left out unless it starts with a ".".
func matching(l proto.DirList, prefix string, files bool) []entry {
	var (
		all   []entry
		names []string
	)

	add := func(list []string, file bool) {
		for _, name := range list {
			if strings.HasPrefix(name, ".") && !strings.HasPrefix(prefix, ".") {
				continue
			}

			all, names = append(all, entry{name: name, file: file}), append(names, name)
		}
	}

	add(l.Dirs, false)

	if files {
		add(l.Files, true)
	}

	if prefix != "" {
		found := fuzzy.Find(prefix, names)

		ranked := make([]entry, len(found))
		for i, f := range found {
			ranked[i] = all[f.Index]
		}

		all = ranked
	}

	return all[:min(len(all), dirs.MaxRows)]
}

// expandPath turns a path typed for this machine into an absolute one: "~" is
// the home directory, and a relative path — "" too — starts from the default
// directory.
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
// lists show directories: this machine's, or that of the machine the picker
// looks at, once it has said which it is.
func (m *Model) shortPath(path string) string {
	homes, seps := []string{m.home, m.realHome}, string(filepath.Separator)
	if m.dirNS != "" {
		homes, seps = []string{m.far.peek(farAsk{ns: m.dirNS, known: true}).dirs.Home}, `/\`
	}

	for _, home := range homes {
		if home == "" {
			continue
		}

		if path == home {
			return "~"
		}

		for _, sep := range seps {
			if rest, ok := strings.CutPrefix(path, home+string(sep)); ok {
				return "~/" + filepath.ToSlash(rest)
			}
		}
	}

	return path
}

// where names the machine the picker looks at: "here", or what the other
// machine's namespace is shown as — the name the user gave it, not the
// machine's own, once they renamed it.
func (m *Model) where() string {
	if n, ok := m.nsByID(m.dirNS); ok && n.Remote != nil {
		return m.nsLabel(n.ID)
	}

	return "here"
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

	// A file has nothing inside to go on to: it is filled in whole.
	if p.file {
		m.tabbing = false
		m.pick.input.SetValue(m.shortPath(p.path))
		m.pick.input.CursorEnd()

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
	st := m.pick.input.Styles().Focused

	return m.wrapInput([]span{
		{text: m.pick.input.Prompt, style: st.Prompt},
		{text: strings.TrimSuffix(m.pick.input.Value(), "/"), style: st.Text},
		{text: "/", style: styles().dim},
		{text: " ", style: cursorStyle, cursor: true},
	})
}

// selectNewSessionDir takes the directory picked in the first step (its row's
// payload) and opens the second: the name prompt, with a name proposed from
// that directory and selected whole.
func (m Model) selectNewSessionDir(payload any) (tea.Model, tea.Cmd) {
	p, ok := payload.(dirPayload)
	if !ok || p.path == "" {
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

	line := m.inputView(m.input)
	if m.nameSelected {
		line = m.wrapInput([]span{
			{text: m.input.Prompt, style: m.input.Styles().Focused.Prompt},
			{text: m.input.Value(), style: cursorStyle, cursor: true},
		})
	}

	return m.headerBox([]string{line + "\n" + th.dim.Render("in ") + th.desc.Render(m.shortPath(m.newDir))})
}
