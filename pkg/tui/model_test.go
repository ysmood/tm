package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/config"
	"github.com/ysmood/tm/pkg/proto"
	"github.com/ysmood/tm/pkg/server"
	"github.com/ysmood/tm/pkg/store"
)

// The fixtures these tests share. curID/curName are the session a menu is framed
// inside (see Model.WithCurrentSession) — its id is what the menu hides from the
// attach list and aims a kill or clear at, its name what the header shows. sessWeb
// and sessAPI are background sessions, named so that fuzzy-filtering between them
// is a realistic exercise of the picker. nsWork is a namespace other than the
// default one.
const (
	curID   = "cur"
	curName = "shell"
	sessWeb = "webserver"
	sessAPI = "api"
	nsWork  = "work"
	// nsDefault is the id (and name) of the default namespace every test store
	// starts with (see newStore).
	nsDefault = "default"
	// nsFar is a remote namespace, on host devbox.
	nsFar  = "far"
	devbox = "devbox"
)

// fakeAPI is the API a test menu talks to: the real server core over the test's
// store, with the requests that would start or signal processes stubbed out.
// kill and clear, when set, stand in for those two requests.
type fakeAPI struct {
	*server.Core

	kill  func(id string) error
	clear func(id string) error
	// server, when set, stands in for the server requests, which it is passed
	// the name of: "stop" or "restart".
	server func(req string) error
	// created, when set, is handed every session asked for.
	created func(proto.CreateSession)
	// far, when set, stands in for the directories of another machine (see
	// farMachine).
	far *farMachine
}

// farMachine is the directories of another machine, as its server says
// them, and the directories it was asked to list.
type farMachine struct {
	known proto.Dirs
	lists map[string]proto.DirList
	asked []string
}

func (f fakeAPI) KnownDirs(ns string) (proto.Dirs, error) {
	if f.far == nil {
		return f.Core.KnownDirs(ns)
	}

	return f.far.known, nil
}

func (f fakeAPI) ListDir(ns, dir string) (proto.DirList, error) {
	if f.far == nil {
		return f.Core.ListDir(ns, dir)
	}

	f.far.asked = append(f.far.asked, dir)

	l, ok := f.far.lists[dir]
	if !ok {
		return l, errors.New("no such directory: " + dir)
	}

	return l, nil
}

// The copy itself is app.Run's; these tests check what the menu asks for.
func (fakeAPI) Copy(proto.CopyReq) (*proto.Conn, proto.CopyStat, error) {
	return nil, proto.CopyStat{}, errors.New("not in a test")
}

func newAPI(st *store.Store) fakeAPI { return fakeAPI{Core: server.NewCore(st, "")} }

// withKill and withClear return the API with that request replaced by fn.
func (f fakeAPI) withKill(fn func(string) error) fakeAPI {
	f.kill = fn

	return f
}
func (f fakeAPI) withClear(fn func(string) error) fakeAPI {
	f.clear = fn

	return f
}

func (fakeAPI) ProposeName(string, string) (string, error) { return "default-name", nil }

// The sharing requests need a running server; these tests check the menu.
func (fakeAPI) ShareNamespace(string) (string, error)  { return "the-address", nil }
func (fakeAPI) RotateNamespace(string) (string, error) { return "a-new-address", nil }
func (fakeAPI) UnshareNamespace(string) error          { return nil }

// The server requests would stop or restart a server; these tests check the menu.
func (f fakeAPI) StopServer() error    { return f.serverReq("stop") }
func (f fakeAPI) RestartServer() error { return f.serverReq("restart") }

func (f fakeAPI) serverReq(req string) error {
	if f.server != nil {
		return f.server(req)
	}

	return nil
}

func (fakeAPI) Connect(string) (proto.Namespace, error) {
	return proto.Namespace{ID: nsFar, Name: nsFar, Remote: &proto.Remote{Host: devbox}}, nil
}

func (f fakeAPI) CreateSession(req proto.CreateSession) (proto.Session, error) {
	if f.created != nil {
		f.created(req)
	}

	return proto.Session{ID: "id", Namespace: req.NS}, nil
}

// Sessions skips the core's reaping: the test sessions have no worker to find.
func (f fakeAPI) Sessions(ns string) ([]proto.Session, error) { return f.Store().ListByNamespace(ns) }

func (f fakeAPI) KillSession(_, id string) error {
	if f.kill != nil {
		return f.kill(id)
	}

	return nil
}

func (f fakeAPI) ClearHistory(_, id string) error {
	if f.clear != nil {
		return f.clear(id)
	}

	return nil
}

// boom is a request that fails.
func boom(string) error { return errors.New("boom") }

// record is a request that notes the session it was asked about in ids.
func record(ids *[]string) func(string) error {
	return func(id string) error {
		*ids = append(*ids, id)

		return nil
	}
}

func newStore(g got.G, t *testing.T) *store.Store {
	p := config.Paths{Home: t.TempDir(), Runtime: t.TempDir()}
	g.E(p.EnsureDirs())

	st := store.New(p)
	g.E(st.SaveNamespace(store.Namespace{ID: nsDefault, Name: nsDefault, Default: true}))

	return st
}

// seedNamespace adds a local namespace whose id is its name, so a test can refer
// to it by either.
func seedNamespace(g got.G, st *store.Store, name string) {
	g.E(st.SaveNamespace(store.Namespace{ID: name, Name: name}))
}

func send(m Model, msg tea.Msg) Model {
	next, _ := m.Update(msg)

	return next.(Model)
}

func typeStr(m Model, s string) Model {
	for _, r := range s {
		m = send(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}

	return m
}

var (
	keyEnterMsg = tea.KeyPressMsg{Code: tea.KeyEnter}
	keyDownMsg  = tea.KeyPressMsg{Code: tea.KeyDown}
)

// ctrlKey builds a Ctrl-<code> key press, e.g. ctrlKey('t') stringifies to
// "ctrl+t" — the form the main-menu shortcuts match against.
func ctrlKey(code rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: code, Mod: tea.ModCtrl}
}

func has(list []string, v string) bool {
	return slices.Contains(list, v)
}

// sessionRows counts the session (non-command) rows currently in the menu.
func sessionRows(m Model) int {
	n := 0

	for _, it := range m.pick.all {
		if p, ok := it.payload.(menuPayload); ok && !p.isCmd {
			n++
		}
	}

	return n
}

// Launched from within a session, the menu header shows that session's name so
// the user can see they are nested; otherwise it shows no such hint.
func TestModelShowsCurrentSession(t *testing.T) {
	g := got.T(t)

	in := New(newAPI(newStore(g, t))).WithCurrentSession("", "", "my-work")
	g.Has(in.viewPick(), "session:") // the header label
	g.Has(in.viewPick(), "my-work")  // the session name

	out := New(newAPI(newStore(g, t)))
	g.Eq(out.curSession, "")
	g.True(!strings.Contains(out.viewPick(), "session:")) // only "namespace:" when not nested
}

