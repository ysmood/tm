package tui

import (
	"context"
	"errors"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/ysmood/got"
)

// newer is the release the fake upgrades install.
const newer = "v1.1.0"

// fakeUpgrader stands in for installing a release: it reports going from
// version from to to, or failing with err.
type fakeUpgrader struct {
	from, to string
	err      error
}

func (f fakeUpgrader) Upgrade(context.Context) (string, string, error) { return f.from, f.to, f.err }

// upgraded runs /self-upgrade with up, its server requests going to server, the way
// Bubble Tea would: the menu waits on the upgrade screen, ignoring keys, until
// the upgrade's outcome arrives.
func upgraded(t *testing.T, up Upgrader, server func(string) error) Model {
	t.Helper()
	g := got.T(t)

	api := newAPI(newStore(g, t))
	api.server = server

	m := send(New(api).WithUpgrader(up), tea.WindowSizeMsg{Width: 100, Height: 40})

	next, cmd := typeStr(m, "/self-upgrade").Update(keyEnterMsg)
	m = next.(Model)
	g.Eq(m.mode, modeUpgrade)
	g.True(m.upgradeBusy)
	g.Has(m.View().Content, "Looking for a newer release")

	m = send(m, keyEnterMsg) // a key while it runs changes nothing
	g.Eq(m.mode, modeUpgrade)
	g.NotNil(cmd)

	return send(m, cmd())
}

// A newer release is installed, the server restarts from it, and the menu
// quits for tm to start again from the new binary.
func TestModelUpgrade(t *testing.T) {
	g := got.T(t)

	var reqs []string

	m := upgraded(t, fakeUpgrader{from: "v1.0.0", to: newer}, func(req string) error {
		reqs = append(reqs, req)

		return nil
	})

	g.True(m.quit)
	g.Eq(m.Result(), Result{Action: ActionUpgraded, Version: newer})
	g.Eq(reqs, []string{"restart"})
}

// With nothing newer, or when something fails, the upgrade screen says so and
// any key goes back; the server isn't touched unless a release was installed.
func TestModelUpgradeNot(t *testing.T) {
	g := got.T(t)

	var reqs []string

	record := func(req string) error {
		reqs = append(reqs, req)

		return errors.New("no answer")
	}

	m := upgraded(t, fakeUpgrader{from: newer, to: newer}, record)
	g.False(m.quit)
	g.Has(m.View().Content, "tm "+newer+" is the latest release.")
	g.Len(reqs, 0)
	g.Eq(send(m, keyEnterMsg).mode, modePick)

	m = upgraded(t, fakeUpgrader{err: errors.New("offline")}, record)
	g.Has(m.View().Content, "offline")
	g.Len(reqs, 0)

	m = upgraded(t, fakeUpgrader{from: "v1.0.0", to: newer}, record)
	g.False(m.quit)
	g.Has(m.View().Content, "Installed tm "+newer+", but the server didn't restart: no answer")
	g.Eq(reqs, []string{"restart"})
}

// Without an upgrader, /self-upgrade says this tm can't upgrade itself.
func TestModelUpgradeUnavailable(t *testing.T) {
	g := got.T(t)

	m := send(New(newAPI(newStore(g, t))), tea.WindowSizeMsg{Width: 100, Height: 40})
	m = send(typeStr(m, "/self-upgrade"), keyEnterMsg)
	g.Eq(m.mode, modePick)
	g.Has(m.View().Content, "can't upgrade itself")
}

// /stop-server stops the server and quits, as the menu does whenever the server
// is stopped; a failure stays in the menu, saying why.
func TestModelStopServer(t *testing.T) {
	g := got.T(t)

	var reqs []string

	api := newAPI(newStore(g, t))
	api.server = func(req string) error {
		reqs = append(reqs, req)

		return nil
	}

	m := send(New(api), tea.WindowSizeMsg{Width: 100, Height: 40})
	m = send(typeStr(m, "/stop-server"), keyEnterMsg)
	g.True(m.quit)
	g.Eq(m.Result().Action, ActionServerStopped)
	g.Eq(reqs, []string{"stop"})

	api.server = func(string) error { return errors.New("refused") }
	m = send(New(api), tea.WindowSizeMsg{Width: 100, Height: 40})
	m = send(typeStr(m, "/stop-server"), keyEnterMsg)
	g.False(m.quit)
	g.Has(m.View().Content, "refused")
}
