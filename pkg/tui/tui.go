// Package tui implements the interactive Bubble Tea menu: a fuzzy-filterable
// list of commands and sessions. Selecting a session (or creating one) records
// what to do (see Result) and quits; app.Run carries it out — attaching the
// relay or, inside a session, switching it — once the menu has torn down, so the
// inline picker is erased from the screen first. The menu itself runs no relay.
//
// Every menu — the main list, the kill/rename/clear choosers, the namespace
// chooser — is the same type-to-filter picker (see picker.go), so they share keys
// and behavior. All text entry — the picker's filter and the free-text prompts
// (naming a session) — is a single-line textarea built by newInput.
package tui

import (
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"unicode"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/atotto/clipboard"
	"github.com/charmbracelet/x/ansi"
	"github.com/ysmood/tm/pkg/attach"
	"github.com/ysmood/tm/pkg/client"
	"github.com/ysmood/tm/pkg/dirs"
	"github.com/ysmood/tm/pkg/proto"
	"github.com/ysmood/tm/pkg/service"
)

// Origin is where the client running the menu was started: the directory,
// environment and shell a session it creates starts from, so the session looks
// like it was started from that terminal.
type Origin struct {
	Cwd   string
	Env   []string
	Shell string
}

// Action is what the user resolved the menu to when it exited; app.Run carries
// it out after the menu has torn down (so the picker is erased from the screen
// first).
type Action int

const (
	// ActionNone means the user cancelled the menu (esc or Ctrl-C). At the top
	// level app.Run leaves tm; when the menu was opened from within a session (via
	// Ctrl-\) app.Run instead resumes that session.
	ActionNone Action = iota
	// ActionAttach means run the relay for Result.ID on this terminal (the menu
	// was not launched from within a session).
	ActionAttach
	// ActionSwitch means hand the current session's relay to Result.ID (the menu
	// was launched from within a session, so picking another moves this terminal
	// there instead of nesting a new relay).
	ActionSwitch
	// ActionDetach is the /detach-session command: from within a session it
	// returns to the top-level menu (the session keeps running); at the top level,
	// where there is no session to detach from, app.Run leaves tm.
	ActionDetach
	// ActionExit is the explicit /exit command: leave tm from anywhere with every
	// session still running. Unlike ActionNone (esc/Ctrl-C/Ctrl-D) it never resumes
	// the current session, so /exit leaves tm even from a menu opened mid-session.
	ActionExit
	// ActionKillCurrent is /kill-session aimed at the session this menu is framed
	// inside (Result.ID). Unlike killing a background session — done inline while
	// the menu stays open — ending the current one takes the screen (and, for a tm
	// run from within the session's shell, this very process) with it, so the menu
	// quits and app.Run tears the relay down around the kill.
	ActionKillCurrent
	// ActionServerStopped means the server was stopped on purpose while the menu
	// was open (`tm server --stop`): app.Run leaves tm, since nothing restarts
	// the server until tm runs again.
	ActionServerStopped
	// ActionUpgraded means /self-upgrade installed release Result.Version and
	// restarted the server from it: app.Run starts tm again, from the new binary.
	ActionUpgraded
	// ActionHistory is /history aimed at Result.ID: page that session's recorded
	// scrollback log in less, the way `git show` opens its output in a pager.
	// Unlike a clear — done inline — the pager takes over the whole terminal, so
	// (like an attach) the menu quits and app.Run runs less after it has torn down,
	// then reopens the menu.
	ActionHistory
	// ActionPage is /help or /status: page Result.Page — the screen, rendered —
	// in less, as /history does. They are pages rather than menu screens because
	// the menu renders inline, and an inline view taller than the terminal loses
	// its top rows, out of reach; less scrolls instead. Like ActionHistory, the
	// menu quits and app.Run runs less after it has torn down, then reopens the
	// menu.
	ActionPage
	// ActionCopy is /copy: copy Result.Copy between this machine and another.
	// A copy can take long, and says on the terminal how far it is, so, like
	// the pagers, the menu quits and app.Run copies once it has torn down, then
	// reopens the menu.
	ActionCopy
)

// Result is the menu's outcome: what to do, and which session it applies to —
// its namespace and id — or, for ActionUpgraded, the release now installed, or,
// for ActionPage, the text to page, or, for ActionCopy, what to copy.
type Result struct {
	Action  Action
	NS      string
	ID      string
	Version string
	Page    string
	Copy    Copy
}

type cmdID int

const (
	cmdNewSession cmdID = iota
	cmdRenameSession
	cmdKillSession
	cmdClearHistory
	cmdHistory
	cmdDetachSession
	cmdExit
	cmdUseNamespace
	cmdDropNamespace
	cmdRenameNamespace
	cmdShareNamespace
	cmdConnect
	cmdCopy
	cmdStatus
	cmdService
	cmdStopServer
	cmdUpgrade
	cmdHelp
)

type paletteCmd struct {
	id    cmdID
	label string
	// key is the key press that runs this command directly from the main menu
	// (matched against tea.KeyPressMsg.String()); hint is how that key is shown
	// beside the label. Both are empty for commands with no shortcut.
	key  string
	hint string
	// brief is what the command does, in a few words, shown dimmed after its
	// label; /help says more.
	brief string
}

// palette holds the fixed commands. The /labels are fuzzy-matched like
// everything else (see rankItems), so typing the letters of a command in order
// surfaces it — "ds" finds /detach-session, "un" finds /use-namespace. Some
// also carry a direct shortcut (see cmdForKey), shown dimmed beside the label.
var palette = []paletteCmd{
	{cmdNewSession, "/new-session", "ctrl+t", "Ctrl-T", "start a new session"},
	{cmdRenameSession, "/rename-session", "", "", "rename a session"},
	{cmdKillSession, "/kill-session", "", "", "end a session and delete it"},
	{cmdHistory, "/history", "", "", "page a session's scrollback in less"},
	{cmdClearHistory, "/clear-history", "", "", "wipe a session's scrollback"},
	{cmdDetachSession, "/detach-session", "ctrl+\\", "Ctrl-\\", "back to the menu; the session keeps running"},
	{cmdExit, "/exit", "", "", "leave tm; sessions keep running"},
	{cmdUseNamespace, "/use-namespace", "ctrl+g", "Ctrl-G", "switch to a namespace, or create one"},
	{cmdDropNamespace, "/drop-namespace", "", "", "delete a namespace"},
	{cmdRenameNamespace, "/rename-namespace", "", "", "rename a namespace"},
	{cmdShareNamespace, "/share-namespace", "", "", "share this namespace with another machine"},
	{cmdConnect, "/connect", "", "", "add a namespace another machine shared"},
	{cmdCopy, "/copy", "", "", "copy a file or folder to or from another machine"},
	{cmdStatus, "/status", "", "", "sessions, disk use and the server"},
	{cmdService, "/service", "", "", "start the server at login"},
	{cmdStopServer, "/stop-server", "", "", "stop tm's server; sessions keep running"},
	{cmdUpgrade, "/self-upgrade", "", "", "upgrade tm to its latest release"},
	{cmdHelp, "/help", "", "", "keys and commands"},
}

// paletteWidth is the widest command label, which every command's brief
// description lines up after.
var paletteWidth = sync.OnceValue(func() int {
	w := 0
	for _, c := range palette {
		w = max(w, lipgloss.Width(c.label))
	}

	return w
})

// cmdForKey maps a key press to the palette command it triggers directly, if
// any. It backs the main-menu shortcuts (see updatePick), so a key like Ctrl-\
// runs /detach-session without moving the cursor onto it first.
func cmdForKey(key string) (cmdID, bool) {
	for _, c := range palette {
		if c.key != "" && c.key == key {
			return c.id, true
		}
	}

	return 0, false
}

// menuPayload is the data attached to a main-menu row: either a command or a
// session.
type menuPayload struct {
	isCmd bool
	cmdID cmdID
	sess  proto.Session
}

// nsPayload is the data attached to a row of a namespace chooser: the
// namespace's id, and the label it is shown with.
type nsPayload struct{ id, label string }

// newNamespacePayload is the /use-namespace picker's "create" row: choosing it
// makes the typed namespace and switches to it. It folds what was a separate
// /new-namespace command into /use-namespace — typing a name no namespace has
// yet surfaces this row (see showNamespaces).
type newNamespacePayload struct{ name string }

// sessPayload is the data attached to a row of any session chooser — rename,
// kill, clear history, history (see showSessions): the session the command acts
// on (its namespace and id), its name, which prefills the rename prompt, and its
// label (see client.SessionNames), which names it in the notice printed
// afterwards.
type sessPayload struct{ ns, id, name, label string }