// The session this tm is running inside is left out of the attach list — you are
// already attached to it — while other sessions still appear.
func TestModelHidesCurrentSessionFromList(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: curID, Name: curName, Namespace: nsDefault}))
	g.E(st.SaveSession(store.Session{ID: "oth", Name: "other", Namespace: nsDefault}))

	m := New(newAPI(st)).WithCurrentSession("", curID, curName)

	g.Eq(sessionRows(m), 1) // only the other session, not the one we are in

	var labels []string

	for _, it := range m.pick.all {
		if p, ok := it.payload.(menuPayload); ok && !p.isCmd {
			labels = append(labels, it.text)
		}
	}

	g.True(has(labels, "other"))
	g.True(!has(labels, curName))
}

// Inside a session, picking another session resolves to a switch (hand the
// current relay over) rather than an attach, and quits the menu. app.Run performs
// the handover after the menu tears down, so the menu records it but doesn't act.
func TestModelInSessionSwitchesInsteadOfNesting(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: "target", Name: "target", Namespace: nsDefault}))

	m := New(newAPI(st)).WithCurrentSession("", "", curName)

	// The cursor starts on the session: picking it resolves the menu in one press,
	// with no history chooser in between.
	next, cmd := m.Update(keyEnterMsg)
	g.NotNil(cmd)

	final := next.(Model)
	g.True(final.quit)

	_, isQuit := cmd().(tea.QuitMsg)
	g.True(isQuit)

	res := final.Result()
	g.Eq(res.Action, ActionSwitch)
	g.Eq(res.ID, "target")
}

// Not inside a session, picking one resolves to an attach (run the relay on this
// terminal), and quits the menu for app.Run to carry out.
func TestModelNotInSessionAttaches(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: "sid", Name: "solo", Namespace: nsDefault}))

	m := New(newAPI(st))

	// The cursor starts on the session: one press attaches, no history chooser.
	next, cmd := m.Update(keyEnterMsg)
	g.NotNil(cmd)

	final := next.(Model)
	g.True(final.quit)

	res := final.Result()
	g.Eq(res.Action, ActionAttach)
	g.Eq(res.ID, "sid")
}

// Creating a new session spawns it and attaches in one step: the menu quits
// straight from the name prompt with no intermediate "starting…" frame.
func TestModelNewSessionAttachesImmediately(t *testing.T) {
	g := got.T(t)
	m := New(newAPI(newStore(g, t)))

	m = send(m, keyEnterMsg) // empty store: cursor sits on /new-session -> directory picker
	g.Eq(m.pickFor, pickNewSessionDir)

	m = send(m, keyEnterMsg) // the default directory -> name prompt
	g.Eq(m.mode, modeInput)

	next, cmd := m.Update(keyEnterMsg) // submit the default name
	final := next.(Model)

	g.True(final.quit)
	g.NotNil(cmd)

	res := final.Result()
	g.Eq(res.Action, ActionAttach)
	g.Eq(res.ID, "id") // fakeAPI.CreateSession
}

// /rename-session picks a session, prefills its name, and writes the new one to
// the store. The session keeps running — the menu just returns to the main list,
// which now shows the new name — and the rename is printed above the menu, where
// it stays in the scrollback.
func TestModelRenameSession(t *testing.T) {
	const id, before, after = "r1", "alpha", "alpha-2"

	g := got.T(t)
	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: id, Name: before, Namespace: nsDefault}))

	m := New(newAPI(st))

	m = typeStr(m, "rs")
	m = send(m, keyEnterMsg) // /rename-session -> the session chooser
	g.Eq(m.pickFor, pickRenameSession)

	m = send(m, keyEnterMsg) // the only session
	g.Eq(m.mode, modeInput)
	g.Eq(m.inputPurpose, inputRenameSession)
	g.Eq(m.input.Value(), before) // prefilled with the current name

	m = typeStr(m, "-2")

	next, cmd := m.Update(keyEnterMsg)
	m = next.(Model)

	g.Eq(m.mode, modePick)
	g.Eq(m.pickFor, pickMenu)
	g.True(!m.quit) // renaming never attaches or leaves the menu
	g.Eq(mustGet(g, st, id).Name, after)

	// The notice names both sides of the change; tea.Println carries it into the
	// scrollback above the picker.
	g.NotNil(cmd)
	printed := printedLine(cmd)
	g.Has(printed, "renamed session")
	g.Has(printed, before)
	g.Has(printed, after)

	m = send(m, tea.WindowSizeMsg{Width: 80, Height: 24})
	g.Has(m.View().Content, after)
}

// printedLine renders the message a tea.Println command carries, so tests can
// assert on what the menu printed above itself (the message type is unexported by
// Bubble Tea, so it is matched as text).
func printedLine(cmd tea.Cmd) string {
	return fmt.Sprintf("%v", cmd())
}

// Submitting the name a session already has is not a rename: nothing is printed.
func TestModelRenameSessionUnchangedPrintsNothing(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: "u1", Name: "epsilon", Namespace: nsDefault}))

	m := New(newAPI(st))
	m = send(typeStr(m, "rs"), keyEnterMsg)
	m = send(m, keyEnterMsg) // the only session -> the prompt, prefilled with its name
	g.Eq(m.mode, modeInput)

	next, cmd := m.Update(keyEnterMsg) // submit it unchanged
	m = next.(Model)

	g.Eq(m.pickFor, pickMenu)
	g.Nil(cmd)
}

// The rename chooser keeps the session this tm is running inside — the main menu
// hides it, but renaming the session you are in is the common case — and the
// header follows the new name.
func TestModelRenameCurrentSession(t *testing.T) {
	const id, before, after = "c1", "beta", "beta!"

	g := got.T(t)
	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: id, Name: before, Namespace: nsDefault}))

	m := New(newAPI(st)).WithCurrentSession("", id, before)
	g.Eq(sessionRows(m), 0) // hidden from the attach list

	m = typeStr(m, "rs")
	m = send(m, keyEnterMsg)
	g.Eq(m.pickFor, pickRenameSession)
	g.Len(m.pick.all, 1)                  // but listed here...
	g.Eq(m.pick.all[0].hint, currentHint) // ...marked as the session you are in

	m = send(m, keyEnterMsg)
	m = typeStr(m, "!")
	m = send(m, keyEnterMsg)

	g.Eq(mustGet(g, st, id).Name, after)
	g.Eq(m.curSession, after) // the header hint follows the rename
	g.Has(m.headerTitle(), after)
}

