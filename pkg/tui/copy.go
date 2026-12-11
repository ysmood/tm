package tui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/ysmood/tm/pkg/proto"
)

// /copy copies one file or folder between this machine and the machine of a
// connected namespace, in four steps: which way and which machine, what — a
// picker of that machine's directories that lists their files too — where to
// — a picker of the other machine's directories — and, when something of that
// name is there already, whether to replace it. The menu then quits and
// app.Run copies (see ActionCopy).

// Copy is one copy as the menu put it together.
type Copy struct {
	// NS is the connected namespace whose machine is the other end, and Label
	// what that machine is called here: the namespace's display name, which is
	// the name the user gave it once they renamed it.
	NS    string
	Label string
	// Upload says the copy goes from this machine to that one; otherwise it
	// comes from there.
	Upload bool
	// Src is the item, on the machine it is copied from; Dir the directory it
	// goes into on the other, and Name what it is called there.
	Src  string
	Dir  string
	Name string
	// Overwrite lets the copy replace what is called Name there already.
	Overwrite bool
}

// copyWay is the data attached to a row of /copy's first step: a machine and
// a direction.
type copyWay struct {
	ns     string
	upload bool
}

// copyTargets is the namespaces a copy can go to or come from: those of
// other machines — only the one the menu is in, when it is one.
func (m *Model) copyTargets() []proto.Namespace {
	var out []proto.Namespace

	for _, n := range m.nsList {
		if n.IsRemote() && (m.remoteNS(m.ns) == "" || n.ID == m.ns) {
			out = append(out, n)
		}
	}

	return out
}

// showCopyWays opens /copy's first step: to or from which machine.
func (m *Model) showCopyWays() {
	targets := m.copyTargets()
	items := make([]pickerItem, 0, 2*len(targets))

	for _, n := range targets {
		for _, upload := range []bool{true, false} {
			label := "from " + m.nsLabel(n.ID)
			if upload {
				label = "to " + m.nsLabel(n.ID)
			}

			items = append(items, pickerItem{
				label: label, hint: nsHint(n), mark: markOf(n), markAt: -1,
				payload: copyWay{ns: n.ID, upload: upload},
			})
		}
	}

	m.mode = modePick
	m.pickFor = pickCopyWay
	m.pick.setItems(items)
	m.pick.input.Prompt = "Copy: "
}

// selectCopy takes the row picked in one of /copy's steps and opens the next.
func (m Model) selectCopy(payload any) (tea.Model, tea.Cmd) {
	switch p := payload.(type) {
	case copyWay:
		m.plan = Copy{NS: p.ns, Label: m.nsLabel(p.ns), Upload: p.upload}

		// What is copied is on this machine for a copy to the other, and the
		// other way around.
		m.dirNS, m.pickFiles = "", true
		if !p.upload {
			m.dirNS = p.ns
		}

		m.openDirPicker(pickCopySource, "Copy from "+m.where()+": ")
	case dirPayload:
		return m.selectCopyPath(p)
	case bool:
		if !p {
			// What was done comes first: the status is cut where the box's
			// top border ends, and a long name must not cost it.
			m.status = "kept " + m.plan.Name
			m.showMenu()

			return m, nil
		}

		m.plan.Overwrite = true

		return m.startCopy()
	}

	return m, nil
}

// selectCopyPath takes what the source picker or the destination picker
// picked.
func (m Model) selectCopyPath(p dirPayload) (tea.Model, tea.Cmd) {
	if p.path == "" {
		return m, nil
	}

	if m.pickFor == pickCopySource {
		name := baseName(p.path)
		if name == "" {
			m.status = "can't copy " + p.path

			return m, nil
		}

		m.plan.Src, m.plan.Name = p.path, name

		// Where it goes is on the other machine.
		m.dirNS, m.pickFiles = "", false
		if m.plan.Upload {
			m.dirNS = m.plan.NS
		}

		m.openDirPicker(pickCopyDest, "Copy "+name+" to "+m.where()+": ")

		return m, nil
	}

	m.plan.Dir = p.path

	if !m.copyExists() {
		return m.startCopy()
	}

	// Keeping is on top: Enter, pressed once too often, replaces nothing. The
	// name and the directory are in the prompt, which wraps when they are
	// long, rather than in the rows, which would be cut.
	m.mode = modePick
	m.pickFor = pickCopyOverwrite
	m.pick.setItems([]pickerItem{
		{label: "keep", desc: "leave the one there as it is", brief: true, payload: false},
		{label: "replace", desc: "the one there is deleted", brief: true, payload: true},
	})
	m.pick.input.Prompt = "Replace " + m.plan.Name + " in " + m.shortPath(p.path) + "? "

	return m, nil
}

// copyExists reports whether the destination directory holds something of
// the copy's name already. On another machine, one that can't say is taken to
// hold nothing: its server still refuses to replace what is there.
func (m *Model) copyExists() bool {
	if !m.plan.Upload {
		_, err := os.Lstat(filepath.Join(m.plan.Dir, m.plan.Name))

		return err == nil
	}

	l, err := m.api.ListDir(m.plan.NS, m.plan.Dir)

	return err == nil && (slices.Contains(l.Dirs, m.plan.Name) || slices.Contains(l.Files, m.plan.Name))
}

// startCopy records the copy and quits, so app.Run can carry it out once the
// menu has torn down.
func (m Model) startCopy() (tea.Model, tea.Cmd) {
	m.result = Result{Action: ActionCopy, Copy: m.plan}
	m.quit = true

	return m, tea.Quit
}

// baseName is the last element of path, whichever machine's it is: what a
// copy of it is called. It is "" for a path with none, as a root has.
func baseName(path string) string {
	path = strings.TrimRight(path, `/\`)

	return path[strings.LastIndexAny(path, `/\`)+1:]
}