// currentHint marks the session this menu is framed inside in choosers that
// keep it (rename, kill, clear history), so it reads apart from the others —
// and picking it in the kill chooser, which also ends what is on this
// terminal, is a deliberate act.
const currentHint = "current"

// incompatibleHint marks a session an older tm started: its worker speaks
// another protocol, so it can't be attached to, only killed.
const incompatibleHint = "incompatible (old tm)"

type mode int

const (
	modePick    mode = iota // a type-to-filter menu (main, namespace)
	modeInput               // a free-text prompt
	modeService             // what a /service action did
	modeUpgrade             // what /self-upgrade did, or that it is running
)

// pickPurpose says what the active picker selects, so Enter dispatches correctly.
type pickPurpose int

const (
	pickMenu pickPurpose = iota
	pickRenameSession
	pickKillSession
	pickClearHistory
	pickHistory
	pickUseNamespace
	pickDropNamespace
	pickRenameNamespace
	pickShare
	pickService
	pickNewSessionDir
	pickCopyWay
	pickCopySource
	pickCopyDest
	pickCopyOverwrite
)

type inputPurpose int

const (
	inputNewSession inputPurpose = iota
	inputRenameSession
	inputRenameNamespace
	inputConnect
)

// Model is the Bubble Tea menu model.
type Model struct {
	api    client.API
	origin Origin
	// ns is the id of the namespace the menu is filtered to, or
	// proto.AllNamespaces for every session.
	ns string
	// saveNS remembers the namespace the user switches to, so the next tm opens
	// in it (see WithSaveNamespace); nil remembers nothing.
	saveNS func(ns string)
	// useRecent remembers that a row was used (see WithRecent); nil remembers
	// nothing. The picker holds what was used, most recent first.
	useRecent func(key string)
	// nsList is every namespace, and nsNames maps each one's id to the label it
	// is shown with (see client.DisplayNames). Both are refreshed whenever the
	// lists are rebuilt.
	nsList  []proto.Namespace
	nsNames map[string]string
	// events delivers the server's change events, or is nil when the API pushes
	// none (see waitEvent). closed ends the wait for them once the menu is done
	// (see Close).
	events <-chan proto.Event
	closed chan struct{}

	// curSession is the label of the session this tm is running inside (see
	// client.SessionNames), or "" when not launched from within a session. Shown
	// in the header as a nesting hint, and refreshed with the lists (see
	// refreshCurrent).
	curSession string
	// curSessionID is the id of that session, used to hide it from the attach list
	// (re-attaching to the session you are already in is a no-op), and
	// curSessionNS the namespace it lives in.
	curSessionID string
	curSessionNS string

	mode mode

	pick    picker
	pickFor pickPurpose

	input        textarea.Model
	inputPurpose inputPurpose

	pendingNS string // the namespace of the session awaiting a new name
	pendingID string // session (or namespace) awaiting a new name
	// newDir is the directory picked for the session being made, which its
	// name prompt shows and the session starts in (see showNewSessionDir).
	// nameSelected is set while the name it proposes is selected whole (see
	// selectionKey). dirHistory is the directories the user goes to often, which
	// the directory picker offers (see WithDirHistory).
	newDir       string
	nameSelected bool
	dirHistory   func() []string
	// tabbing is set while Tab steps through the directory picker's rows,
	// which stay as they were when it started (see completeDir).
	tabbing bool
	// dirNS is the namespace whose machine the directory picker looks at, ""
	// for this machine, and pickFiles is set while it lists files beside the
	// directories. far is what it has heard of other machines' directories
	// (see farDirs).
	dirNS     string
	pickFiles bool
	far       *farDirs
	// plan is the /copy being put together (see copy.go).
	plan Copy

	// pendingName is that session's (or namespace's) label as the rename prompt
	// opened, kept so the notice printed afterwards can name both sides of the
	// change.
	pendingName string

	// home is the user's home directory, shown as "~" at the head of the session
	// directories in the lists (see sessionDir); "" when it cannot be found.
	// realHome is the same directory with any symlinks resolved, the form a
	// session's live directory comes in; "" when it is home itself.
	home, realHome string

	// width is the terminal width, used to size the bordered boxes and the picker
	// content inside them (see setWidth, box).
	width int

	// result is what the menu resolved to; app.Run reads it via Result after the
	// program exits and carries it out (attach, switch, or nothing).
	result Result

	// notices are the lines printed above the picker while this menu was open
	// (renames, kills, cleared histories — see printNotice). app.Run reads them
	// via Notices after the program exits: a menu opened over a session draws
	// below the shell's prompt, so tea.Println lands them below it too, where the
	// resumed session would overwrite them — the caller repositions them above
	// the prompt instead (see promptGuard).
	notices []string

	// stats is what the /status page shows, snapshotted when it opens.
	stats stats

	// address is the shared namespace address the address page last showed.
	address string

	// svc is the login service /service manages, nil when there is none. The
	// action it last ran, and what that said, are what the service screen
	// shows; serviceBusy is set while the action runs.
	svc           Service
	serviceAction service.Action
	serviceLines  []string
	serviceBusy   bool

	// connecting is set while a /connect runs (see connect).
	connecting bool

	// upgrader is what /self-upgrade installs the latest release with, nil when this
	// tm can't (see WithUpgrader). upgradeLines is what the upgrade screen
	// says once it is done; upgradeBusy is set while it runs.
	upgrader     Upgrader
	upgradeLines []string
	upgradeBusy  bool

	// clipboard reads the system clipboard for Ctrl-V (see readClipboard).
	clipboard func() (string, error)

	status string
	quit   bool
}

const (
	// boxChrome is the horizontal cells a bordered box adds around its content:
	// the two vertical borders plus a one-space pad on each side.
	boxChrome = 4
	// minBoxWidth keeps a box drawable before the first WindowSizeMsg arrives and
	// on very narrow terminals.
	minBoxWidth = 24
)

// New builds the menu model over api. It opens in the default namespace.
func New(api client.API) Model {
	m := Model{
		api: api, input: newInput("> "), pick: newPicker(), clipboard: clipboard.ReadAll,
		closed: make(chan struct{}), dirHistory: dirs.Zoxide, far: newFarDirs(),
	}
	if sub, ok := api.(client.Subscriber); ok {
		m.events = sub.Events()
	}

	m.ns = m.defaultNamespace()
	m.home, m.realHome = homeDirs()
	m.setWidth(80) // a sane default until the first WindowSizeMsg
	m.showMenu()

	return m
}

// setWidth records the terminal width and sizes the picker's input and list to
// the content area inside the box border (the terminal width minus the box
// chrome), so their rows fill each bordered line exactly without wrapping.
func (m *Model) setWidth(w int) {
	if w < minBoxWidth {
		w = minBoxWidth
	}

	m.width = w
	inner := w - boxChrome
	m.pick.setWidth(inner)
	m.input.SetWidth(inner)
}

// newInput builds the single-line textarea used for every text field: the
// picker's filter and the free-text prompts. textarea is multi-line by nature,
// so it is pinned to one row with newlines disabled and the cursor-line
// highlight, line numbers and blink stripped for a plain "prompt text" look.
func newInput(prompt string) textarea.Model {
	ta := textarea.New()
	ta.Prompt = prompt
	ta.ShowLineNumbers = false
	ta.MaxHeight = 1
	ta.SetHeight(1)
	ta.KeyMap.InsertNewline.SetEnabled(false)
	// Ctrl-V is the menu's (see readClipboard): the textarea's own reads the
	// clipboard into a message of its own, which the menu would not route back.
	ta.KeyMap.Paste.SetEnabled(false)

	azure := lipgloss.Color("#00e6cb")

	s := ta.Styles()
	s.Cursor.Blink = false
	s.Focused.CursorLine = lipgloss.NewStyle()
	s.Blurred.CursorLine = lipgloss.NewStyle()
	s.Focused.Prompt = s.Focused.Prompt.Foreground(azure)
	s.Blurred.Prompt = s.Blurred.Prompt.Foreground(azure)
	ta.SetStyles(s)

	return ta
}

// isWordRune reports whether r belongs to a word as wordKey sees them: letters
// and digits, the way readline's backward-word/forward-word define words.
func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// prevWordStart and nextWordEnd scan from col to the readline word boundary on
// either side: back to the start of the word to the left, forward past the end
// of the word to the right (see isWordRune).
func prevWordStart(val []rune, col int) int {
	for col > 0 && !isWordRune(val[col-1]) {
		col--
	}

	for col > 0 && isWordRune(val[col-1]) {
		col--
	}

	return col
}

