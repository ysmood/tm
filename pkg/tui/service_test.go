package tui

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/ysmood/got"

	"github.com/ysmood/tm/pkg/service"
)

// fakeService stands in for the login service, recording what /service ran.
type fakeService struct {
	state service.State
	ran   []service.Action
	err   error
}

func (f *fakeService) Status() (service.State, error) { return f.state, nil }

func (f *fakeService) Manager() string { return "launchd" }

func (f *fakeService) Run(a service.Action) ([]string, error) {
	f.ran = append(f.ran, a)

	return []string{"did " + string(a), strings.Repeat("long ", 30)}, f.err
}

// openService runs /service from the main menu of a menu wide enough to read.
func openService(t *testing.T, svc Service) Model {
	t.Helper()

	m := send(New(newAPI(newStore(got.T(t), t))), tea.WindowSizeMsg{Width: 100, Height: 40})
	if svc != nil {
		m = m.WithService(svc)
	}

	return send(typeStr(m, "/service"), keyEnterMsg)
}

// pickedService picks the row of the /service chooser the cursor is on, runs
// the action in the background the way Bubble Tea would, and delivers its
// outcome.
func pickedService(g got.G, m Model) Model {
	next, cmd := m.Update(keyEnterMsg)
	m = next.(Model)
	g.Eq(m.mode, modeService)
	g.True(m.serviceBusy)
	g.Has(m.View().Content, "...")
	g.NotNil(cmd)

	return send(m, cmd())
}

// /service offers status, install and uninstall, status first, each saying how
// the service stands; picking one shows what it did.
func TestModelService(t *testing.T) {
	g := got.T(t)
	svc := &fakeService{}

	m := openService(t, svc)
	g.Eq(m.pickFor, pickService)
	g.Len(m.pick.all, 3)

	v := m.View().Content
	g.Has(v, "status")
	g.Has(v, "start the server at login, with launchd")
	g.Has(rowOf(g, v, "uninstall"), "not installed")

	m = pickedService(g, m) // the cursor starts on status
	g.Eq(svc.ran, []service.Action{service.ActionStatus})
	g.False(m.serviceBusy)

	v = m.View().Content
	g.Has(v, "service status")
	g.Has(v, "did status")
	g.Has(v, "long") // a long line wraps inside the box

	m = send(m, keyEnterMsg) // any key goes back
	g.Eq(m.mode, modePick)
	g.Eq(m.pickFor, pickMenu)

	m = openService(t, svc)
	m = pickedService(g, send(m, keyDownMsg)) // install
	g.Eq(svc.ran[len(svc.ran)-1], service.ActionInstall)
	g.Has(m.View().Content, "did install")
}

// The rows say whether the service is installed, and whether it is out of date.
func TestModelServiceHints(t *testing.T) {
	g := got.T(t)

	v := openService(t, &fakeService{state: service.State{Installed: true, Current: true}}).View().Content
	g.Has(rowOf(g, v, "start the server at login"), "installed")
	g.False(strings.Contains(rowOf(g, v, "stop starting"), "not installed"))

	v = openService(t, &fakeService{state: service.State{Installed: true}}).View().Content
	g.Has(rowOf(g, v, "start the server at login"), "out of date")
}

// An action that fails says why on its screen; one that finishes after the
// user left its screen says what it did in the header.
func TestModelServiceOutcome(t *testing.T) {
	g := got.T(t)

	m := pickedService(g, openService(t, &fakeService{err: errors.New("boom")}))
	g.Has(m.View().Content, "boom")

	m = openService(t, &fakeService{})
	next, cmd := m.Update(keyEnterMsg)
	m = send(next.(Model), keyEnterMsg) // leave the screen while it runs
	g.Eq(m.pickFor, pickMenu)

	again := send(typeStr(m, "/service"), keyEnterMsg)
	g.Eq(again.pickFor, pickMenu) // one action at a time
	g.Has(again.status, "still running")

	m = send(m, cmd())
	g.Eq(m.mode, modePick)
	g.Eq(m.status, "did status")
}

// Without a login service — tm has no service manager for the system — /service
// says so.
func TestModelServiceNone(t *testing.T) {
	g := got.T(t)

	m := openService(t, nil)
	g.Eq(m.pickFor, pickMenu)
	g.Has(m.status, "no login service")
}
