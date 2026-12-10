package tui

import (
	"context"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// Upgrader installs tm's latest release over this tm (see package upgrade), as
// /self-upgrade does.
type Upgrader interface {
	// Upgrade installs the latest release, returning the version this tm was and
	// is now: the same one when it was the latest already.
	Upgrade(ctx context.Context) (from, to string, err error)
}

// WithUpgrader gives the menu what /self-upgrade installs the latest release with.
// Without one, /self-upgrade says this tm can't upgrade itself.
func (m Model) WithUpgrader(u Upgrader) Model {
	m.upgrader = u

	return m
}

// upgradeTimeout bounds finding, downloading and installing a release.
const upgradeTimeout = 5 * time.Minute

// upgradeDone carries an upgrade's outcome back from the background, where it
// ran — with how restarting the server went, when there was a new release.
type upgradeDone struct {
	from, to   string
	err        error
	restartErr error
}

// stopServer is /stop-server: the server stops, the sessions keep running, and
// the menu leaves as it does whenever the server is stopped — the next tm
// starts it again.
func (m Model) stopServer() (tea.Model, tea.Cmd) {
	if err := m.api.StopServer(); err != nil {
		m.status = err.Error()

		return m, nil
	}

	m.result = Result{Action: ActionServerStopped}
	m.quit = true

	return m, tea.Quit
}

// showUpgrade is /self-upgrade: it installs the latest release in the background,
// then restarts the server from it, on a screen that says how it went — or, if
// it did, quits for app.Run to start tm again from the new binary.
func (m Model) showUpgrade() (tea.Model, tea.Cmd) {
	if m.upgrader == nil {
		m.status = "this tm can't upgrade itself"

		return m, nil
	}

	m.mode = modeUpgrade
	m.upgradeBusy = true
	m.upgradeLines = nil

	up, api := m.upgrader, m.api

	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), upgradeTimeout)
		defer cancel()

		from, to, err := up.Upgrade(ctx)
		done := upgradeDone{from: from, to: to, err: err}

		if err == nil && to != from {
			done.restartErr = api.RestartServer()
		}

		return done
	}
}

// onUpgradeDone shows what the upgrade did, or quits to start the new tm.
func (m Model) onUpgradeDone(msg upgradeDone) (tea.Model, tea.Cmd) {
	m.upgradeBusy = false

	switch {
	case msg.err != nil:
		m.upgradeLines = []string{msg.err.Error()}
	case msg.to == msg.from:
		m.upgradeLines = []string{"tm " + msg.from + " is the latest release."}
	case msg.restartErr != nil:
		m.upgradeLines = []string{
			"Installed tm " + msg.to + ", but the server didn't restart: " + msg.restartErr.Error(),
			"Run /stop-server, then tm again.",
		}
	default:
		m.result = Result{Action: ActionUpgraded, Version: msg.to}
		m.quit = true

		return m, tea.Quit
	}

	return m, nil
}

// viewUpgrade shows the upgrade running, or what it did.
func (m Model) viewUpgrade() string {
	th := styles()
	inner := m.width - boxChrome

	lines := m.upgradeLines
	footer := "press any key to go back"

	if m.upgradeBusy {
		lines = []string{"Looking for a newer release, to install and restart tm with" + ellipsis}
		footer = "the server restarts once it is installed; your sessions keep running"
	}

	var b strings.Builder

	for i, l := range lines {
		if i > 0 {
			b.WriteString("\n")
		}

		b.WriteString(ansi.Wrap(l, inner, ""))
	}

	return m.box("tm - upgrade", []string{b.String()}) + "\n" + th.dim.Render(footer)
}