func nextWordEnd(val []rune, col int) int {
	for col < len(val) && !isWordRune(val[col]) {
		col++
	}

	for col < len(val) && isWordRune(val[col]) {
		col++
	}

	return col
}

// wordKey intercepts the word keys for a single-line input, reporting whether
// it consumed the key: motion — option/alt+arrow, their ESC b/f forms
// (Terminal.app, VS Code), and the ctrl/meta+arrow variants other terminals
// send — and deletion — option+backspace and alt+d/alt+delete, with the same
// ctrl/meta variants. The textarea's built-in word handling breaks on
// whitespace alone, and the values these inputs hold — session names, filter
// queries — separate words with punctuation ("ysmood/tm-2"), so its word
// motion read as jump-to-start/end and its word deletes ate the whole value.
// A word here is readline's — a run of letters and digits — so a delete over
// "test/test" takes only the last "test". Ctrl-W is included: it is what
// several terminals (iTerm2's natural-editing preset among them) send for
// option+backspace, so it must not fall through to the textarea's
// whitespace-only delete.
func wordKey(in *textarea.Model, msg tea.KeyPressMsg) bool {
	val := []rune(in.Value())
	col := max(0, min(in.Column(), len(val)))

	switch msg.String() {
	case "alt+left", "alt+b", "ctrl+left", "meta+left":
		in.SetCursorColumn(prevWordStart(val, col))
	case "alt+right", "alt+f", "ctrl+right", "meta+right":
		in.SetCursorColumn(nextWordEnd(val, col))
	case "alt+backspace", "ctrl+backspace", "meta+backspace", "ctrl+w":
		start := prevWordStart(val, col)
		in.SetValue(string(val[:start]) + string(val[col:]))
		in.SetCursorColumn(start)
	case "alt+delete", "alt+d", "ctrl+delete", "meta+delete":
		in.SetValue(string(val[:col]) + string(val[nextWordEnd(val, col):]))
		in.SetCursorColumn(col)
	default:
		return false
	}

	return true
}

// Init satisfies tea.Model.
func (m Model) Init() tea.Cmd { return m.waitEvent() }

// eventMsg carries a change event from the server into the menu.
type eventMsg proto.Event

// waitEvent waits for the next change event, when the API pushes them (see
// client.Subscriber), so the menu updates live — a session made, renamed or
// ended from another terminal, or another machine, shows up at once.
func (m Model) waitEvent() tea.Cmd {
	if m.events == nil {
		return nil
	}

	ch, closed := m.events, m.closed

	return func() tea.Msg {
		select {
		case ev, ok := <-ch:
			if !ok {
				return nil
			}

			return eventMsg(ev)
		case <-closed:
			return nil
		}
	}
}

// Close stops the menu waiting for change events, once its program has
// returned. The events come on the API's one channel, which every menu tm opens
// reads in turn, and Bubble Tea leaves a command running when its program
// quits: without this, the wait of a menu that was left for a session would
// take the next event from the menu opened after it, which would then miss the
// change — a session that ended while attached, say.
func (m Model) Close() {
	if m.closed == nil {
		return
	}

	select {
	case <-m.closed:
	default:
		close(m.closed)
	}
}

// onEvent refreshes what the menu shows after a change event. Only the lists
// are refetched, with the query and cursor kept; a prompt or a screen being
// read is left alone. A server that stopped ends the menu.
func (m Model) onEvent(ev eventMsg) (tea.Model, tea.Cmd) {
	if ev.Kind == proto.EventBye && ev.Reason == proto.ByeStopping {
		m.result = Result{Action: ActionServerStopped}
		m.quit = true

		return m, tea.Quit
	}

	m.namespaces()
	m.refreshCurrent()

	if m.mode == modePick && m.pickFor == pickMenu {
		m.pick.refresh(m.menuItems())
	}

	return m, m.waitEvent()
}

// menuItems builds the main menu: the sessions in the active namespace first
// (attaching is the common action, so they sit at the top and the cursor starts
// on one), followed by the fixed commands, each group led by what was used
// most recently (see rankItems). Ranking is independent of this order,
// so fuzzy-typing a command's letters still surfaces it. The session
// this tm is running inside is left out — you are already attached to it, so
// re-selecting it would do nothing useful.
func (m *Model) menuItems() []pickerItem {
	items := make([]pickerItem, 0, len(palette)+8)

	sessions, _ := m.api.Sessions(m.ns)
	names := client.SessionNames(sessions)

	for _, s := range sessions {
		if s.ID == m.curSessionID {
			continue
		}

		item := m.sessionRow(s, names)
		item.payload = menuPayload{sess: s}

		if s.Incompatible {
			item.hint = incompatibleHint
		}

		items = append(items, item)
	}

	alignDescs(items)

	for _, c := range palette {
		// /detach-session only makes sense from within a session: at the top level
		// there is nothing to detach from, so the row is dropped and its Ctrl-\ key
		// acts as /exit instead (see cmdForKey's caller), advertised on that row.
		if c.id == cmdDetachSession && m.curSession == "" {
			continue
		}

		// /copy is between this machine and another: with no namespace of
		// another machine connected there is nowhere to copy to or from.
		if c.id == cmdCopy && len(m.copyTargets()) == 0 {
			continue
		}

		item := pickerItem{
			label:      c.label,
			isCmd:      true,
			hint:       c.hint,
			desc:       c.brief,
			brief:      true,
			labelWidth: paletteWidth(),
			key:        commandKey(c),
			payload:    menuPayload{isCmd: true, cmdID: c.id},
		}
		// /exit's keys, top level only (esc resumes the session when the menu is
		// open over one). Ctrl-\ always leaves — with no session to detach from it
		// falls through to /exit — and esc and Ctrl-D (VEOF) end the menu on an
		// empty filter, but Ctrl-D is a no-op once a query is typed — so react to
		// the query and drop it once there is content.
		if c.id == cmdExit && m.curSession == "" {
			item.hintFn = func(query string) string {
				if query == "" {
					return "Ctrl-\\, esc or Ctrl-D"
				}

				return "Ctrl-\\ or esc"
			}
		}

		items = append(items, item)
	}

	return items
}

// sessionRow is how a session reads as a list row: its label among the listed
// sessions (see client.SessionNames), carrying its namespace in the "*" (all
// sessions) view where names from different namespaces sit side by side — one
// on another machine after its mark, as in the header (see remoteMark).
func (m *Model) sessionRow(s proto.Session, names map[string]string) pickerItem {
	name := names[s.ID]
	it := pickerItem{label: name, text: name, desc: m.sessionDir(s), key: sessionKey(s.ID)}

	if m.ns != proto.AllNamespaces {
		return it
	}

	ns := m.nsLabel(s.Namespace)
	if n, ok := m.nsByID(s.Namespace); ok && n.IsRemote() {
		it.mark, it.markAt = markOf(n), len(name+"  (")
		ns = it.mark.glyph() + " " + ns
	}

	it.label = name + "  (" + ns + ")"

	return it
}

// refreshCurrent relabels the session this menu is framed inside, which a rename
// changes, and so does another session of its namespace taking or giving up the
// same name.
func (m *Model) refreshCurrent() {
	if m.curSession != "" {
		m.curSession = m.sessionName(m.curSessionNS, m.curSessionID, m.curSession)
	}
}

// sessionName is the label of session id (see client.SessionLabel), or name
// when it can't be looked up.
func (m *Model) sessionName(ns, id, name string) string {
	if l, err := client.SessionLabel(m.api, ns, id); err == nil {
		return l
	}

	return name
}

// namespaces lists every namespace, refreshing the labels they are shown with.
func (m *Model) namespaces() []proto.Namespace {
	list, err := m.api.Namespaces()
	if err != nil {
		m.status = err.Error()
	}

	m.nsList = list
	m.nsNames = client.DisplayNames(list)

	return list
}

// nsLabel is how the namespace with the given id is shown: its display name, "*"
// for the all-sessions view, or the id itself when it is unknown.
func (m *Model) nsLabel(id string) string {
	if id == proto.AllNamespaces {
		return id
	}

	if m.nsNames == nil {
		m.namespaces()
	}

	if l, ok := m.nsNames[id]; ok {
		return l
	}

	return id
}

// homeDirs is the user's home directory and, when resolving its symlinks gives
// another path, that path (see Model.realHome).
func homeDirs() (home, realHome string) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", ""
	}

	realHome, err = filepath.EvalSymlinks(home)
	if err != nil || realHome == home {
		return home, ""
	}

	return home, realHome
}