// A name another session in the namespace already holds is rejected: the prompt
// stays open with the typed text intact, the reason shown in the header, and the
// store is untouched.
func TestModelRenameSessionCollision(t *testing.T) {
	const id, keep, taken = "x1", "gamma", "delta"

	g := got.T(t)
	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: id, Name: keep, Namespace: nsDefault}))
	g.E(st.SaveSession(store.Session{ID: "x2", Name: taken, Namespace: nsDefault}))

	m := New(newAPI(st))
	m = send(typeStr(m, "rs"), keyEnterMsg)
	m = send(typeStr(m, keep), keyEnterMsg) // filter the chooser down to the session to rename

	m.input.SetValue(taken) // the name its sibling x2 holds
	m = send(m, keyEnterMsg)

	g.Eq(m.mode, modeInput) // still on the prompt, ready to be edited
	g.Eq(m.input.Value(), taken)
	g.Has(m.headerTitle(), "already in use")
	g.Eq(mustGet(g, st, id).Name, keep)

	// esc backs out to the main menu without renaming.
	m = send(m, tea.KeyPressMsg{Code: tea.KeyEscape})
	g.Eq(m.pickFor, pickMenu)
	g.Eq(mustGet(g, st, id).Name, keep)
}

// Of two sessions that share a name, the one renamed is named by the start of its
// id in the notice, and submitting the name it already has says nothing.
func TestModelRenameSameNameSession(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: "aaaa1", Name: "dup", Namespace: nsDefault}))
	g.E(st.SaveSession(store.Session{ID: "bbbb1", Name: "dup", Namespace: nsDefault}))

	rename := func(m Model, to string) Model {
		m = send(typeStr(m, "rs"), keyEnterMsg)
		m = send(typeStr(m, "dup (bbbb)"), keyEnterMsg)
		g.Eq(m.input.Value(), "dup") // the prompt starts from the bare name

		m.input.SetValue(to)

		return send(m, keyEnterMsg)
	}

	m := rename(New(newAPI(st)), "dup")
	g.Len(m.Notices(), 0)

	m = rename(m, "solo")

	g.Eq(mustGet(g, st, "bbbb1").Name, "solo")
	g.Len(m.Notices(), 1)
	g.Has(m.Notices()[0], "dup (bbbb)")
	g.Has(m.Notices()[0], "solo")
}

// With no sessions to rename the command says so instead of opening an empty
// chooser.
func TestModelRenameSessionNoSessions(t *testing.T) {
	g := got.T(t)
	m := New(newAPI(newStore(g, t)))

	m = send(typeStr(m, "rs"), keyEnterMsg)
	g.Eq(m.pickFor, pickMenu)
	g.Has(m.headerTitle(), "no sessions to rename")
}

// /kill-session picks a session and ends it: the controller kills it, the menu
// returns to the main list — which no longer shows it — and the kill is printed
// above the menu, where it stays in the scrollback.
func TestModelKillSession(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: "k1", Name: "doomed", Namespace: nsDefault}))

	m := New(newAPI(st).withKill(st.DeleteSession))

	m = typeStr(m, "ks")
	m = send(m, keyEnterMsg) // /kill-session -> the session chooser
	g.Eq(m.pickFor, pickKillSession)

	next, cmd := m.Update(keyEnterMsg) // the only session
	m = next.(Model)

	g.Eq(m.mode, modePick)
	g.Eq(m.pickFor, pickMenu)
	g.True(!m.quit) // killing never attaches or leaves the menu

	_, err := st.GetSession("k1")
	g.Err(err)
	g.Eq(sessionRows(m), 0) // the rebuilt list no longer shows it

	// The notice names the killed session; tea.Println carries it into the
	// scrollback above the picker.
	g.NotNil(cmd)
	printed := printedLine(cmd)
	g.Has(printed, "killed session")
	g.Has(printed, "doomed")

	// And it is recorded, so a menu opened over a session can move it above the
	// shell's prompt where it stays visible (see Model.Notices).
	g.Len(m.Notices(), 1)
	g.Has(m.Notices()[0], "killed session")
}

// The kill chooser keeps the session this tm is running inside — marked
// "current" — and selecting it resolves to ActionKillCurrent instead of killing
// inline: ending the current session takes the screen with it, so app.Run tears
// the relay down around the kill. Other sessions still kill inline (the menu
// stays open).
func TestModelKillCurrentSession(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: curID, Name: curName, Namespace: nsDefault}))
	g.E(st.SaveSession(store.Session{ID: "oth", Name: "other", Namespace: nsDefault}))

	m := New(newAPI(st)).WithCurrentSession("", curID, curName)
	m = send(typeStr(m, "ks"), keyEnterMsg)

	g.Eq(m.pickFor, pickKillSession)
	g.Len(m.pick.all, 2) // both listed, the current one marked

	var curHint string

	for _, it := range m.pick.all {
		if p, ok := it.payload.(sessPayload); ok && p.id == curID {
			curHint = it.hint
		}
	}

	g.Eq(curHint, currentHint)

	// Filter down to the current session and select it: the menu quits with
	// ActionKillCurrent for app.Run to carry out — nothing is killed inline.
	m = typeStr(m, curName)

	next, cmd := m.Update(keyEnterMsg)
	final := next.(Model)

	g.True(final.quit)
	g.Eq(final.Result().Action, ActionKillCurrent)
	g.Eq(final.Result().ID, curID)
	g.NotNil(cmd)

	_, isQuit := cmd().(tea.QuitMsg)
	g.True(isQuit)

	// The store is untouched: the kill happens after the relay teardown.
	_, err := st.GetSession(curID)
	g.E(err)
}

// With no sessions in the namespace the command says so instead of opening an
// empty chooser; the current session alone is enough to open it (killing the
// session you are inside is supported).
func TestModelKillSessionNoSessions(t *testing.T) {
	g := got.T(t)

	m := send(typeStr(New(newAPI(newStore(g, t))), "ks"), keyEnterMsg)
	g.Eq(m.pickFor, pickMenu)
	g.Has(m.headerTitle(), "no sessions to kill")

	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: curID, Name: curName, Namespace: nsDefault}))

	in := send(typeStr(New(newAPI(st)).WithCurrentSession("", curID, curName), "ks"), keyEnterMsg)
	g.Eq(in.pickFor, pickKillSession)
	g.Len(in.pick.all, 1)
}

// A failed kill returns to the main menu with the reason in the header; the
// session, still running, stays in the list.
func TestModelKillSessionError(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: "k1", Name: "sturdy", Namespace: nsDefault}))

	m := New(newAPI(st).withKill(boom))
	m = send(typeStr(m, "ks"), keyEnterMsg)

	next, cmd := m.Update(keyEnterMsg) // the only session
	m = next.(Model)

	g.Nil(cmd) // nothing printed: nothing happened
	g.Eq(m.pickFor, pickMenu)
	g.Has(m.headerTitle(), "failed to kill session: boom")
	g.Eq(sessionRows(m), 1)
}

