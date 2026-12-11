package tui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ysmood/got"
)

// inputRows is the rows of the menu's query box as they are on the screen:
// those between its top border and the divider under it.
func inputRows(m Model) []string {
	lines := strings.Split(ansi.Strip(m.View().Content), "\n")

	return lines[1:slices.IndexFunc(lines[1:], func(l string) bool { return strings.HasPrefix(l, "+") })+1]
}

// keepOrReplace is the rows of /copy's last step, asked when something of
// the copy's name is there already.
var keepOrReplace = []string{"keep", "replace"}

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
	g.Eq(m.pick.input.Prompt, "Copy "+name+" to "+nsFar+": ")
	g.Eq(rows(m), []string{farSite, "~", farData, farTools})

	// Only directories are somewhere to copy to.
	m = typeFar(m, farSrv+"/")
	g.Eq(rows(m), []string{farSrv, farData, farJobs, farSite})

	m = sendFar(m, keyEnterMsg)
	g.Eq(rows(m), keepOrReplace)
	g.Eq(m.pick.input.Prompt, "Replace "+name+" in "+farSrv+"? ")

	m = sendFar(m, keyEnterMsg)
	g.Eq(m.pickFor, pickMenu)
	g.Eq(m.status, "kept "+name)
	g.Eq(m.Result().Action, ActionNone)

	// Again, replacing it this time.
	m = enterFar(m, "/copy")
	m = sendFar(m, keyEnterMsg)
	m = enterFar(m, notes)
	m = enterFar(m, farSrv+"/")
	m = sendFar(sendFar(m, keyDownMsg), keyEnterMsg)

	g.Eq(m.Result(), Result{Action: ActionCopy, Copy: Copy{
		NS: nsFar, Label: nsFar, Upload: true, Src: notes, Dir: farSrv, Name: name, Overwrite: true,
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
	g.Eq(m.pick.input.Prompt, "Copy from "+nsFar+": ")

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
	g.Eq(m.Result(), Result{Action: ActionCopy, Copy: Copy{NS: nsFar, Label: nsFar, Src: farTodo, Dir: app, Name: todo}})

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
	g.Eq(rows(m), keepOrReplace)

	m = sendFar(sendFar(m, keyDownMsg), keyEnterMsg)
	g.Eq(m.Result().Copy, Copy{
		NS: nsFar, Label: nsFar, Src: farSrv + "/app", Dir: root, Name: filepath.Base(app), Overwrite: true,
	})
}

// A long name is said in full where /copy says it: the line wraps to the
// rows below, with what is typed after it, and nothing of it is cut.
func TestCopyLongName(t *testing.T) {
	g := got.T(t)
	root := dirTree(t)
	long := strings.Repeat("quarterly-report-", 6) + "final.txt"
	g.E(os.WriteFile(filepath.Join(root, long), nil, 0o644))

	far := devboxDirs()
	srv := far.lists[farSrv]
	srv.Files = append(srv.Files, long)
	far.lists[farSrv] = srv

	// plain is the query box's rows as they are on the screen, joined: its
	// text, whichever rows it wrapped to.
	plain := func(m Model) string {
		var b strings.Builder

		for _, row := range inputRows(m) {
			g.Eq(ansi.StringWidth(row), 60)
			b.WriteString(strings.TrimSuffix(strings.TrimPrefix(row, "| "), " |"))
		}

		return b.String()
	}

	m, _ := farMenu(g, t, root, far)
	m = sendFar(m, tea.WindowSizeMsg{Width: 60, Height: 24})

	m = enterFar(m, "/copy")
	m = sendFar(m, keyEnterMsg)
	m = enterFar(m, filepath.Join(root, long))
	g.Eq(m.pick.input.Prompt, "Copy "+long+" to "+nsFar+": ")

	m = typeFar(m, farSrv+"/")
	g.Len(inputRows(m), 3)
	g.Has(plain(m), "Copy "+long+" to "+nsFar+": "+farSrv+"/")

	m = sendFar(m, keyEnterMsg)
	g.Eq(rows(m), keepOrReplace)
	g.Has(plain(m), "Replace "+long+" in "+farSrv+"? ")

	m = sendFar(m, keyEnterMsg)
	g.Eq(m.status, "kept "+long)
}

// An input line longer than the box is wide wraps, each row in its spans'
// styles; one longer than maxInputRows shows the rows that end with the
// cursor's.
func TestInputLineWraps(t *testing.T) {
	g := got.T(t)
	bold := lipgloss.NewStyle().Bold(true)

	rows, cur := wrapSpans([]span{
		{text: "ab: ", style: bold}, {text: "0123456789"}, {text: " ", cursor: true},
	}, 6, 0, false)
	g.Eq(rows, []string{bold.Render("ab: ") + "01", "234567", "89 "})
	g.Eq(cur, 2)

	// A row is counted in cells: these characters are two wide each. The
	// cursor, after a row that is full, is on a row of its own.
	rows, cur = wrapSpans([]span{{text: strings.Repeat("\u6587", 4)}, {text: " ", cursor: true}}, 4, 0, false)
	g.Eq(rows, []string{strings.Repeat("\u6587", 2), strings.Repeat("\u6587", 2), " "})
	g.Eq(cur, 2)

	m := send(New(newAPI(newStore(g, t))), tea.WindowSizeMsg{Width: minBoxWidth, Height: 24})
	w := minBoxWidth - boxChrome
	text := strings.Repeat("a", w) + strings.Repeat("b", w) + strings.Repeat("c", w) +
		strings.Repeat("d", w) + strings.Repeat("e", w)

	// The cursor at the end: the last rows.
	got := strings.Split(ansi.Strip(m.wrapInput([]span{{text: text}, {text: " ", cursor: true}})), "\n")
	g.Eq(got, []string{strings.Repeat("c", w), strings.Repeat("d", w), strings.Repeat("e", w), " "})

	// The cursor at the start: the first.
	got = strings.Split(ansi.Strip(m.wrapInput([]span{{text: "a", cursor: true}, {text: text[1:]}})), "\n")
	g.Len(got, maxInputRows)
	g.Eq(got[0], strings.Repeat("a", w))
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