// sessionDir is the directory a session's row shows after its name: where its
// shell is working now (see proto.Session.Cwd), with the home directory
// abbreviated to "~".
func (m *Model) sessionDir(s proto.Session) string {
	for _, home := range []string{m.home, m.realHome} {
		if home == "" {
			continue
		}

		if s.Cwd == home {
			return "~"
		}

		if rest, ok := strings.CutPrefix(s.Cwd, home+string(filepath.Separator)); ok {
			return filepath.Join("~", rest)
		}
	}

	return s.Cwd
}

// showMenu returns to the main command/session list.
func (m *Model) showMenu() {
	m.namespaces()
	m.refreshCurrent()
	m.mode = modePick
	m.pickFor = pickMenu
	m.pick.setItems(m.menuItems())
	m.pick.setNarrow(commandsOnly)
}

// commandsOnly narrows the main menu to its commands once the query starts
// with "/", which every command does: the sessions leave the list, and "/"
// alone lists all the commands, most recently used first. With nothing to
// tell them apart from, the commands are drawn in a name's color rather than
// dimmed.
func commandsOnly(query string, all []pickerItem) (string, []pickerItem) {
	if !strings.HasPrefix(query, "/") {
		return query, all
	}

	cmds := slices.DeleteFunc(slices.Clone(all), func(it pickerItem) bool { return !it.isCmd })
	for i := range cmds {
		cmds[i].plain = true
	}

	if query == "/" {
		query = ""
	}

	return query, cmds
}

// showSessions opens one of the session choosers — the pickers that ask which
// session a command acts on: /rename-session, /kill-session, /clear-history,
// /history. All four list the same thing (every session in the active
// namespace), so they are one picker parameterized by what the pick is for.
//
// Unlike the main attach list they keep the session this tm is running inside,
// marked "current". That is deliberate for each: renaming or clearing the
// session you are in is the common case (a secret was just echoed there) and
// neither disturbs what is on screen; paging your own history in less restores
// the terminal on quit; and killing it, which does end what this terminal shows
// (see ActionKillCurrent), is how a stuck shell gets put down without leaving it
// first.
//
// It reports false when the namespace holds no sessions, so the caller says so
// rather than opening an empty picker.
func (m *Model) showSessions(p pickPurpose) bool {
	sessions, _ := m.api.Sessions(m.ns)
	if len(sessions) == 0 {
		return false
	}

	items := make([]pickerItem, 0, len(sessions))
	names := client.SessionNames(sessions)

	for _, s := range sessions {
		item := m.sessionRow(s, names)
		item.payload = sessPayload{ns: s.Namespace, id: s.ID, name: s.Name, label: names[s.ID]}

		if s.ID == m.curSessionID {
			item.hint = currentHint
		}

		items = append(items, item)
	}

	alignDescs(items)

	m.mode = modePick
	m.pickFor = p
	m.pick.setItems(items)

	return true
}

func (m *Model) showNamespaces(p pickPurpose) {
	m.mode = modePick
	m.pickFor = p

	list := m.namespaces()
	names := make([]string, 0, len(list))

	var items []pickerItem
	if p == pickUseNamespace {
		items = append(items, pickerItem{
			label: "* (all sessions)", text: "* all sessions", key: nsKey(proto.AllNamespaces),
			payload: nsPayload{id: proto.AllNamespaces, label: proto.AllNamespaces},
		})
	}

	for _, n := range list {
		names = append(names, n.Name)

		// The default namespace can't be dropped, so it is not offered.
		if p == pickDropNamespace && n.Default {
			continue
		}

		label := m.nsLabel(n.ID)
		item := pickerItem{
			label: label, key: nsKey(n.ID), payload: nsPayload{id: n.ID, label: label},
			hint: nsHint(n), mark: markOf(n), markAt: -1,
		}

		if n.ID == m.ns {
			item.hint = strings.TrimPrefix(item.hint+", "+currentHint, ", ")
		}

		items = append(items, item)
	}

	m.pick.setItems(items)

	// /use-namespace also creates: typing a name no namespace has yet surfaces a
	// row that makes it and switches to it, so there is no separate /new-namespace
	// command. The row tracks the query, so it disappears once the name matches an
	// existing namespace exactly.
	if p == pickUseNamespace {
		m.pick.setExtra(func(q string) []pickerItem {
			q = strings.TrimSpace(q)
			if q == "" || slices.Contains(names, q) {
				return nil
			}

			return []pickerItem{{
				label:   "/new-namespace " + q,
				isCmd:   true,
				payload: newNamespacePayload{name: q},
			}}
		})
	}
}

// Update satisfies tea.Model. Whatever the directory picker found it has to
// ask another machine, handling the message, is asked once it is handled (see
// farDirs).
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.update(msg)

	if ask := m.far.send(m.api); ask != nil {
		cmd = tea.Batch(cmd, ask)
	}

	return next, cmd
}

func (m Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.setWidth(msg.Width)

		return m, nil
	case eventMsg:
		return m.onEvent(msg)
	case serviceDone:
		return m.onServiceDone(msg)
	case upgradeDone:
		return m.onUpgradeDone(msg)
	case connectDone:
		return m.onConnectDone(msg)
	case addressDone:
		return m.onAddressDone(msg)
	case farMsg:
		return m.onFar(msg)
	case tea.PasteMsg:
		return m.onPaste(msg)
	case clipboardFailed:
		m.status = "can't read the clipboard: " + msg.err.Error()

		return m, nil
	case tea.KeyPressMsg:
		return m.onKey(msg)
	}

	return m, nil
}

// onKey handles a key press: the keys that act the same on every screen, then
// what the screen being shown does with it.
func (m Model) onKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		m.quit = true

		return m, tea.Quit
	case keyCtrlV:
		if m.mode == modePick || m.mode == modeInput {
			return m, m.readClipboard()
		}
	}

	switch m.mode {
	case modePick:
		return m.updatePick(msg)
	case modeInput:
		return m.updateInput(msg)
	case modeService:
		// Any key dismisses the service screen back to the main menu.
		m.showMenu()
	case modeUpgrade:
		// The upgrade ends by restarting tm, so it is waited out.
		if !m.upgradeBusy {
			m.showMenu()
		}
	}

	return m, nil
}

// onPaste puts pasted text into the input that has the focus: the picker's
// filter or a prompt. Bubble Tea turns on the terminal's bracketed paste — on
// Windows too, where it asks the console for VT input — so a paste the terminal
// makes (Cmd-V, Ctrl-Shift-V, Windows Terminal's Ctrl-V, a middle click) arrives
// as one PasteMsg rather than as key presses, and so does Ctrl-V's read of the
// clipboard (see readClipboard). The screens with no input drop it. A terminal
// without bracketed paste types the text instead, which the inputs take as
// typing.
func (m Model) onPaste(msg tea.PasteMsg) (tea.Model, tea.Cmd) {
	text := oneLine(msg.Content)
	if text == "" {
		return m, nil
	}

	switch m.mode {
	case modePick:
		m.pick.paste(text)
	case modeInput:
		if m.nameSelected {
			m.nameSelected = false
			m.input.SetValue("")
		}

		m.input.InsertString(text)
	case modeService, modeUpgrade:
	}

	return m, nil
}

// oneLine fits pasted text to a single-line input the way a browser's text
// field does: its line breaks are dropped, so a newline copied along with a line
// goes, and a line the terminal wrapped joins back up.
func oneLine(s string) string {
	return strings.NewReplacer("\r", "", "\n", "").Replace(s)
}

// clipboardFailed reports a Ctrl-V that could not read the clipboard.
type clipboardFailed struct{ err error }

// readClipboard reads the system clipboard for Ctrl-V and hands it on as a
// paste (see onPaste). It is for the terminals that send Ctrl-V to the app
// rather than pasting themselves, as most on Linux and Terminal.app do; it
// reads the clipboard through the system's own API on macOS and Windows, and
// through wl-paste, xclip or xsel on Linux. That is the clipboard of the machine
// tm runs on, so over ssh it is the terminal's own paste that brings the
// user's; a failed read says why in the header.
func (m Model) readClipboard() tea.Cmd {
	read := m.clipboard

	return func() tea.Msg {
		text, err := read()
		if err != nil {
			return clipboardFailed{err}
		}

		return tea.PasteMsg{Content: text}
	}
}

