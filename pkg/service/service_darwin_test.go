package service

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/ysmood/got"
)

// Installing writes the agent and loads it; installing it unchanged again
// leaves the running server alone, and a changed agent is reloaded.
func TestInstallLaunchd(t *testing.T) {
	g := got.T(t)

	s, f := testService(t, ".tm", []string{"PATH=/bin"})
	loaded := false
	f.answer = func(call string) (string, error) {
		switch {
		case strings.HasPrefix(call, "launchctl print"):
			if loaded {
				return "\tstate = running\n\tpid = 4321\n", nil
			}

			return "", errors.New("not found")
		case strings.HasPrefix(call, "launchctl bootstrap"):
			loaded = true
		case strings.HasPrefix(call, "launchctl bootout"):
			loaded = false
		}

		return "", nil
	}

	g.E(s.Install())
	g.Eq(f.calls[len(f.calls)-1], "launchctl bootstrap "+domain()+" "+s.Where())

	b, err := os.ReadFile(s.Where())
	g.E(err)
	g.Eq(string(b), s.launchdPlist())

	st, err := s.Status()
	g.E(err)
	g.Eq(st, State{Installed: true, Current: true, Loaded: true, PID: 4321})

	// Unchanged and loaded: launchd isn't touched, beyond asking. The fake
	// server isn't running, so launchd is asked to start it.
	f.calls = nil

	g.E(s.Install())
	g.Eq(f.calls, []string{"launchctl print " + s.target(), "launchctl kickstart " + s.target()})

	// Changed: reloaded.
	s.Exe = "/usr/local/bin/tm"
	f.calls = nil

	g.E(s.Install())
	g.Eq(f.calls[1:], []string{"launchctl bootout " + s.target(), "launchctl bootstrap " + domain() + " " + s.Where()})

	removed, err := s.Uninstall()
	g.E(err)
	g.True(removed)
	g.False(loaded)

	_, err = os.Stat(s.Where())
	g.True(os.IsNotExist(err))

	removed, err = s.Uninstall()
	g.E(err)
	g.False(removed)
}