// /clear-history picks a session and wipes its recorded scrollback: the
// controller clears it, the session stays running (and listed), and the wipe is
// printed above the menu, where it stays in the scrollback.
func TestModelClearHistory(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: "h1", Name: "leaky", Namespace: nsDefault}))

	var cleared []string

	m := New(newAPI(st).withClear(record(&cleared)))

	m = typeStr(m, "ch")
	m = send(m, keyEnterMsg) // /clear-history -> the session chooser
	g.Eq(m.pickFor, pickClearHistory)

	next, cmd := m.Update(keyEnterMsg) // the only session
	m = next.(Model)

	g.Eq(m.mode, modePick)
	g.Eq(m.pickFor, pickMenu)
	g.True(!m.quit) // clearing never attaches or leaves the menu
	g.Eq(cleared, []string{"h1"})

	// The session survives the clear and stays in the list.
	_, err := st.GetSession("h1")
	g.E(err)
	g.Eq(sessionRows(m), 1)

	// The notice names the cleared session; tea.Println carries it into the
	// scrollback above the picker.
	g.NotNil(cmd)
	printed := printedLine(cmd)
	g.Has(printed, "cleared history of session")
	g.Has(printed, "leaky")

	// And it is recorded, so a menu opened over a session can move it above the
	// shell's prompt where it stays visible (see Model.Notices).
	g.Len(m.Notices(), 1)
	g.Has(m.Notices()[0], "cleared history of session")
}

// The clear chooser keeps the session this tm is running inside — marked
// "current" — and clearing it works inline like any other session: unlike a
// kill, a clear disturbs nothing on screen, so the menu just stays open.
func TestModelClearHistoryCurrentSession(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: curID, Name: curName, Namespace: nsDefault}))

	var cleared []string

	m := New(newAPI(st).withClear(record(&cleared))).WithCurrentSession("", curID, curName)
	m = send(typeStr(m, "ch"), keyEnterMsg)

	g.Eq(m.pickFor, pickClearHistory)
	g.Len(m.pick.all, 1) // the current session is listed, marked

	var curHint string

	for _, it := range m.pick.all {
		if p, ok := it.payload.(sessPayload); ok && p.id == curID {
			curHint = it.hint
		}
	}

	g.Eq(curHint, currentHint)

	next, cmd := m.Update(keyEnterMsg)
	m = next.(Model)

	g.True(!m.quit) // handled inline: nothing is torn down
	g.Eq(m.pickFor, pickMenu)
	g.Eq(cleared, []string{curID})
	g.NotNil(cmd)
	g.Has(printedLine(cmd), "cleared history of session")
}

// A failed clear returns to the main menu with the reason in the header.
func TestModelClearHistoryError(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: "h1", Name: "sturdy", Namespace: nsDefault}))

	m := New(newAPI(st).withClear(boom))
	m = send(typeStr(m, "ch"), keyEnterMsg)

	next, cmd := m.Update(keyEnterMsg) // the only session
	m = next.(Model)

	g.Nil(cmd) // nothing printed: nothing happened
	g.Eq(m.pickFor, pickMenu)
	g.Has(m.headerTitle(), "failed to clear history: boom")
}

// With no sessions in the namespace the command says so instead of opening an
// empty chooser.
func TestModelClearHistoryNoSessions(t *testing.T) {
	g := got.T(t)

	m := send(typeStr(New(newAPI(newStore(g, t))), "ch"), keyEnterMsg)
	g.Eq(m.pickFor, pickMenu)
	g.Has(m.headerTitle(), "no sessions to clear")
}

// /history picks a session and resolves to ActionHistory so app.Run can page
// its recorded scrollback in less once the menu has torn down. Unlike a clear it
// quits the menu (the pager needs the whole terminal) and touches no controller.
func TestModelHistory(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: "h1", Name: "past", Namespace: nsDefault}))

	m := New(newAPI(st))

	m = typeStr(m, "/history")
	m = send(m, keyEnterMsg) // /history -> the session chooser
	g.Eq(m.pickFor, pickHistory)

	next, cmd := m.Update(keyEnterMsg) // the only session
	m = next.(Model)

	// It quits with the pick recorded; app.Run pages h1's log after teardown.
	g.True(m.quit)
	g.NotNil(cmd)
	g.Eq(m.Result(), Result{Action: ActionHistory, NS: nsDefault, ID: "h1"})
}

// The history chooser keeps the session this tm is running inside, marked
// "current", since paging your own session's scrollback is a common case.
func TestModelHistoryCurrentSession(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: curID, Name: curName, Namespace: nsDefault}))

	m := New(newAPI(st)).WithCurrentSession("", curID, curName)
	m = send(typeStr(m, "/history"), keyEnterMsg)

	g.Eq(m.pickFor, pickHistory)
	g.Len(m.pick.all, 1) // the current session is listed, marked

	it := m.pick.all[0]
	_, ok := it.payload.(sessPayload)
	g.True(ok)
	g.Eq(it.hint, currentHint)
}

// With no sessions in the namespace /history says so instead of opening an
// empty chooser.
func TestModelHistoryNoSessions(t *testing.T) {
	g := got.T(t)

	m := send(typeStr(New(newAPI(newStore(g, t))), "/history"), keyEnterMsg)
	g.Eq(m.pickFor, pickMenu)
	g.Has(m.headerTitle(), "no sessions to view")
}

func mustGet(g got.G, st *store.Store, id string) store.Session {
	s, err := st.GetSession(id)
	g.E(err)

	return s
}

// Selecting /detach-session from a menu framed inside a session quits it via
// ActionDetach; app.Run then returns to the top-level menu (the session keeps
// running). The dedicated action lets a menu opened mid-session with Ctrl-\
// tell "detach to the menu" apart from a plain esc, which resumes the session.
func TestModelDetachSessionQuits(t *testing.T) {
	g := got.T(t)
	m := New(newAPI(newStore(g, t))).WithCurrentSession("", curID, curName)

	m = typeStr(m, "ds")
	next, cmd := m.Update(keyEnterMsg)

	final := next.(Model)
	g.True(final.quit)
	g.Eq(final.Result().Action, ActionDetach)
	g.NotNil(cmd)
	_, ok := cmd().(tea.QuitMsg)
	g.True(ok)
}