// attach resolves a chosen session into the menu's Result and quits. It never
// runs the relay or switches here: app.Run does that once the menu has fully torn
// down, so the inline picker is erased before the target session's output lands
// (like fzf clearing its prompt on exit). Inside a session the pick switches that
// session's relay; otherwise it attaches a relay on this terminal. Either way the
// session's last window of output is replayed on arrival — there is no history to
// choose from, so picking a session is one keypress.
func (m Model) attach(ns, id string) (Model, tea.Cmd) {
	action := ActionAttach
	if m.curSession != "" {
		action = ActionSwitch
	}

	m.use(sessionKey(id))

	m.result = Result{Action: action, NS: ns, ID: id}
	m.quit = true

	return m, tea.Quit
}

// Result reports what the user resolved the menu to. It is meaningful once the
// program has exited; app.Run reads it to attach, switch, or just leave tm.
func (m Model) Result() Result { return m.result }

// Notices reports the lines this menu printed above its picker (renames, kills,
// cleared histories), in order. Meaningful once the program has exited; app.Run
// uses them to fix the notices' position when the menu was drawn over a live
// session's prompt.
func (m Model) Notices() []string { return m.notices }

// printNotice prints line above the picker, where it stays in the scrollback.
// tea.Println lands the line unmanaged by the program, so it survives the
// picker's redraws and its teardown — the same trail the attach/detach notices
// leave. The line is recorded too (see Notices): a menu opened over a session
// draws below the shell's prompt, so tea.Println lands it below the prompt as
// well, where the resumed session's next output would overwrite it — app.Run
// repositions the recorded rows above the prompt instead. A line longer than
// the terminal is wide is broken into rows here (see WrapLine), a cell short
// of the width, and recorded row by row: that repositioning counts rows, and
// what the terminal's own wrapping would make of the line can't be counted on.
func (m *Model) printNotice(line string) tea.Cmd {
	rows := WrapLine(line, m.width-1)
	m.notices = append(m.notices, rows...)

	return tea.Println(strings.Join(rows, "\n"))
}

// WithStatus returns the model with a status line set, used to carry a note
// (e.g. a reaped dead session) into a freshly opened menu.
func (m Model) WithStatus(s string) Model {
	m.status = s

	return m
}

// WithNamespace opens the menu filtered to ns instead of the default namespace:
// the one TM_NAMESPACE names, the one the menu was last switched to, or the one
// a menu this tm showed before ended in. New sessions created from the menu then
// land in ns (see targetNamespace). A namespace that is gone — dropped meanwhile
// — leaves the menu in the default one.
func (m Model) WithNamespace(ns string) Model {
	if _, ok := m.nsByID(ns); !ok && ns != proto.AllNamespaces {
		return m
	}

	m.ns = ns
	m.showMenu() // rebuild the list so it shows ns's sessions

	return m
}

// WithSaveNamespace gives the menu what remembers the namespace the user
// switches to — by picking or creating one, connecting to one, or dropping the
// one the menu is in — so the next tm opens in it.
func (m Model) WithSaveNamespace(save func(ns string)) Model {
	m.saveNS = save

	return m
}

// Namespace is the namespace the menu ended in: its id, or proto.AllNamespaces.
// app.Run reopens the next menu in it, so returning from a session keeps the
// namespace on screen.
func (m Model) Namespace() string { return m.ns }

// useNamespace switches the menu to namespace ns at the user's request, and
// remembers it for the next tm.
func (m *Model) useNamespace(ns string) {
	m.ns = ns
	m.use(nsKey(ns))

	if m.saveNS != nil {
		m.saveNS(ns)
	}
}

// WithOrigin records where the client running the menu was started, which is
// what a session it creates starts from.
func (m Model) WithOrigin(o Origin) Model {
	m.origin = o

	return m
}

// WithCurrentSession frames the menu as running inside the given session (in
// namespace ns): the header hint, hiding the current session from the list, and
// esc meaning "back to it". app.Run sets it for a tm launched from a session's
// shell ($TM_SESSION), and when Ctrl-\ reopens the menu from the relay.
func (m Model) WithCurrentSession(ns, id, name string) Model {
	m.curSessionID = id
	m.curSessionNS = ns
	m.curSession = name

	// Frame the menu in the current session's namespace too, not just by name. A
	// menu reopened over a session (Ctrl-\) runs in a top-level tm process with no
	// TM_NAMESPACE of its own, so without this it would revert to the default
	// namespace even when the session lives in another one.
	if ns != "" {
		m.ns = ns
	}

	m.showMenu() // rebuild the list so the current session drops out of it

	return m
}

// Key names compared against tea.KeyMsg.String().
const (
	keyEsc      = "esc"
	keyEnter    = "enter"
	keyCtrlD    = "ctrl+d"
	keyCtrlV    = "ctrl+v"
	keyTab   = "tab"
)

func (m Model) updatePick(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	// Command shortcuts fire only on the main menu, where the /commands
	// live; the scrollback and namespace sub-pickers keep these keys for
	// navigation and text entry. Checked before the picker sees the key so a
	// shortcut acts even mid-query (e.g. Ctrl-\ detaches while a filter is typed).
	if m.pickFor == pickMenu {
		if id, ok := cmdForKey(msg.String()); ok {
			// At the top level /detach-session is not offered — there is nothing to
			// detach from — so its Ctrl-\ runs /exit, the binding the menu advertises
			// on that row.
			if id == cmdDetachSession && m.curSession == "" {
				id = cmdExit
			}

			return m.selectMenu(menuPayload{isCmd: true, cmdID: id})
		}
	}

	if m.dirPicking() && m.dirPickKey(msg) {
		return m, nil
	}

	action, cmd := m.pick.update(msg)
	switch action {
	case pickCanceled:
		// On the main menu esc leaves tm (sessions keep running); in a
		// sub-menu it backs out to the main menu.
		if m.pickFor == pickMenu {
			m.quit = true

			return m, tea.Quit
		}

		m.showMenu()

		return m, nil
	case pickSelected:
		it, ok := m.pick.selected()
		if !ok {
			return m, nil
		}

		return m.selectPicked(it)
	case pickNothing:
	}

	return m, cmd
}

func (m Model) selectPicked(it pickerItem) (tea.Model, tea.Cmd) {
	m.use(it.key)

	// Each picker holds one payload type, set right where its items are built,
	// so these assertions hold by construction; the ok-checks just keep the
	// dispatch total.
	switch m.pickFor {
	case pickMenu:
		if p, ok := it.payload.(menuPayload); ok {
			return m.selectMenu(p)
		}
	case pickRenameSession, pickKillSession, pickClearHistory, pickHistory:
		if p, ok := it.payload.(sessPayload); ok {
			return m.selectSession(p)
		}
	case pickUseNamespace:
		return m.selectNamespace(it.payload)
	case pickDropNamespace:
		if p, ok := it.payload.(nsPayload); ok {
			return m.dropNamespace(p)
		}
	case pickShare:
		if a, ok := it.payload.(shareAction); ok {
			return m.selectShare(a)
		}
	case pickService:
		if a, ok := it.payload.(service.Action); ok {
			return m.selectService(a)
		}
	case pickNewSessionDir, pickCopyWay, pickCopySource, pickCopyDest, pickCopyOverwrite:
		return m.selectStep(it.payload)
	case pickRenameNamespace:
		if p, ok := it.payload.(nsPayload); ok {
			m.pendingID, m.pendingName = p.id, p.label
			m.enterInput(inputRenameNamespace, "Rename namespace:", m.nsName(p.id))
		}
	}

	return m, nil
}

// selectStep takes the row picked in a step of /new-session or /copy, and
// opens the next.
func (m Model) selectStep(payload any) (tea.Model, tea.Cmd) {
	if m.pickFor == pickNewSessionDir {
		return m.selectNewSessionDir(payload)
	}

	return m.selectCopy(payload)
}

// selectSession carries out a pick from one of the session choosers (see
// showSessions), dispatching on what that chooser was opened for: a rename opens
// the name prompt prefilled with the current name, the rest act on the session.
func (m Model) selectSession(p sessPayload) (tea.Model, tea.Cmd) {
	switch m.pickFor {
	case pickRenameSession:
		m.pendingNS, m.pendingID, m.pendingName = p.ns, p.id, p.label
		m.enterInput(inputRenameSession, "Rename session:", p.name)
	case pickKillSession:
		return m.killSession(p)
	case pickClearHistory:
		return m.clearHistory(p)
	case pickHistory:
		return m.viewHistory(p)
	case pickMenu, pickUseNamespace, pickDropNamespace, pickRenameNamespace, pickShare, pickService,
		pickNewSessionDir, pickCopyWay, pickCopySource, pickCopyDest, pickCopyOverwrite:
		// Not session choosers; selectPicked never routes them here.
	}

	return m, nil
}

