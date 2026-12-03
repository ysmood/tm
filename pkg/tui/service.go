package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ysmood/tm/pkg/service"
)

// Service is this machine's login service for the tm server (see package
// service), as /service manages it.
type Service interface {
	// Status reports what is installed and running.
	Status() (service.State, error)
	// Run carries out an action and returns what to tell the user, a line each.
	Run(a service.Action) ([]string, error)
	// Manager names the service manager the service is kept by.
	Manager() string
}

// WithService gives the menu the login service /service manages. Without one,
// /service says there is none.
func (m Model) WithService(s Service) Model {
	m.svc = s

	return m
}

// serviceDone carries an action's outcome back from the background, where it
// ran: installing waits for the server to start.
type serviceDone struct {
	action service.Action
	lines  []string
	err    error
}

// showService opens /service: a chooser of its actions, each saying how it
// stands. Status comes first, so an Enter typed out of habit changes nothing.
func (m *Model) showService() {
	if m.svc == nil {
		m.status = "no login service on this system"

		return
	}

	if m.serviceBusy {
		m.status = "service " + string(m.serviceAction) + " is still running"

		return
	}

	st, err := m.svc.Status()
	if err != nil {
		m.status = err.Error()

		return
	}

	installHint := ""

	switch {
	case st.Installed && !st.Current:
		installHint = "out of date"
	case st.Installed:
		installHint = "installed"
	}

	uninstallHint := ""
	if !st.Installed {
		uninstallHint = "not installed"
	}

	items := []pickerItem{
		{
			label: "status", desc: "is it installed, and is the server running?", key: "service:status",
			payload: service.ActionStatus,
		},
		{
			label: "install", desc: "start the server at login, with " + m.svc.Manager(), key: "service:install",
			hint: installHint, payload: service.ActionInstall,
		},
		{
			label: "uninstall", desc: "stop starting the server at login; sessions keep running",
			hint: uninstallHint, payload: service.ActionUninstall,
		},
	}

	for i := range items {
		items[i].brief, items[i].labelWidth = true, len("uninstall")
	}

	m.mode = modePick
	m.pickFor = pickService
	m.pick.setItems(items)
}

// selectService runs the picked action in the background, on a screen that
// shows its outcome once it is done.
func (m Model) selectService(a service.Action) (tea.Model, tea.Cmd) {
	m.mode = modeService
	m.serviceAction = a
	m.serviceLines = nil
	m.serviceBusy = true

	svc := m.svc

	return m, func() tea.Msg {
		lines, err := svc.Run(a)

		return serviceDone{action: a, lines: lines, err: err}
	}
}

// onServiceDone shows an action's outcome — on its screen, or, when the user
// left it meanwhile, in the header.
func (m Model) onServiceDone(msg serviceDone) (tea.Model, tea.Cmd) {
	m.serviceBusy = false
	m.serviceLines = msg.lines

	if msg.err != nil {
		m.serviceLines = append(m.serviceLines, msg.err.Error())
	}

	if m.mode == modeService {
		return m, nil
	}

	switch {
	case msg.err != nil:
		m.status = "service " + string(msg.action) + ": " + msg.err.Error()
	case len(msg.lines) > 0:
		m.status = msg.lines[0]
	}

	return m, nil
}

// viewService shows what a /service action did, wrapped to fit the box.
func (m Model) viewService() string {
	th := styles()
	inner := m.width - boxChrome

	var b strings.Builder

	b.WriteString(th.session.Render("service " + string(m.serviceAction)))

	lines := m.serviceLines
	if m.serviceBusy {
		lines = []string{"…"}
	}

	for _, l := range lines {
		b.WriteString("\n")
		b.WriteString(ansi.Wrap(l, inner, ""))
	}

	return m.box("tm — service", []string{b.String()}) + "\n" + th.dim.Render("press any key to go back")
}