// The top-level menu offers no /detach-session — there is no session to detach
// from, and leaving tm is /exit's job — while a menu framed inside a session
// keeps the row.
func TestModelDetachHiddenAtTopLevel(t *testing.T) {
	g := got.T(t)

	top := send(New(newAPI(newStore(g, t))), tea.WindowSizeMsg{Width: 80, Height: 24})
	g.True(!strings.Contains(top.View().Content, "/detach-session"))

	in := send(New(newAPI(newStore(g, t))).WithCurrentSession("", curID, curName),
		tea.WindowSizeMsg{Width: 80, Height: 24})
	g.Has(in.View().Content, "/detach-session")
}

// /exit leaves tm from anywhere via ActionExit, selected from the list. Unlike
// ActionNone (esc/Ctrl-C/Ctrl-D) it exits even from a menu opened over a session,
// where those keys resume instead.
func TestModelExitCommand(t *testing.T) {
	g := got.T(t)

	// Fuzzy-select /exit from the list.
	m := typeStr(New(newAPI(newStore(g, t))), "exit")
	next, cmd := m.Update(keyEnterMsg)

	final := next.(Model)
	g.True(final.quit)
	g.Eq(final.Result().Action, ActionExit)
	g.NotNil(cmd)
	_, ok := cmd().(tea.QuitMsg)
	g.True(ok)
}

// Ctrl-D is the terminal EOF (VEOF), not a shortcut: on an empty filter it ends
// the menu exactly like esc — quitting from the main menu (app.Run then leaves
// tm) — but with a query typed it does nothing.
func TestModelCtrlDIsEOF(t *testing.T) {
	g := got.T(t)

	// Empty filter, top level: Ctrl-D quits with ActionNone, just like esc.
	top := send(New(newAPI(newStore(g, t))), ctrlKey('d'))
	g.True(top.quit)
	g.Eq(top.Result().Action, ActionNone)

	// A query is typed: Ctrl-D is a no-op — the menu stays and the text is intact.
	typed := typeStr(New(newAPI(newStore(g, t))), "ne")
	after := send(typed, ctrlKey('d'))
	g.True(!after.quit)
	g.Eq(after.pick.input.Value(), "ne")

	// In a sub-picker, empty Ctrl-D backs out to the main menu, like esc.
	sub := send(typeStr(New(newAPI(newStore(g, t))), "un"), keyEnterMsg)
	g.Eq(sub.pickFor, pickUseNamespace)
	sub = send(sub, ctrlKey('d'))
	g.Eq(sub.pickFor, pickMenu)
	g.True(!sub.quit)
}