// selectNamespace handles a row picked from the /use-namespace chooser: the
// create row makes the typed namespace and switches to it, an existing name
// just switches.
func (m Model) selectNamespace(payload any) (tea.Model, tea.Cmd) {
	switch pl := payload.(type) {
	case newNamespacePayload:
		return m.createNamespace(pl.name)
	case nsPayload:
		m.useNamespace(pl.id)
		m.status = "" // the header names the namespace now
		m.showMenu()
	}

	return m, nil
}

// openChooser opens the session-target sub-picker for p (rename, kill, clear,
// history — see showSessions), or sets emptyMsg as the status when the namespace
// holds no sessions to act on, so the command says so rather than opening an
// empty picker.
func (m *Model) openChooser(p pickPurpose, emptyMsg string) {
	if !m.showSessions(p) {
		m.status = emptyMsg
	}
}

func (m Model) selectMenu(p menuPayload) (tea.Model, tea.Cmd) {
	if !p.isCmd {
		return m.attach(p.sess.Namespace, p.sess.ID)
	}

	switch p.cmdID {
	case cmdNewSession:
		m.showNewSessionDir()
	case cmdRenameSession:
		// Each of these opens a chooser to pick the session to act on first (a
		// rename then prompts for the name), or notes there is nothing to pick.
		m.openChooser(pickRenameSession, "no sessions to rename")
	case cmdKillSession:
		m.openChooser(pickKillSession, "no sessions to kill")
	case cmdClearHistory:
		m.openChooser(pickClearHistory, "no sessions to clear")
	case cmdHistory:
		m.openChooser(pickHistory, "no sessions to view")
	case cmdDetachSession:
		// Detach from the current session back to the top-level menu (the session
		// keeps running); app.Run carries that out. Reported as ActionDetach — not a
		// plain cancel — so a menu opened mid-session with Ctrl-\ detaches here while
		// esc resumes the session. To leave tm entirely, use /exit.
		m.result = Result{Action: ActionDetach}
		m.quit = true

		return m, tea.Quit
	case cmdExit:
		// Leave tm from anywhere (ActionExit), sessions still running. Distinct from
		// esc/Ctrl-C/Ctrl-D (ActionNone), which resume the current session when the
		// menu was opened over one; selecting /exit leaves tm even from there.
		m.result = Result{Action: ActionExit}
		m.quit = true

		return m, tea.Quit
	case cmdUseNamespace, cmdDropNamespace, cmdRenameNamespace, cmdShareNamespace, cmdConnect:
		m.selectNamespaceCmd(p.cmdID)
	case cmdCopy:
		m.showCopyWays()
	case cmdStatus, cmdService, cmdStopServer, cmdUpgrade:
		return m.selectServerCmd(p.cmdID)
	case cmdHelp:
		return m.page(m.viewHelp())
	}

	return m, nil
}

// page records text as the page to show and quits, so app.Run pages it in less
// once the menu has torn down (see ActionPage).
func (m Model) page(text string) (Model, tea.Cmd) {
	m.result = Result{Action: ActionPage, Page: text}
	m.quit = true

	return m, tea.Quit
}

// selectServerCmd carries out one of the commands about tm itself: its
// status, its login service, its server and its version.
func (m Model) selectServerCmd(id cmdID) (tea.Model, tea.Cmd) {
	switch id {
	case cmdStatus:
		return m.showStatus()
	case cmdService:
		m.showService()
	case cmdStopServer:
		return m.stopServer()
	case cmdUpgrade:
		return m.showUpgrade()
	}

	return m, nil
}

// selectNamespaceCmd opens what one of the namespace commands works with.
func (m *Model) selectNamespaceCmd(id cmdID) {
	switch id {
	case cmdUseNamespace:
		m.showNamespaces(pickUseNamespace)
	case cmdDropNamespace:
		m.showNamespaces(pickDropNamespace)
	case cmdRenameNamespace:
		m.showNamespaces(pickRenameNamespace)
	case cmdShareNamespace:
		m.showShare()
	case cmdConnect:
		m.enterInput(inputConnect, "Paste the address:", "")
	}
}

// killSession ends the chosen session: the controller asks its worker to shut
// down, which terminates the shell and removes the session's files. The menu
// then returns to the main list — rebuilt, so the session is gone from it — and
// the kill is printed above the picker (like a rename), where it stays in the
// scrollback.
//
// The session this menu is framed inside is the exception: killing it also ends
// what this terminal is showing, so instead of killing inline the menu quits
// with ActionKillCurrent and app.Run tears the relay down around the kill.
func (m Model) killSession(p sessPayload) (tea.Model, tea.Cmd) {
	if p.id == m.curSessionID {
		m.result = Result{Action: ActionKillCurrent, NS: p.ns, ID: p.id}
		m.quit = true

		return m, tea.Quit
	}

	if err := m.api.KillSession(p.ns, p.id); err != nil {
		m.status = "failed to kill session: " + err.Error()
		m.showMenu()

		return m, nil
	}

	m.showMenu()

	return m, m.printNotice(attach.KilledSessionNotice(p.label))
}

// clearHistory wipes the chosen session's recorded history: the controller asks
// its worker to empty the in-memory scrollback and truncate the log file, so
// nothing of the session's past (say, a secret echoed to the terminal) can be
// replayed on a later attach. The session keeps running and — unlike a kill —
// clearing disturbs nothing on screen, so even the current session is handled
// inline: the menu returns to the main list and the wipe is printed above it,
// where it stays in the scrollback.
func (m Model) clearHistory(p sessPayload) (tea.Model, tea.Cmd) {
	if err := m.api.ClearHistory(p.ns, p.id); err != nil {
		m.status = "failed to clear history: " + err.Error()
		m.showMenu()

		return m, nil
	}

	m.showMenu()

	return m, m.printNotice(attach.ClearedHistoryNotice(p.label))
}

// viewHistory records the /history pick and quits so app.Run can page the
// chosen session's recorded scrollback log in less once the menu has torn down.
// Like attach it does no work here: the pager takes over the whole terminal, so
// it can only run after Bubble Tea has released it (see ActionHistory).
func (m Model) viewHistory(p sessPayload) (tea.Model, tea.Cmd) {
	m.result = Result{Action: ActionHistory, NS: p.ns, ID: p.id}
	m.quit = true

	return m, tea.Quit
}

// createNamespace makes ns and switches the active view to it. It backs the
// /use-namespace picker's create row (choosing a typed name no namespace has
// yet), so creating and switching are one step.
func (m Model) createNamespace(name string) (tea.Model, tea.Cmd) {
	if ns, err := m.api.CreateNamespace(name); err != nil {
		m.status = err.Error()
	} else {
		m.useNamespace(ns.ID)
		m.status = "created" // the header names it
	}

	m.showMenu()

	return m, nil
}

func (m Model) dropNamespace(p nsPayload) (tea.Model, tea.Cmd) {
	if err := m.api.DropNamespace(p.id); err != nil {
		m.status = err.Error()
	} else {
		if m.ns == p.id {
			m.useNamespace(m.defaultNamespace())
		}

		m.status = "dropped namespace: " + p.label
	}

	m.showMenu()

	return m, nil
}

// nsName is the bare name of the namespace with the given id (what a rename
// starts from), or "" when it is unknown.
func (m Model) nsName(id string) string {
	for _, n := range m.nsList {
		if n.ID == id {
			return n.Name
		}
	}

	return ""
}

// defaultNamespace is the id of the namespace tm starts in.
func (m *Model) defaultNamespace() string {
	def, _ := client.DefaultNamespace(m.namespaces())

	return def.ID
}

// targetNamespace is the namespace new sessions land in; "*" is a view, so new
// sessions there default to the default namespace.
func (m Model) targetNamespace() string {
	if m.ns == proto.AllNamespaces {
		return m.defaultNamespace()
	}

	return m.ns
}

func (m *Model) enterInput(p inputPurpose, prompt, value string) {
	m.mode = modeInput
	m.inputPurpose = p
	m.input.Prompt = prompt + " "
	m.input.SetValue(value)
	m.input.CursorEnd()
	m.nameSelected = false
	_ = m.input.Focus()
}

// leaveInput backs out of the prompt: to the directory picker from a new
// session's name, which was the step before, else to the main menu.
func (m *Model) leaveInput() {
	if m.inputPurpose == inputNewSession {
		m.showNewSessionDir()

		return
	}

	m.showMenu()
}

