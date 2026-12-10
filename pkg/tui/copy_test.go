package tui

import (
	"path/filepath"
	"slices"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/ysmood/got"
)

// enterFar types query and presses Enter, with what the menu asks another
// machine for delivered.
func enterFar(m Model, query string) Model {
	return sendFar(typeFar(m, query), keyEnterMsg)
}

// /copy is between this machine and another: it is listed once a namespace
// of another machine is connected.
func TestCopyNeedsAnotherMachine(t *testing.T) {
	g := got.T(t)

	alone := New(newAPI(newStore(g, t)))
	g.False(slices.Contains(rows(alone), "/copy"))

	m, _ := farMenu(g, t, dirTree(t), devboxDirs())
	g.True(slices.Contains(rows(m), "/copy"))
}

// Copying to another machine picks what on this one — its files are listed
// beside the directories, which end in "/" — then where on that one, among
// its directories; something of the name there already is kept unless the
// copy is told to replace it.
func TestCopyUpload(t *testing.T) {
	g := got.T(t)
	root := dirTree(t)
	notes := filepath.Join(root, "notes")
	name := filepath.Base(notes)

	// The other machine has a file of that name in farSrv already.
	far := devboxDirs()
	srv := far.lists[farSrv]
	srv.Files = append(srv.Files, name)
	far.lists[farSrv] = srv

	m, _ := farMenu(g, t, root, far)

	m = enterFar(m, "/copy")
	g.Eq(rows(m), []string{"to " + nsFar, "from " + nsFar})
	g.Eq(m.pick.input.Prompt, "Copy: ")

	m = sendFar(m, keyEnterMsg)
	g.Eq(m.pick.input.Prompt, "Copy from here: ")
	g.Eq(rows(m)[0], root+"/")

	m = typeFar(m, root+"/")
	g.Eq(rows(m), []string{root + "/", filepath.Join(root, "app") + "/", filepath.Join(root, "lib") + "/", notes})

	// Tab fills a file in whole: there is nothing inside it to go on to.
	m = typeFar(m, "no")
	g.Eq(rows(m), []string{notes})

	m = sendFar(m, tea.KeyPressMsg{Code: tea.KeyTab})
	g.Eq(m.pick.input.Value(), notes)
	g.False(m.tabbing)

	m = sendFar(m, keyEnterMsg)
	g.Eq(m.pick.input.Prompt, "Copy "+name+" to "+devbox+": ")
	g.Eq(rows(m), []string{farSite, "~", farData, farTools})

	// Only directories are somewhere to copy to.
	m = typeFar(m, farSrv+"/")
	g.Eq(rows(m), []string{farSrv, farData, farJobs, farSite})

	m = sendFar(m, keyEnterMsg)
	g.Eq(rows(m), []string{"keep " + name, "replace " + name})

	m = sendFar(m, keyEnterMsg)
	g.Eq(m.pickFor, pickMenu)
	g.Eq(m.status, name+" was kept")
	g.Eq(m.Result().Action, ActionNone)

	// Again, replacing it this time.
	m = enterFar(m, "/copy")
	m = sendFar(m, keyEnterMsg)
	m = enterFar(m, notes)
	m = enterFar(m, farSrv+"/")
	m = sendFar(sendFar(m, keyDownMsg), keyEnterMsg)

	g.Eq(m.Result(), Result{Action: ActionCopy, Copy: Copy{
		NS: nsFar, Host: devbox, Upload: true, Src: notes, Dir: farSrv, Name: name, Overwrite: true,
	}})
}

// Copying from another machine picks what on that one, its files listed too,
// then where on this one.
func TestCopyDownload(t *testing.T) {
	g := got.T(t)
	root := dirTree(t)
	app := filepath.Join(root, "app")
	todo := filepath.Base(farTodo)

	m, _ := farMenu(g, t, root, devboxDirs())

	m = enterFar(m, "/copy")
	m = sendFar(sendFar(m, keyDownMsg), keyEnterMsg)
	g.Eq(m.pick.input.Prompt, "Copy from "+devbox+": ")

	m = typeFar(m, farSrv+"/")
	g.Eq(rows(m), []string{farSrv + "/", farData + "/", farJobs + "/", farSite + "/", farTodo})

	// A file named in full is what the path names, and leads.
	m = typeFar(m, todo)
	g.Eq(rows(m), []string{farTodo})

	m = sendFar(m, keyEnterMsg)
	g.Eq(m.pick.input.Prompt, "Copy "+todo+" to here: ")
	g.Eq(rows(m)[0], root)

	// It goes into the directory picked; nothing there is called that.
	m = enterFar(m, app)
	g.Eq(m.Result(), Result{Action: ActionCopy, Copy: Copy{NS: nsFar, Host: devbox, Src: farTodo, Dir: app, Name: todo}})

	// A folder copied where one of its name is: asked first. The other
	// machine's is called as the app folder here.
	far := devboxDirs()
	srv := far.lists[farSrv]
	srv.Dirs = append(srv.Dirs, filepath.Base(app))
	far.lists[farSrv] = srv

	m, _ = farMenu(g, t, root, far)
	m = enterFar(m, "/copy")
	m = sendFar(sendFar(m, keyDownMsg), keyEnterMsg)
	m = enterFar(m, farSrv+"/app")
	g.Eq(m.pick.input.Prompt, "Copy app to here: ")

	m = sendFar(m, keyEnterMsg)
	g.Eq(rows(m), []string{"keep app", "replace app"})

	m = sendFar(sendFar(m, keyDownMsg), keyEnterMsg)
	g.Eq(m.Result().Copy, Copy{
		NS: nsFar, Host: devbox, Src: farSrv + "/app", Dir: root, Name: filepath.Base(app), Overwrite: true,
	})
}

// What a copy of a path is called, whichever machine's path it is.
func TestBaseName(t *testing.T) {
	g := got.T(t)

	for path, want := range map[string]string{
		farSite: "site", farSite + "/": "site", "/": "", `C:\Users\me\todo.txt`: "todo.txt", "plain": "plain",
	} {
		g.Desc("%s", path).Eq(baseName(path), want)
	}
}
