package tui

import (
	"os"
	"path/filepath"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/proto"
	"github.com/ysmood/tm/pkg/store"
)

// dirTree makes a directory with subdirectories app, lib and .git and a file
// notes, and returns its path with symlinks resolved, the form the picker
// lists.
func dirTree(t *testing.T) string {
	g := got.T(t)

	root, err := filepath.EvalSymlinks(t.TempDir())
	g.E(err)

	for _, d := range []string{"app", "lib", ".git"} {
		g.E(os.Mkdir(filepath.Join(root, d), 0o755))
	}

	g.E(os.WriteFile(filepath.Join(root, "notes"), nil, 0o644))

	return root
}

// newSessionMenu is a menu started in dir, knowing zoxide's directories as
// zoxide, and the sessions it asked to create.
func newSessionMenu(st *store.Store, dir string, zoxide ...string) (Model, *[]proto.CreateSession) {
	created := &[]proto.CreateSession{}
	api := newAPI(st)
	api.created = func(req proto.CreateSession) { *created = append(*created, req) }

	m := New(api).WithOrigin(Origin{Cwd: dir}).WithDirHistory(func() []string { return zoxide })

	// Wide enough for the temporary directories' long paths.
	return send(m, tea.WindowSizeMsg{Width: 400, Height: 40}), created
}

// /new-session first asks where the session starts: the directory the user
// is in already on top, even ahead of directories used more recently, then
// the sessions' directories, the recent ones and zoxide's — each once.
func TestNewSessionDirPicker(t *testing.T) {
	g := got.T(t)
	root := dirTree(t)
	app, lib := filepath.Join(root, "app"), filepath.Join(root, "lib")

	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: "w", Name: "front", Namespace: nsDefault, Cwd: app}))
	g.E(st.SaveSession(store.Session{ID: "x", Name: "back", Namespace: nsDefault, Cwd: app}))

	m, created := newSessionMenu(st, root, lib, root, filepath.Join(root, "gone"))
	m = m.WithRecent([]string{dirKey(lib), dirKey(filepath.Join(root, "gone"))}, nil)

	m = send(m, ctrlKey('t'))
	g.Eq(m.pickFor, pickNewSessionDir)
	g.Eq(rows(m), []string{root, lib, app})
	g.Has(m.View().Content, "New session in:")
	g.Has(m.View().Content, "session: back, front")

	// Enter takes the highlighted directory, Enter again the proposed name.
	m = send(send(m, keyDownMsg), keyEnterMsg)
	g.Eq(m.mode, modeInput)
	g.Has(ansi.Strip(m.View().Content), "in "+lib)

	send(m, keyEnterMsg)
	g.Len(*created, 1)
	g.Eq((*created)[0].Cwd, lib)
}

// A menu open over a session starts the new one where that session's shell
// is working, as tmux's new-window -c "#{pane_current_path}" does.
func TestNewSessionDefaultsToCurrentSessionDir(t *testing.T) {
	g := got.T(t)
	root := dirTree(t)
	app := filepath.Join(root, "app")

	st := newStore(g, t)
	g.E(st.SaveSession(store.Session{ID: curID, Name: curName, Namespace: nsDefault, Cwd: app}))

	m, created := newSessionMenu(st, root)
	m = m.WithCurrentSession(nsDefault, curID, curName)

	m = send(m, ctrlKey('t'))
	g.Eq(rows(m)[0], app)
	g.Has(m.View().Content, "current session")

	send(send(m, keyEnterMsg), keyEnterMsg)
	g.Eq((*created)[0].Cwd, app)
}