func (m Model) updateInput(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case keyEsc:
		m.leaveInput()

		return m, nil
	case keyCtrlD:
		// Ctrl-D (VEOF) backs out like esc, but only on an empty prompt; with text
		// typed it does nothing.
		if m.input.Value() == "" {
			m.leaveInput()
		}

		return m, nil
	case keyEnter:
		return m.submitInput(strings.TrimSpace(m.input.Value()))
	}

	if m.nameSelected && m.selectionKey(msg) {
		return m, nil
	}

	// Word motion and word deletes are handled here, punctuation-aware, instead
	// of by the textarea's whitespace-only versions (see wordKey).
	if wordKey(&m.input, msg) {
		return m, nil
	}

	var cmd tea.Cmd

	m.input, cmd = m.input.Update(msg)

	return m, cmd
}

func (m Model) submitInput(val string) (tea.Model, tea.Cmd) {
	switch m.inputPurpose {
	case inputNewSession:
		if val == "" {
			m.status = "name cannot be empty"

			return m, nil
		}

		// Spawn synchronously and attach in the same step, so the menu tears down
		// straight from the name prompt to the new session — no intermediate frame.
		// Bubble Tea is mid-update here, so it never repaints the menu in between.
		sess, err := m.api.CreateSession(proto.CreateSession{
			NS: m.targetNamespace(), Name: val,
			Cwd: m.newDir, Env: m.origin.Env, Shell: m.origin.Shell,
		})
		if err != nil {
			m.status = "failed to start session: " + err.Error()
			m.showMenu()

			return m, nil
		}

		// The attach replays the session's window, which is what makes the shell's
		// first prompt show up: the worker reports ready as soon as the shell starts,
		// which can be after it has already printed its prompt into the log — common
		// on Linux, rare on macOS — so without a replay the prompt is recorded but
		// never sent, and the new session opens to a blank screen until the user
		// presses Enter. A brand-new session's window is just that prompt, so the
		// replay shows nothing more.
		return m.attach(sess.Namespace, sess.ID)
	case inputRenameSession:
		// A rejected name (empty, or one a sibling session already holds) leaves the
		// prompt open with the typed text intact — the header carries the reason — so
		// the user can edit it rather than start over; esc backs out.
		if err := m.api.RenameSession(m.pendingNS, m.pendingID, val); err != nil {
			m.status = err.Error()

			return m, nil
		}

		renamed := m.sessionName(m.pendingNS, m.pendingID, val)
		old := m.pendingName
		m.showMenu() // rebuild the list, and the header, so the session reads by its new name

		if old == renamed {
			return m, nil // submitted the name it already had: nothing happened, say nothing
		}

		return m, m.printNotice(attach.RenamedSessionNotice(old, renamed))
	case inputRenameNamespace:
		return m.renameNamespace(val)
	case inputConnect:
		return m.connect(val)
	}

	return m, nil
}

// connectDone carries the outcome of a /connect back from the background,
// where it ran: reaching another machine can take seconds, or — when it can't
// be reached — the server's whole dial timeout.
type connectDone struct {
	ns  proto.Namespace
	err error
}

// connect adds the remote namespace whose address was pasted, in the
// background, with the prompt kept open and saying so meanwhile.
func (m Model) connect(addr string) (tea.Model, tea.Cmd) {
	if addr == "" {
		m.status = "paste the address /share-namespace shows on the other machine"

		return m, nil
	}

	if m.connecting {
		return m, nil
	}

	m.connecting = true
	m.status = "connecting" + ellipsis
	api := m.api

	return m, func() tea.Msg {
		ns, err := api.Connect(addr)

		return connectDone{ns: ns, err: err}
	}
}

// onConnectDone switches to the namespace /connect added. A refused address
// leaves the prompt open with the reason in the header; either way, a user
// who left the prompt meanwhile just sees the outcome in the header.
func (m Model) onConnectDone(msg connectDone) (tea.Model, tea.Cmd) {
	m.connecting = false

	if msg.err != nil {
		m.status = msg.err.Error()

		return m, nil
	}

	if m.mode == modeInput && m.inputPurpose == inputConnect {
		m.useNamespace(msg.ns.ID)
		m.showMenu()
	} else {
		m.namespaces()
	}

	m.status = "connected to " + m.nsLabel(msg.ns.ID)
	if msg.ns.Remote != nil {
		m.status += " on " + msg.ns.Remote.Host
	}

	if m.mode == modePick && m.pickFor == pickMenu {
		m.pick.refresh(m.menuItems())
	}

	return m, nil
}

// renameNamespace renames the namespace picked in the /rename-namespace chooser.
// A rejected name keeps the prompt open with the reason in the header, as a
// session rename does.
func (m Model) renameNamespace(val string) (tea.Model, tea.Cmd) {
	if err := m.api.RenameNamespace(m.pendingID, val); err != nil {
		m.status = err.Error()

		return m, nil
	}

	m.showMenu()

	if m.nsLabel(m.pendingID) != m.pendingName {
		m.status = "renamed namespace: " + m.pendingName + " -> " + m.nsLabel(m.pendingID)
	}

	return m, nil
}

// View satisfies tea.Model. The menu renders inline (not in the alternate
// screen) so opening it does not blank the current session's screen: the picker
// appears beneath the existing output, and on a switch the target session's
// history replays right after it instead of onto a cleared screen.
func (m Model) View() tea.View {
	if m.quit {
		return tea.View{}
	}

	content := m.viewPick()

	switch m.mode {
	case modeInput:
		content = m.viewInput()
		if m.inputPurpose == inputNewSession {
			content = m.viewNewSessionName()
		}
	case modeService:
		content = m.viewService()
	case modeUpgrade:
		content = m.viewUpgrade()
	}

	return tea.View{Content: content, AltScreen: false}
}

// maxRows caps the inline picker's list height so a long session list stays
// compact rather than pushing the screen above it out of view; beyond it the
// list pages internally as the cursor moves (see newPicker).
const maxRows = 10

// viewPick frames the menu as two stacked boxes sharing a divider: the query box
// (its top border titled with the session/namespace/status header) above the list
// box, matching the inline picker layout.
func (m Model) viewPick() string {
	input := m.inputView(m.pick.input)
	if m.dirPicking() && m.tabbing {
		input = m.dirInputView()
	}

	return m.headerBox([]string{input, m.pick.listView()})
}

// headerBox is box under the menu's header: the session (when nested) and the
// active namespace, then any transient status note, in the top border. What
// is too long for the border is not cut: a status that doesn't fit beside the
// rest goes into a section of its own on top, wrapped, and so does the whole
// header when a long name makes the rest too long by itself.
func (m Model) headerBox(sections []string) string {
	title, status := m.headerParts()
	full, room := m.headerTitle(), m.titleRoom()

	if lipgloss.Width(full) <= room {
		return m.box(full, sections)
	}

	// The status by itself, under the rest in the border, or all of it.
	inside := full
	if status != "" && lipgloss.Width(title) <= room {
		inside = status
	} else {
		title = ""
	}

	rows := WrapLine(inside, m.width-boxChrome)
	rows = rows[:min(len(rows), maxStatusRows)]

	return m.box(title, append([]string{strings.Join(rows, "\n")}, sections...))
}

// headerTitle is the menu's header on one line: the session (when nested),
// the active namespace, and any transient status note.
func (m Model) headerTitle() string {
	title, status := m.headerParts()
	if status == "" {
		return title
	}

	return title + styles().dim.Render(" | ") + status
}

// headerParts is the menu's header: the session (when nested) and the active
// namespace, and any transient status note, apart (see headerBox). A remote
// namespace has its mark before its name (see remoteMark); its host is left
// to /status and the choosers.
func (m Model) headerParts() (title, status string) {
	th := styles()

	name, note, mark := m.nsLabel(m.ns), "", ""
	if ns, ok := m.nsByID(m.ns); ok {
		if ns.IsRemote() {
			mark = markOf(ns).render() + " "
		}

		note = nsNote(ns)
	}

	title = th.dim.Render("namespace: ") + mark + th.item.Render(name)
	if note != "" {
		title += th.dim.Render(" (" + note + ")")
	}

	if m.curSession != "" {
		title = th.dim.Render("session: ") + th.item.Render(m.curSession) + th.dim.Render(" | ") + title
	}

	if m.status != "" {
		status = th.status.Render(m.status)
	}

	return title, status
}