// /exit's hint reacts to the filter: on an empty query Ctrl-\, esc and Ctrl-D
// (EOF) all end the menu, so all are shown; once a query is typed Ctrl-D is a
// no-op, so Ctrl-\ and esc remain. Opened over a session, esc/Ctrl-D resume and
// Ctrl-\ belongs to /detach-session, so no hint at all.
func TestModelExitHintReactive(t *testing.T) {
	g := got.T(t)

	// Empty top-level filter: all three keys advertised.
	m := send(New(newAPI(newStore(g, t))), tea.WindowSizeMsg{Width: 80, Height: 24})
	g.Has(m.View().Content, "Ctrl-\\, esc or Ctrl-D")

	// Typing hides Ctrl-D's EOF, leaving Ctrl-\ and esc on the /exit row.
	m = typeStr(m, "exit")
	v := m.View().Content
	g.Has(v, "/exit")
	g.Has(v, "Ctrl-\\ or esc")
	g.True(!strings.Contains(v, "Ctrl-D"))

	// Deleting back to an empty filter restores all three.
	m = send(m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	m = send(m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	m = send(m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	m = send(m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	g.Has(m.View().Content, "Ctrl-\\, esc or Ctrl-D")

	// Opened over a session, esc and Ctrl-D resume, so /exit shows no key hint.
	inSess := send(
		New(newAPI(newStore(g, t))).WithCurrentSession("", curID, curName),
		tea.WindowSizeMsg{Width: 80, Height: 24},
	).View().Content
	g.Has(inSess, "/exit")
	g.True(!strings.Contains(inSess, "esc"))
	g.True(!strings.Contains(inSess, "Ctrl-D"))
}

// The main menu carries direct shortcuts: Ctrl-\ runs /detach-session (or
// /exit at the top level, where there is nothing to detach from), Ctrl-T runs
// /new-session and Ctrl-G runs /use-namespace, so the common commands are one
// keystroke away without moving the cursor onto them.
func TestModelCommandShortcuts(t *testing.T) {
	g := got.T(t)

	// Ctrl-\ at the top level leaves tm like selecting /exit — the binding the
	// menu advertises on that row, since /detach-session is not offered there.
	top := send(New(newAPI(newStore(g, t))), ctrlKey('\\'))
	g.True(top.quit)
	g.Eq(top.Result().Action, ActionExit)

	// Inside a session Ctrl-\ detaches (like selecting /detach-session).
	detach := send(New(newAPI(newStore(g, t))).WithCurrentSession("", curID, curName), ctrlKey('\\'))
	g.True(detach.quit)
	g.Eq(detach.Result().Action, ActionDetach)

	// Ctrl-T opens /new-session, at its first step: where the session starts.
	newSess := send(New(newAPI(newStore(g, t))), ctrlKey('t'))
	g.Eq(newSess.mode, modePick)
	g.Eq(newSess.pickFor, pickNewSessionDir)

	// Ctrl-G opens the namespace picker in "use" mode.
	useNs := send(New(newAPI(newStore(g, t))), ctrlKey('g'))
	g.Eq(useNs.mode, modePick)
	g.Eq(useNs.pickFor, pickUseNamespace)
}

// The shortcuts are scoped to the main menu: inside a sub-picker (here the
// namespace chooser) Ctrl-\ is not a detach — it falls through to the picker, so
// the menu stays put instead of quitting tm.
func TestModelShortcutsMainMenuOnly(t *testing.T) {
	g := got.T(t)
	m := New(newAPI(newStore(g, t)))

	m = typeStr(m, "un")
	m = send(m, keyEnterMsg) // into the /use-namespace sub-picker
	g.Eq(m.pickFor, pickUseNamespace)

	m = send(m, ctrlKey('\\')) // Ctrl-\ here must not detach
	g.True(!m.quit)
	g.Eq(m.pickFor, pickUseNamespace)
}

// Each shortcut command shows its key hint beside the label on the main menu.
// At the top level /detach-session is hidden, so Ctrl-\ is advertised on
// /exit; inside a session it sits on the /detach-session row.
func TestModelShortcutHintsRendered(t *testing.T) {
	g := got.T(t)
	m := send(New(newAPI(newStore(g, t))), tea.WindowSizeMsg{Width: 80, Height: 24})

	v := m.View().Content
	g.Has(v, "Ctrl-T")  // /new-session
	g.Has(v, "Ctrl-\\") // /exit (top level: Ctrl-\, esc or Ctrl-D)
	g.Has(v, "Ctrl-G")  // /use-namespace

	in := send(New(newAPI(newStore(g, t))).WithCurrentSession("", curID, curName),
		tea.WindowSizeMsg{Width: 80, Height: 24})
	g.Has(in.View().Content, "Ctrl-\\") // /detach-session
}

// Every command row says what it does after its name, dimmed, the
// descriptions lined up in a column whatever the name's length.
func TestModelCommandBriefs(t *testing.T) {
	g := got.T(t)
	m := send(New(newAPI(newStore(g, t))), tea.WindowSizeMsg{Width: 80, Height: 24})

	v := m.View().Content
	dim := styles().dim

	g.Has(v, dim.Render("start a new session"))
	g.Has(v, dim.Render("rename a namespace"))

	plain := ansi.Strip(v)
	col := func(label, brief string) int {
		row := rowOf(g, plain, label)

		return strings.Index(row, brief) - strings.Index(row, label)
	}

	g.Eq(col("/new-session", "start a new session"), col("/rename-namespace", "rename a namespace"))

	// The description isn't matched: typing words of it surfaces nothing.
	m = typeStr(m, "scrollback")
	g.Len(m.pick.list.Items(), 0)
}

// The focused row's shortcut highlights with the row: its hint renders in the
// selection style, while other rows' hints stay in the dim key style. Moving the
// cursor flips which hint is highlighted. Framed inside a session, since that is
// where the /detach-session row (and its Ctrl-\ hint) exists.
func TestModelShortcutHintHighlightsOnFocus(t *testing.T) {
	g := got.T(t)
	th := styles()
	m := send(New(newAPI(newStore(g, t))).WithCurrentSession("", curID, curName), tea.WindowSizeMsg{Width: 80, Height: 24})

	// The cursor starts on /new-session, so its Ctrl-T is highlighted while
	// /detach-session's Ctrl-\ stays dim.
	v := m.View().Content
	g.Has(v, th.sel.Render("Ctrl-T"))
	g.Has(v, th.key.Render(`Ctrl-\`))

	// Down past /rename-session, /kill-session, /clear-history and /history
	// onto /detach-session: now its Ctrl-\ is highlighted and Ctrl-T is dim.
	v = send(send(send(send(send(m, keyDownMsg), keyDownMsg), keyDownMsg), keyDownMsg), keyDownMsg).View().Content
	g.Has(v, th.sel.Render(`Ctrl-\`))
	g.Has(v, th.key.Render("Ctrl-T"))
}

// Selecting /help quits the menu with the detailed help as the page to show,
// which app.Run pages in less (see ActionPage) — it can be taller than the
// terminal. The key hints live there rather than cluttering every frame.
func TestModelHelpPage(t *testing.T) {
	g := got.T(t)
	m := New(newAPI(newStore(g, t)))

	m = typeStr(m, "help") // only /help fuzzy-matches "help"
	m = send(m, keyEnterMsg)
	g.Eq(m.Result().Action, ActionPage)
	g.True(m.quit)

	p := m.Result().Page
	g.Has(p, "tm - help")
	g.Has(p, "/new-session")
	g.False(strings.Contains(p, "press any key")) // less is quit with q
}

// Typing just "h" opens /help — ahead of /clear-history, and of a session
// whose name starts with "h".
func TestModelHOpensHelp(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: "s1", Name: "hello", Namespace: nsDefault}))

	m := send(typeStr(New(newAPI(st)), "h"), keyEnterMsg)
	g.Eq(m.Result().Action, ActionPage)
	g.Has(m.Result().Page, "tm - help")
}

// /use-namespace also creates: typing a name no namespace has yet surfaces a
// create row that makes it and switches to it.
func TestModelCreateNamespace(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	m := New(newAPI(st))

	m = typeStr(m, "un")
	m = send(m, keyEnterMsg) // select /use-namespace -> namespace picker
	g.Eq(m.pickFor, pickUseNamespace)

	// "work" matches no existing namespace, so the only row is "/new-namespace
	// work"; select it to create and switch.
	m = typeStr(m, nsWork)
	g.Has(m.View().Content, "/new-namespace work")

	m = send(m, keyEnterMsg)
	g.Eq(m.nsLabel(m.ns), nsWork)

	ns, err := st.GetNamespace(m.ns)
	g.E(err)
	g.Eq(ns.Name, nsWork)
}

// Typing "un" then choosing a namespace switches the active filter to it, and
// remembers it for the next tm.
func TestModelUseNamespace(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	seedNamespace(g, st, nsWork)

	var saved []string

	m := New(newAPI(st)).WithSaveNamespace(func(ns string) { saved = append(saved, ns) })

	m = typeStr(m, "un")
	m = send(m, keyEnterMsg) // select /use-namespace -> namespace picker
	g.Eq(m.mode, modePick)
	g.Eq(m.pickFor, pickUseNamespace)

	// Choices are: "*", "default", "work" — move to "work".
	m = send(m, keyDownMsg)
	m = send(m, keyDownMsg)
	m = send(m, keyEnterMsg)
	g.Eq(m.ns, nsWork)
	g.Eq(m.Namespace(), nsWork)
	g.Eq(saved, []string{nsWork})
	g.Eq(ansi.Strip(m.headerTitle()), "namespace: work") // named once, no status repeating it
}

// A menu opened in a namespace that is gone — dropped since it was remembered
// — opens in the default one instead; "*" is no namespace, but is always there.
func TestModelWithNamespaceGone(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)

	g.Eq(New(newAPI(st)).WithNamespace("gone").Namespace(), nsDefault)
	g.Eq(New(newAPI(st)).WithNamespace(proto.AllNamespaces).Namespace(), proto.AllNamespaces)
}

// Dropping a namespace reassigns its sessions to default and resets the view.
func TestModelDropNamespace(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	seedNamespace(g, st, nsWork)
	g.E(st.SaveSession(store.Session{ID: "s1", Name: "s1", Namespace: nsWork}))

	var saved []string

	m := New(newAPI(st)).WithSaveNamespace(func(ns string) { saved = append(saved, ns) })
	m.ns = nsWork

	m = typeStr(m, "dn")
	m = send(m, keyEnterMsg) // select /drop-namespace -> namespace picker
	g.Eq(m.mode, modePick)
	g.Eq(m.pickFor, pickDropNamespace)

	// Choices exclude default; "work" is the only one.
	m = send(m, keyEnterMsg)
	g.Eq(m.ns, nsDefault)
	g.Eq(saved, []string{nsDefault}) // the next tm opens in default, not in work

	s1, err := st.GetSession("s1")
	g.E(err)
	g.Eq(s1.Namespace, nsDefault)
}

// /rename-namespace picks a namespace, then edits its name. The id stays, so
// the sessions in it stay too; a name another namespace holds is refused with
// the prompt left open.
func TestModelRenameNamespace(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	seedNamespace(g, st, nsWork)
	seedNamespace(g, st, "play")
	g.E(st.SaveSession(store.Session{ID: "s1", Name: "s1", Namespace: nsWork}))

	m := New(newAPI(st))
	m = send(typeStr(m, "rn"), keyEnterMsg)
	g.Eq(m.pickFor, pickRenameNamespace)

	m = send(typeStr(m, nsWork), keyEnterMsg)
	g.Eq(m.mode, modeInput)
	g.Eq(m.input.Value(), nsWork) // prefilled with the current name

	m.input.SetValue("play")
	m = send(m, keyEnterMsg)
	g.Eq(m.mode, modeInput) // taken: the prompt stays open
	g.Has(m.status, "already in use")

	m.input.SetValue("job")
	m = send(m, keyEnterMsg)
	g.Eq(m.mode, modePick)
	g.Has(m.status, "work -> job")

	ns, err := st.GetNamespace(nsWork)
	g.E(err)
	g.Eq(ns.Name, "job")

	s1, err := st.GetSession("s1")
	g.E(err)
	g.Eq(s1.Namespace, nsWork)
}

// /share-namespace offers to share the namespace the menu is in, then shows its
// address; once shared, it offers to show, rotate or stop sharing it.
func TestModelShareNamespace(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)

	m := send(New(newAPI(st)), tea.WindowSizeMsg{Width: 100, Height: 40})
	m = send(typeStr(m, "/share"), keyEnterMsg)
	g.Eq(m.pickFor, pickShare)
	g.Len(m.pick.all, 1) // not shared yet: only "share"

	next, cmd := m.Update(keyEnterMsg)
	m = next.(Model)
	g.Eq(m.address, "the-address")
	g.NotNil(cmd) // the address page, run with the terminal to itself
	g.Eq(m.mode, modePick)
	g.Eq(m.pickFor, pickMenu) // where it returns to

	// The page shows the address alone on its line, to copy as it is, in the
	// alternate screen; any key closes it.
	var out strings.Builder

	page := m.addressPage(m.address)
	page.SetStdin(strings.NewReader("q"))
	page.SetStdout(&out)
	g.E(page.Run())
	g.Has(out.String(), "\r\n\r\nthe-address\r\n\r\n")
	g.Has(out.String(), "\x1b[?1049h")
	g.Has(out.String(), "Keep the address private")
	g.Has(out.String(), "The window has closed") // the fake namespace lets no machine in
	g.False(strings.Contains(out.String(), "+-"))

	ns, err := st.GetNamespace(nsDefault)
	g.E(err)

	ns.Shared = true
	g.E(st.SaveNamespace(ns))

	m = send(typeStr(New(newAPI(st)), "/share"), keyEnterMsg)
	g.Len(m.pick.all, 3) // show, rotate, stop

	m = send(send(m, keyDownMsg), keyEnterMsg) // rotate
	g.Eq(m.address, "a-new-address")

	// The "*" view is no namespace to share.
	all := send(typeStr(New(newAPI(st)).WithNamespace(proto.AllNamespaces), "/share"), keyEnterMsg)
	g.Eq(all.pickFor, pickMenu)
	g.Has(all.status, "pick a namespace")
}

// /connect takes a pasted address and switches to the namespace it adds.
func TestModelConnect(t *testing.T) {
	g := got.T(t)

	m := send(typeStr(New(newAPI(newStore(g, t))), "/connect"), keyEnterMsg)
	g.Eq(m.mode, modeInput)

	m = send(m, keyEnterMsg) // nothing pasted: the prompt stays
	g.Eq(m.mode, modeInput)

	// Connecting runs in the background, the prompt saying so meanwhile.
	next, cmd := typeStr(m, "addr").Update(keyEnterMsg)
	m = next.(Model)
	g.Eq(m.mode, modeInput)
	g.Eq(m.status, "connecting...")
	g.NotNil(cmd)

	m = send(m, cmd())
	g.Eq(m.mode, modePick)
	g.Eq(m.ns, nsFar)
	g.Has(m.status, "connected to")
	g.Has(m.status, devbox)
}

// A paste (Cmd-V) arrives as one PasteMsg, not as key presses: it lands in the
// picker's filter, narrowing the list, and in a prompt — with its line breaks
// dropped, since both inputs are a single line.
func TestModelPaste(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: "s1", Name: "alpha", Namespace: nsDefault}))
	g.E(st.SaveSession(store.Session{ID: "s2", Name: "beta", Namespace: nsDefault}))

	m := send(New(newAPI(st)), tea.PasteMsg{Content: "beta\n"})
	g.Eq(m.pick.input.Value(), "beta")

	it, ok := m.pick.selected()
	g.True(ok)
	g.Eq(it.text, "beta")

	m = send(typeStr(New(newAPI(st)), "/connect"), keyEnterMsg)
	m = send(m, tea.PasteMsg{Content: "tm1-abc\r\ndef\n"})
	g.Eq(m.input.Value(), "tm1-abcdef")
}

// Ctrl-V, which most Linux terminals send to the app instead of pasting, reads
// the clipboard and pastes it like a terminal paste; a failed read says why.
func TestModelCtrlVPastesClipboard(t *testing.T) {
	g := got.T(t)

	m := New(newAPI(newStore(g, t)))
	m.clipboard = func() (string, error) { return "tm1-addr\r\n", nil }

	m = send(typeStr(m, "/connect"), keyEnterMsg)
	next, cmd := m.Update(ctrlKey('v'))
	g.NotNil(cmd)

	m = send(next.(Model), cmd())
	g.Eq(m.input.Value(), "tm1-addr")

	m.clipboard = func() (string, error) { return "", errors.New("no xclip") }
	next, cmd = m.Update(ctrlKey('v'))
	m = send(next.(Model), cmd())
	g.Eq(m.input.Value(), "tm1-addr")
	g.Eq(m.status, "can't read the clipboard: no xclip")
}

// WithNamespace (backing TM_NAMESPACE and the remembered namespace) opens the
// menu filtered to the given namespace: only its sessions are listed, not the
// default's.
func TestModelWithNamespace(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	seedNamespace(g, st, nsWork)
	g.E(st.SaveSession(store.Session{ID: "w1", Name: "work-sess", Namespace: nsWork}))
	g.E(st.SaveSession(store.Session{ID: "d1", Name: "def-sess", Namespace: nsDefault}))

	m := New(newAPI(st)).WithNamespace(nsWork)
	g.Eq(m.ns, nsWork)

	m = send(m, tea.WindowSizeMsg{Width: 80, Height: 24})
	v := m.View().Content
	g.Has(v, "work-sess")
	g.True(!strings.Contains(v, "def-sess"))
}

// Reopening the menu framed inside a session (Ctrl-\, via WithCurrentSession)
// adopts that session's namespace, so the header keeps showing it instead of
// reverting to default — the top-level tm process has no TM_NAMESPACE of its own.
func TestModelWithCurrentSessionAdoptsNamespace(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	seedNamespace(g, st, nsWork)
	g.E(st.SaveSession(store.Session{ID: "w1", Name: "work-sess", Namespace: nsWork}))

	m := New(newAPI(st))
	g.Eq(m.ns, nsDefault) // a plain top-level menu starts in default

	m = m.WithCurrentSession(nsWork, "w1", "work-sess")
	g.Eq(m.ns, nsWork)

	m = send(m, tea.WindowSizeMsg{Width: 80, Height: 24})
	g.Has(m.headerTitle(), nsWork) // the namespace shown in the header follows the session
}

// A long namespace name — the default one is named after the host, and hosts
// can be named so — is not cut in the header, and neither is the status: what
// the box's top border has no room for goes under it, wrapped.
func TestModelHeaderWrapsWhatIsLong(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)

	long := strings.Repeat("sjc20-bb712-f0936750", 3)
	g.E(st.SaveNamespace(store.Namespace{ID: "long", Name: long}))

	m := New(newAPI(st)).WithNamespace("long").WithStatus("connected to far")

	lines := func(width int) []string {
		g.Helper()

		out := strings.Split(ansi.Strip(send(m, tea.WindowSizeMsg{Width: width, Height: 24}).View().Content), "\n")
		for _, l := range out {
			g.Eq(ansi.StringWidth(l), width)
		}

		return out
	}

	// All of it in the border.
	v := lines(120)
	g.Has(v[0], "namespace: "+long+" | connected to far")

	// The status has no room beside the name: it is a section of its own.
	v = lines(80)
	g.Has(v[0], "namespace: "+long)
	g.Eq(strings.TrimRight(v[1], " |"), "| connected to far")
	g.Has(v[2], "+---")

	// Neither has the name: the border is plain, and all of it is inside.
	v = lines(50)
	g.Eq(v[0], "+"+strings.Repeat("-", 48)+"+")
	g.Eq(strings.TrimSuffix(v[1], " |")+strings.TrimSuffix(strings.TrimPrefix(v[2], "| "), " |"),
		"| namespace: "+long+" | connected to far  ")
}

// A remote namespace is marked before its name in the header, without its
// host: a green "@" while its machine is connected, a dim one while the
// connection comes up, and a dim "x" while it can't be reached. Its state
// still follows the name.
func TestModelHeaderRemoteNamespace(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	g.E(st.SaveNamespace(store.Namespace{ID: nsFar, Name: nsFar, Remote: &store.Remote{Host: devbox}}))

	m := send(New(newAPI(st)).WithNamespace(nsFar), tea.WindowSizeMsg{Width: 80, Height: 24})
	th := styles()

	is := func(state string) {
		for i := range m.nsList {
			if m.nsList[i].ID == nsFar {
				m.nsList[i].State = state
			}
		}
	}

	g.Eq(ansi.Strip(m.headerTitle()), "namespace: @ far")
	g.Has(m.headerTitle(), th.online.Render("@"))

	is(proto.StateConnecting)
	g.Eq(ansi.Strip(m.headerTitle()), "namespace: @ far (connecting)")
	g.Has(m.headerTitle(), th.dim.Render("@"))

	is(proto.StateOffline)
	g.Eq(ansi.Strip(m.headerTitle()), "namespace: x far (offline)")
	g.Has(m.headerTitle(), th.dim.Render("x"))
}

// The lists mark a namespace of another machine the same way: before its
// machine's name in the namespace choosers, and before its name on a
// session's row in the "*" view. The focused row is highlighted whole.
func TestModelRowsMarkRemoteNamespace(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	g.E(st.SaveNamespace(store.Namespace{ID: nsFar, Name: nsFar, Remote: &store.Remote{Host: devbox}}))
	g.E(st.SaveSession(store.Session{ID: "r", Name: "remote", Namespace: nsFar}))
	g.E(st.SaveSession(store.Session{ID: "w", Name: "zed", Namespace: nsFar}))

	m := send(New(newAPI(st)).WithNamespace(proto.AllNamespaces), tea.WindowSizeMsg{Width: 80, Height: 24})
	th := styles()

	g.Eq(rows(m)[:2], []string{"remote  (@ far)", "zed  (@ far)"})

	v := m.View().Content
	g.Has(v, th.sel.Render("> remote  (@ far)"))
	g.Has(v, th.item.Render("zed  (")+th.online.Render("@")+th.item.Render(" far)"))

	for i := range m.nsList {
		if m.nsList[i].ID == nsFar {
			m.nsList[i].State = proto.StateOffline
		}
	}

	m.pick.refresh(m.menuItems())
	g.Has(m.View().Content, th.item.Render("zed  (")+th.dim.Render("x")+th.item.Render(" far)"))

	// The chooser: the mark leads the machine's name, at the row's right.
	m = send(m, ctrlKey('g'))
	g.Has(ansi.Strip(m.View().Content), "@ "+devbox)
	g.Has(m.View().Content, th.online.Render("@")+th.key.Render(" "+devbox))
}

// A query that starts with "/" — what every command does — lists only the
// commands: the sessions leave the list, and "/" alone lists every command.
func TestModelSlashListsCommands(t *testing.T) {
	g := got.T(t)
	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: "s", Name: "slash-session", Namespace: nsDefault}))

	m := New(newAPI(st))
	g.Has(rows(m), "slash-session")

	slash := typeStr(m, "/")
	g.False(slices.Contains(rows(slash), "slash-session"))
	g.Eq(rows(slash)[0], "/new-session")
	g.Gt(len(rows(slash)), 10)

	// "s" alone still finds the session; after a "/" it doesn't.
	g.Eq(rows(typeStr(New(newAPI(st)), "slash-s"))[0], "slash-session")
	g.False(slices.Contains(rows(typeStr(New(newAPI(st)), "/s")), "slash-session"))
}

// A command's label is dimmed among the sessions, and drawn in a name's color
// once a leading "/" lists only the commands; its description is dimmed
// either way.
func TestModelCommandLabelColor(t *testing.T) {
	g := got.T(t)

	m := send(New(newAPI(newStore(g, t))), tea.WindowSizeMsg{Width: 80, Height: 24})
	view := m.View().Content
	g.Has(view, styles().cmd.Render("/rename-session"))
	g.Has(view, styles().dim.Render("rename a session"))

	view = typeStr(m, "/").View().Content
	g.Has(view, styles().item.Render("/rename-session"))
	g.Has(view, styles().dim.Render("rename a session"))
}