// A query that is a path browses the file system: the directory it names and
// its parent's subdirectories that start with its last element, hidden ones
// only when asked for; Tab completes the highlighted one, as a shell does.
func TestNewSessionDirBrowse(t *testing.T) {
	g := got.T(t)
	root := dirTree(t)

	m, created := newSessionMenu(newStore(g, t), root)
	m = send(m, ctrlKey('t'))

	m = typeStr(m, root+"/")
	g.Eq(rows(m), []string{root, filepath.Join(root, "app"), filepath.Join(root, "lib")})

	m = typeStr(m, "l")
	g.Eq(rows(m), []string{filepath.Join(root, "lib")})

	// The name is fuzzy-matched, not only from its start: "ib" is lib.
	m = send(m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	m = typeStr(m, "ib")
	g.Eq(rows(m), []string{filepath.Join(root, "lib")})
	m = send(m, tea.KeyPressMsg{Code: tea.KeyBackspace})

	m = send(m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	m = typeStr(m, ".")
	g.Eq(rows(m), []string{filepath.Join(root, ".git")})

	// Tab moves into the lone match.
	m.pick.setQuery(root + "/a")
	m = send(m, tea.KeyPressMsg{Code: tea.KeyTab})
	g.Eq(m.pick.input.Value(), filepath.Join(root, "app")+"/")
	g.Eq(rows(m), []string{filepath.Join(root, "app")})

	send(send(m, keyEnterMsg), keyEnterMsg)
	g.Eq((*created)[0].Cwd, filepath.Join(root, "app"))
}

// The proposed name is selected whole, as a text field selects its default:
// typing or pasting replaces it, a delete clears it, and the cursor keys keep
// it to edit — Left at its start, Right, End and Tab at its end. Esc goes back
// to the directory.
func TestNewSessionNameSelected(t *testing.T) {
	g := got.T(t)
	root := dirTree(t)
	m, _ := newSessionMenu(newStore(g, t), root)

	named := func() Model {
		g.Helper()

		n := send(send(m, ctrlKey('t')), keyEnterMsg)
		g.True(n.nameSelected)
		g.Eq(n.input.Value(), "default-name")

		return n
	}

	g.Eq(typeStr(named(), "x").input.Value(), "x")
	g.Eq(send(named(), tea.KeyPressMsg{Code: tea.KeyBackspace}).input.Value(), "")
	g.Eq(send(named(), ctrlKey('w')).input.Value(), "")
	g.Eq(send(named(), tea.PasteMsg{Content: "pasted"}).input.Value(), "pasted")

	left := send(named(), tea.KeyPressMsg{Code: tea.KeyLeft})
	g.False(left.nameSelected)
	g.Eq(left.input.Column(), 0)
	g.Eq(typeStr(left, "my-").input.Value(), "my-default-name")

	for _, k := range []tea.KeyPressMsg{{Code: tea.KeyRight}, {Code: tea.KeyEnd}, {Code: tea.KeyTab}} {
		end := send(named(), k)
		g.False(end.nameSelected)
		g.Eq(typeStr(end, "-2").input.Value(), "default-name-2")
	}

	back := send(named(), tea.KeyPressMsg{Code: tea.KeyEscape})
	g.Eq(back.mode, modePick)
	g.Eq(back.pickFor, pickNewSessionDir)

	// Esc in the directory picker leaves /new-session.
	g.Eq(send(back, tea.KeyPressMsg{Code: tea.KeyEscape}).pickFor, pickMenu)
}

// A session in a namespace on another machine starts in a directory of that
// machine: this one's file system, recent directories and zoxide are left
// out, and a typed absolute path is taken as it is.
func TestNewSessionDirRemote(t *testing.T) {
	g := got.T(t)
	root := dirTree(t)

	st := newStore(g, t)
	g.E(st.SaveNamespace(store.Namespace{ID: nsFar, Name: nsFar, Remote: &store.Remote{Host: devbox}}))
	g.E(st.SaveSession(store.Session{ID: "r", Name: "remote", Namespace: nsFar, Cwd: "/srv/app"}))

	m, created := newSessionMenu(st, root, filepath.Join(root, "app"))
	m = m.WithNamespace(nsFar).WithRecent([]string{dirKey(filepath.Join(root, "lib"))}, nil)

	m = send(m, ctrlKey('t'))
	g.Eq(rows(m), []string{root, "/srv/app"})

	m = typeStr(m, "/srv/other")
	g.Eq(rows(m), []string{"/srv/other"})

	send(send(m, keyEnterMsg), keyEnterMsg)
	g.Eq((*created)[0].Cwd, "/srv/other")
}

// Tab steps through the directories as zsh's menu completion does: each press
// fills the next one in, the list staying put, round and round, and Shift-Tab
// steps back. Typing on from the filled-in "/" lists what is inside it.
func TestNewSessionDirTabCycles(t *testing.T) {
	g := got.T(t)
	root := dirTree(t)
	app, lib := filepath.Join(root, "app"), filepath.Join(root, "lib")

	m, created := newSessionMenu(newStore(g, t), root)
	m = send(m, ctrlKey('t'))
	m = typeStr(m, root+"/")
	all := []string{root, app, lib}
	g.Eq(rows(m), all)

	tab := func(code rune, mod tea.KeyMod, want string) {
		g.Helper()

		m = send(m, tea.KeyPressMsg{Code: code, Mod: mod})
		g.Eq(m.pick.input.Value(), want+"/")
		g.Eq(rows(m), all)

		it, _ := m.pick.selected()
		g.Eq(it.label, want)
	}

	tab(tea.KeyTab, 0, root) // the first Tab fills in the highlighted row
	tab(tea.KeyTab, 0, app)
	tab(tea.KeyTab, 0, lib)
	tab(tea.KeyTab, 0, root) // round again
	tab(tea.KeyTab, tea.ModShift, lib)

	// Typing on ends it, from what was filled in: here into lib.
	g.E(os.Mkdir(filepath.Join(lib, "sub"), 0o755))

	m = typeStr(m, "s")
	g.Eq(rows(m), []string{filepath.Join(lib, "sub")})

	send(send(m, keyEnterMsg), keyEnterMsg)
	g.Eq((*created)[0].Cwd, filepath.Join(lib, "sub"))
}

// Words that aren't a path fuzzy-match the listed directories' whole paths,
// so a folder above a directory finds it as well as its name does.
func TestNewSessionDirMatchWholePath(t *testing.T) {
	g := got.T(t)
	root := dirTree(t)
	infra := filepath.Join(root, "crustdata", "carbon-infra")
	g.E(os.MkdirAll(infra, 0o755))

	match := func(q string) []string {
		g.Helper()

		m, _ := newSessionMenu(newStore(g, t), root, filepath.Join(root, "app"), infra)

		return rows(typeStr(send(m, ctrlKey('t')), q))
	}

	g.Eq(match("crust"), []string{infra})
	g.Eq(match("infra"), []string{infra})
}
