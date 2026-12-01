package service

import (
	"os"
	"strings"
	"testing"

	"github.com/ysmood/got"
)

// Installing writes the unit, enables and starts it; installing it unchanged
// again only makes sure it runs, and a changed unit is restarted.
func TestInstallSystemd(t *testing.T) {
	g := got.T(t)

	s, f := testService(t, ".tm", []string{"PATH=/bin"})
	f.answer = func(call string) (string, error) {
		switch {
		case strings.Contains(call, " is-enabled "):
			return "enabled", nil
		case strings.Contains(call, " show "):
			return "4321", nil
		}

		return "", nil
	}

	g.E(s.Install())
	g.Eq(f.calls, []string{
		"systemctl --user daemon-reload",
		"systemctl --user enable tm.service",
		"systemctl --user restart tm.service",
	})

	b, err := os.ReadFile(s.Where())
	g.E(err)
	g.Eq(string(b), s.systemdUnit())

	st, err := s.Status()
	g.E(err)
	g.Eq(st, State{Installed: true, Current: true, Loaded: true, PID: 4321})

	f.calls = nil
	g.E(s.Install())
	g.Eq(f.calls, []string{"systemctl --user enable tm.service", "systemctl --user start tm.service"})

	f.calls = nil
	removed, err := s.Uninstall()
	g.E(err)
	g.True(removed)
	g.Eq(f.calls, []string{"systemctl --user disable --now tm.service", "systemctl --user daemon-reload"})

	_, err = os.Stat(s.Where())
	g.True(os.IsNotExist(err))

	removed, err = s.Uninstall()
	g.E(err)
	g.False(removed)
}
