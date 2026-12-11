package tui

import (
	"io"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ysmood/tm/pkg/proto"
	"golang.org/x/term"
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
				label: "show the address of " + label, text: "show address", key: "share:show",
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
			label: "share " + label, text: "share", key: "share:start", hint: "machines you let in can use its shells",
			payload: shareStart,
		}}
	}

	m.mode = modePick
	m.pickFor = pickShare
	m.pick.setItems(items)
}

// selectShare carries out a row of the /share-namespace chooser. Sharing,
// showing and rotating show the address on a page of its own (see
// addressPage), then return to the menu; stopping returns to it at once.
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

	m.showMenu()

	if addr == "" {
		return m, nil
	}

	m.address = addr
	m.namespaces()

	return m, tea.Exec(m.addressPage(addr), func(err error) tea.Msg { return addressDone{err} })
}

// addressDone is the address page closing; err is why it couldn't show.
type addressDone struct{ err error }

// onAddressDone is back on the menu from the address page.
func (m Model) onAddressDone(msg addressDone) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.status = "show the address: " + msg.err.Error()
	}

	m.namespaces()

	return m, nil
}

// addressPage is the page that shows the address of the namespace the menu is
// in, addr, which updates whether the namespace still lets a machine in.
func (m Model) addressPage(addr string) *addressPage {
	api, ns := m.api, m.ns

	return &addressPage{
		label: m.nsLabel(ns),
		addr:  addr,
		window: func() string {
			list, err := api.Namespaces()
			if err == nil {
				for _, n := range list {
					if n.ID == ns && n.State == proto.StateLettingIn {
						return "The first machine to connect in the next 3 minutes is let in, for good."
					}
				}
			}

			return "The window has closed: show the address again to let in another machine."
		},
	}
}

// addressPage shows a shared namespace's address — the one place tm ever shows
// it — on a page of its own, which the menu runs with the terminal to itself
// (see tea.Exec). The address is one plain line the terminal wraps by itself,
// with nothing around it, so dragging over it or triple-clicking it copies the
// address and nothing else. The page is drawn in the alternate screen, as a
// pager's is, so the address doesn't stay in the scrollback; and it says
// whether the namespace still lets a machine in, as that changes.
type addressPage struct {
	label, addr string
	// window says whether the namespace lets a machine in now.
	window func() string

	in  io.Reader
	out io.Writer
}

func (p *addressPage) SetStdin(r io.Reader)  { p.in = r }
func (p *addressPage) SetStdout(w io.Writer) { p.out = w }
func (p *addressPage) SetStderr(io.Writer)   {}

// pageRefresh is how often the address page checks on the window, and on the
// terminal's size.
const pageRefresh = time.Second

// Run shows the page until a key is pressed.
func (p *addressPage) Run() error {
	fd := -1

	if f, ok := p.in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		fd = int(f.Fd())

		old, err := term.MakeRaw(fd)
		if err != nil {
			return err
		}

		defer func() { _ = term.Restore(fd, old) }()
	}

	_, _ = io.WriteString(p.out, ansi.SetModeAltScreenSaveCursor+ansi.HideCursor)
	defer func() { _, _ = io.WriteString(p.out, ansi.ShowCursor+ansi.ResetModeAltScreenSaveCursor) }()

	key := make(chan struct{})

	go func() {
		_, _ = p.in.Read(make([]byte, 64))

		close(key)
	}()

	size := func() int {
		if fd < 0 {
			return 0
		}

		w, _, _ := term.GetSize(fd)

		return w
	}

	window, width := p.window(), size()
	p.draw(window)

	tick := time.NewTicker(pageRefresh)
	defer tick.Stop()

	for {
		select {
		case <-key:
			return nil
		case <-tick.C:
			// A terminal resized redraws wrapped lines its own way: draw again.
			if w, wd := p.window(), size(); w != window || wd != width {
				window, width = w, wd
				p.draw(window)
			}
		}
	}
}

// draw paints the page: the address alone on its line, between blank ones.
func (p *addressPage) draw(window string) {
	lines := []string{
		"Address of " + p.label + ":",
		"",
		p.addr,
		"",
		"On another machine, run /connect in tm and paste it.",
		window,
		"Machines let in can use this namespace's shells, as you.",
		"Keep the address private. Rotating it shuts every machine out.",
		"",
		"Press any key to go back.",
	}

	_, _ = io.WriteString(p.out, ansi.CursorHomePosition+ansi.EraseEntireScreen+strings.Join(lines, "\r\n"))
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

// remoteMark is the mark a namespace on another machine is shown with, before
// its name or its machine's: "@", green while the machine is connected, and a
// dim "x" in its place while it can't be reached. Until that is known — the
// connection is coming up — the "@" is dim.
type remoteMark int

const (
	// markNone: not a namespace on another machine.
	markNone remoteMark = iota
	markOnline
	markConnecting
	markOffline
)

// markOf is the mark of namespace n.
func markOf(n proto.Namespace) remoteMark {
	switch {
	case !n.IsRemote():
		return markNone
	case n.State == "":
		return markOnline
	case n.State == proto.StateConnecting:
		return markConnecting
	default:
		return markOffline
	}
}

// glyph is the mark's character, "" for no mark.
func (k remoteMark) glyph() string {
	switch k {
	case markOnline, markConnecting:
		return "@"
	case markOffline:
		return "x"
	case markNone:
	}

	return ""
}

// style is the mark's color.
func (k remoteMark) style() lipgloss.Style {
	if k == markOnline {
		return styles().online
	}

	return styles().dim
}

// render is the mark in its color.
func (k remoteMark) render() string { return k.style().Render(k.glyph()) }

// nsHint is what a namespace's row in the choosers says about it: the host a
// remote one lives on, after its mark (see remoteMark), or that a local one
// is shared, and how it is doing.
func nsHint(n proto.Namespace) string {
	note := nsNote(n)
	if !n.IsRemote() {
		return note
	}

	if note == "" {
		return markOf(n).glyph() + " " + n.Remote.Host
	}

	return markOf(n).glyph() + " " + n.Remote.Host + ", " + note
}

// nsNote is what the header says after a namespace's name: that a local one is
// shared, and how it is doing.
func nsNote(n proto.Namespace) string {
	var parts []string

	if n.Shared && !n.IsRemote() {
		parts = append(parts, "shared")
	}

	if n.State != "" {
		parts = append(parts, n.State)
	}

	return strings.Join(parts, ", ")
}