// box draws a rounded border around one or more stacked sections, the title
// embedded in the top border and a divider drawn between sections. Every menu
// view is framed with it; the width is m.width and each content line is fitted to
// the inner area so the borders stay aligned (see pad): one too long for it
// goes on in the rows below (see WrapLine) rather than being cut.
func (m Model) box(title string, sections []string) string {
	th := styles()
	bd := lipgloss.ASCIIBorder()
	contentW := m.width - boxChrome
	left := th.box.Render(bd.Left)
	right := th.box.Render(bd.Right)

	// rule draws a full-width horizontal edge between the given corners (the
	// divider and the bottom border).
	rule := func(l, r string) string {
		return th.box.Render(l + strings.Repeat(bd.Top, m.width-2) + r)
	}

	var b strings.Builder

	b.WriteString(m.topBorder(title))

	for i, sec := range sections {
		if i > 0 {
			b.WriteString("\n")
			b.WriteString(rule(bd.MiddleLeft, bd.MiddleRight))
		}

		for ln := range strings.SplitSeq(sec, "\n") {
			for _, row := range WrapLine(ln, contentW) {
				b.WriteString("\n")
				b.WriteString(left)
				b.WriteString(" ")
				b.WriteString(pad(row, contentW))
				b.WriteString(" ")
				b.WriteString(right)
			}
		}
	}

	b.WriteString("\n")
	b.WriteString(rule(bd.BottomLeft, bd.BottomRight))

	return b.String()
}

// titleRoom is the cells the box's top border has for a title: its width less
// the corners, the stretch of border before the title and the spaces around
// it.
func (m Model) titleRoom() int {
	bd := lipgloss.ASCIIBorder()

	return m.width - lipgloss.Width(bd.TopLeft+bd.Top) - lipgloss.Width(bd.TopRight) - 2
}

// topBorder builds the box's top edge with the title sitting just after the left
// corner and border fill running out to the right corner. A title too long
// for it is cut — the box's own titles are short, and the menu's header, which
// may not be, is fitted first (see headerBox) — and with no title the edge is
// plain.
func (m Model) topBorder(title string) string {
	th := styles()
	bd := lipgloss.ASCIIBorder()

	if title == "" {
		return th.box.Render(bd.TopLeft + strings.Repeat(bd.Top, m.width-2) + bd.TopRight)
	}

	left := bd.TopLeft + bd.Top // "+-"
	title = ansi.Truncate(title, max(0, m.titleRoom()), ellipsis)
	label := " " + title + " "

	fill := max(0, m.width-lipgloss.Width(left)-lipgloss.Width(label)-lipgloss.Width(bd.TopRight))

	return th.box.Render(left) + label + th.box.Render(strings.Repeat(bd.Top, fill)+bd.TopRight)
}

// pad fills s out to w display cells with spaces, so each boxed line ends
// flush at the border. A line wider than that is wrapped before it gets here
// (see box).
func pad(s string, w int) string {
	if gap := w - lipgloss.Width(s); gap > 0 {
		s += strings.Repeat(" ", gap)
	}

	return s
}

// viewHelp renders the detailed help the /help command pages (see ActionPage).
// It documents the keys and what each command does — kept off the main menu so
// that screen stays uncluttered (see viewPick).
func (m Model) viewHelp() string {
	var b strings.Builder

	section := func(title string, rows [][2]string) { m.writeSection(&b, title, rows) }

	section("Keys", [][2]string{
		{"up/down", "move the cursor (also Ctrl-P/N or Ctrl-K/J)"},
		{"Ctrl-H/L", "to the top or bottom of the page; again for the page before or after (also PgUp/PgDn)"},
		{"type", "fuzzy-filter the list"},
		{"/", "as the first letter: list only the commands"},
		{"enter", "select the highlighted row"},
		{"esc", "resume the session, or leave tm from the main menu"},
		{"Ctrl-C", "quit"},
		{`Ctrl-\`, "open this menu from a session; detach back to the menu; at the top level: leave tm"},
		{"Ctrl-T", "new session (from the main menu): pick where it starts, then name it"},
		{"tab", "picking a directory (a new session's, a copy's): fill it in; again, or /, to enter it"},
		{"down/up", "picking a directory: to the next or previous one, filled in " +
			"(also Ctrl-N/P, Ctrl-J/K)"},
		{"Ctrl-G", "use namespace (from the main menu)"},
		{"Ctrl-D", "like esc when the filter is empty (EOF)"},
		{"Ctrl-V", "paste the clipboard; the terminal's own paste works too"},
	})

	switchHint := "attach to a session"
	if m.curSession != "" {
		switchHint = "switch this terminal to a session"
	}

	section("Commands", [][2]string{
		{"<session>", switchHint},
		{"/new-session", "pick where a new session starts (a path browses), then name it and start it"},
		{"/rename-session", "rename a session; it keeps running"},
		{"/kill-session", "end a session's shell and delete it (the current one too)"},
		{"/clear-history", "wipe a session's recorded scrollback (its log file), e.g. leaked secrets"},
		{"/history", "page a session's recorded scrollback in less (like git show)"},
		{"/detach-session", "detach back to the menu; the session keeps running (shown inside a session)"},
		{"/exit", "leave tm; every session keeps running"},
		{"/use-namespace", "switch namespace, or type a new name to create one (* shows all)"},
		{"/drop-namespace", "delete a namespace; its sessions move to the default one"},
		{"/rename-namespace", "rename a namespace"},
		{"/share-namespace", "share this namespace with another machine, rotate its address, or stop"},
		{"/connect", "add a namespace another machine shared, from its address"},
		{"/copy", "copy a file or folder to the machine of a connected namespace, or from it " +
			"(shown once one is connected)"},
		{"/status", "show how many sessions run and how much disk they use"},
		{"/service", "start the server at login, stop doing so, or see whether it does"},
		{"/stop-server", "stop tm's server and leave; sessions keep running, and tm starts it again"},
		{"/self-upgrade", "install tm's latest release, restart the server from it, and reopen tm"},
		{"/help", "show this help"},
	})

	version, repo := buildInfo()
	section("About", [][2]string{
		{"version", version},
		{"repo", repo},
	})

	return m.box("tm - help", []string{strings.TrimRight(b.String(), "\n")})
}

// buildInfo reports the module version and GitHub repo URL recorded in the
// binary at build time, via debug.ReadBuildInfo. Go stamps the version from the
// VCS tag for `go install`ed builds; a plain `go build` from a checkout reports
// "(devel)". The repo URL is derived from the main module path.
func buildInfo() (version, repo string) {
	version, repo = "unknown", "https://github.com/ysmood/tm"

	info, ok := debug.ReadBuildInfo()
	if !ok {
		return version, repo
	}

	if info.Main.Version != "" {
		version = info.Main.Version
	}

	if info.Main.Path != "" {
		repo = "https://" + info.Main.Path
	}

	return version, repo
}

// viewInput frames the active free-text prompt (naming a session, a custom line
// count) in the same box as the menu, its header carried in the top border.
func (m Model) viewInput() string {
	return m.headerBox([]string{m.inputView(m.input)})
}

type theme struct {
	dim     lipgloss.Style
	sel     lipgloss.Style
	cmd     lipgloss.Style
	key     lipgloss.Style
	desc    lipgloss.Style
	status  lipgloss.Style
	session lipgloss.Style
	item    lipgloss.Style
	box     lipgloss.Style
	online  lipgloss.Style
}

// styles builds the lipgloss styles once, on first render.
var styles = sync.OnceValue(func() theme {
	return theme{
		dim: lipgloss.NewStyle().Faint(true),
		sel: lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12")),
		cmd: lipgloss.NewStyle().Foreground(lipgloss.Color("245")),
		// A dimmer grey than cmd for the shortcut hints, so a key like "Ctrl-\"
		// recedes behind its command label (see pickerDelegate.Render).
		key: lipgloss.NewStyle().Foreground(lipgloss.Color("240")),
		// The grey of a row's secondary text (a session's directory): lighter than
		// key, since a path is read rather than glanced at, but well below the
		// white of the name it follows.
		desc:    lipgloss.NewStyle().Foreground(lipgloss.Color("245")),
		status:  lipgloss.NewStyle().Foreground(lipgloss.Color("11")),
		session: lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("10")),
		item:    lipgloss.NewStyle().Foreground(lipgloss.Color("15")),
		box:     lipgloss.NewStyle().Foreground(lipgloss.Color("240")),
		// The green of a machine that is connected (see remoteMark).
		online: lipgloss.NewStyle().Foreground(lipgloss.Color("10")),
	}
})
