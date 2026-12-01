package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ysmood/tm/pkg/proto"
)

// shareAction is a row of the /share-namespace chooser.
type shareAction int

const (
	shareStart shareAction = iota
	shareShow
	shareRotate
	shareStop
)

// showShare opens /share-namespace for the namespace the menu is in: a chooser
// whose rows depend on whether it is shared yet. Only a namespace of this
// machine can be shared, so the "*" view and remote namespaces say so instead.
func (m *Model) showShare() {
	ns, ok := m.nsByID(m.ns)

	switch {
	case !ok:
		m.status = "pick a namespace to share first (ctrl+g)"

		return
	case ns.IsRemote():
		m.status = "only a namespace of this machine can be shared"

		return
	}

	label := m.nsLabel(ns.ID)

	var items []pickerItem
	if ns.Shared {
		items = []pickerItem{
			{
				label: "show the address of " + label, text: "show address",
				hint: "lets in one more machine", payload: shareShow,
			},
			{
				label: "rotate the address", text: "rotate address",
				hint: "shuts out every machine let in", payload: shareRotate,
			},
			{label: "stop sharing " + label, text: "stop sharing", hint: "cuts everyone off", payload: shareStop},
		}
	} else {
		items = []pickerItem{{
			label: "share " + label, text: "share", hint: "machines you let in can use its shells",
			payload: shareStart,
		}}
	}

	m.mode = modePick
	m.pickFor = pickShare
	m.pick.setItems(items)
}

// selectShare carries out a row of the /share-namespace chooser. Sharing,
// showing and rotating end on the address screen; stopping returns to the menu.
func (m Model) selectShare(a shareAction) (tea.Model, tea.Cmd) {
	var (
		addr string
		err  error
	)

	label := m.nsLabel(m.ns)

	switch a {
	case shareStart, shareShow:
		addr, err = m.api.ShareNamespace(m.ns)
	case shareRotate:
		addr, err = m.api.RotateNamespace(m.ns)
	case shareStop:
		err = m.api.UnshareNamespace(m.ns)
		if err == nil {
			m.status = "stopped sharing " + label
		}
	}

	if err != nil {
		m.status = err.Error()
	}

	if addr == "" {
		m.showMenu()

		return m, nil
	}

	m.address = addr
	m.mode = modeAddress
	m.namespaces()

	return m, nil
}

// viewAddress shows a shared namespace's address, the one place tm ever shows
// it, and whether the namespace still lets the next machine to connect in —
// which it does for a few minutes after the address is shown. It is broken
// into lines that fit the box; /connect ignores the breaks a copy picks up.
func (m Model) viewAddress() string {
	th := styles()
	inner := m.width - boxChrome

	var b strings.Builder

	b.WriteString(th.session.Render("Address of " + m.nsLabel(m.ns)))
	b.WriteString("\n")

	for addr := m.address; addr != ""; {
		n := min(len(addr), inner)
		b.WriteString(addr[:n])
		b.WriteString("\n")

		addr = addr[n:]
	}

	window := "The window has closed: show the address again to let in another machine."
	if ns, ok := m.nsByID(m.ns); ok && ns.State == proto.StateLettingIn {
		window = "The first machine to connect in the next 3 minutes is let in, for good."
	}

	for _, line := range []string{
		"On another machine, run /connect in tm and paste it.",
		window,
		"Machines let in can use this namespace's shells, as you.",
		"Keep the address private. Rotating it shuts every machine out.",
	} {
		b.WriteString("\n")
		b.WriteString(th.dim.Render(ansi.Wrap(line, inner, "")))
	}

	return m.box("tm — share namespace", []string{b.String()}) + "\n" + th.dim.Render("press any key to go back")
}

// nsByID finds a namespace among those the menu last fetched.
func (m Model) nsByID(id string) (proto.Namespace, bool) {
	for _, n := range m.nsList {
		if n.ID == id {
			return n, true
		}
	}

	return proto.Namespace{}, false
}

// nsHint is what a namespace's row in the choosers says about it: shared or
// remote, and how it is doing. A host longer than maxHost (when positive) is
// cut short.
func nsHint(n proto.Namespace, maxHost int) string {
	var parts []string

	if n.IsRemote() {
		host := n.Remote.Host
		if maxHost > 0 {
			host = ansi.Truncate(host, maxHost, "…")
		}

		parts = append(parts, "⇄ "+host)
	} else if n.Shared {
		parts = append(parts, "shared")
	}

	if n.State != "" {
		parts = append(parts, n.State)
	}

	return strings.Join(parts, ", ")
}
