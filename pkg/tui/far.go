package tui

import (
	tea "charm.land/bubbletea/v2"
	"github.com/ysmood/tm/pkg/client"
	"github.com/ysmood/tm/pkg/proto"
)

// The directory picker reads this machine's directories itself, as it is
// typed in. Those of a namespace on another machine it has to ask that machine
// for, which takes a round trip — through a relay, a long one — so it asks in
// the background and lists what it has heard: each answer is kept for as long
// as the menu is open, and a directory asked about once is browsed and
// filtered from there, with no wait for a key.

// farAsk is one question to another machine: what the directory dir of
// namespace ns's machine holds, or — known — which directories its user goes
// to often.
type farAsk struct {
	ns    string
	dir   string
	known bool
}

// farAnswer is what is known of a farAsk: nothing until it is done, then what
// came back or why nothing did.
type farAnswer struct {
	done  bool
	err   error
	dirs  proto.Dirs
	list  proto.DirList
	asked bool
}

// farDirs is what the menu has heard of other machines' directories, and the
// questions it has yet to send. Every copy of the Model shares one: a picker's
// row source is bound to the Model that opened it, and an answer arrives at a
// later one.
type farDirs struct {
	answers map[farAsk]*farAnswer
	asks    []farAsk
}

func newFarDirs() *farDirs { return &farDirs{answers: map[farAsk]*farAnswer{}} }

// get is what is known of ask, which is asked — once — when nothing is.
func (f *farDirs) get(ask farAsk) farAnswer {
	a := f.answers[ask]
	if a == nil {
		a = &farAnswer{}
		f.answers[ask] = a
	}

	if !a.done && !a.asked {
		a.asked = true

		f.asks = append(f.asks, ask)
	}

	return *a
}

// peek is get without asking.
func (f *farDirs) peek(ask farAsk) farAnswer {
	if a := f.answers[ask]; a != nil {
		return *a
	}

	return farAnswer{}
}

// retry forgets the questions that failed, so the picker opening now asks
// them again: the other machine may be back.
func (f *farDirs) retry() {
	for ask, a := range f.answers {
		if a.done && a.err != nil {
			delete(f.answers, ask)
		}
	}
}

// farMsg carries the answer to a farAsk back into the menu.
type farMsg struct {
	ask  farAsk
	dirs proto.Dirs
	list proto.DirList
	err  error
}

// send is the command that asks what has yet to be asked, or nil.
func (f *farDirs) send(api client.API) tea.Cmd {
	if len(f.asks) == 0 {
		return nil
	}

	cmds := make([]tea.Cmd, 0, len(f.asks))

	for _, ask := range f.asks {
		cmds = append(cmds, func() tea.Msg {
			msg := farMsg{ask: ask}

			if ask.known {
				msg.dirs, msg.err = api.KnownDirs(ask.ns)
			} else {
				msg.list, msg.err = api.ListDir(ask.ns, ask.dir)
			}

			return msg
		})
	}

	f.asks = nil

	return tea.Batch(cmds...)
}

// onFar takes the answer to a question the directory picker asked, and lists
// it when that picker is still the one open. While Tab steps through the rows
// they stay as they are; what was learned is there for the next query.
func (m Model) onFar(msg farMsg) (tea.Model, tea.Cmd) {
	a := m.far.answers[msg.ask]
	if a == nil {
		return m, nil
	}

	a.done, a.err, a.dirs, a.list = true, msg.err, msg.dirs, msg.list

	if m.mode != modePick || !m.dirPicking() || m.dirNS != msg.ask.ns || m.tabbing {
		return m, nil
	}

	if msg.ask.known {
		m.pick.refresh(m.dirItems())
	} else {
		m.pick.refresh(m.pick.all)
	}

	return m, nil
}
