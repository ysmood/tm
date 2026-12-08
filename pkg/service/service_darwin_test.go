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

	s, f := testService(t, ".tm", []string{testPATH})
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

// With no agent installed, Start loads a job of its own from the home, which
// starts the server; asked again it only kickstarts the job, leaves it alone
// while its server runs, and reloads it once its file would change. With an
// agent installed, it kickstarts the agent.
func TestStartLaunchd(t *testing.T) {
	g := got.T(t)

	s, f := testService(t, ".tm", []string{testPATH})
	loaded, running := false, false
	f.answer = func(call string) (string, error) {
		switch {
		case call == "launchctl print "+s.jobTarget():
			if !loaded {
				return "", errors.New("not found")
			}

			if running {
				return "\tstate = running\n\tpid = 4321\n", nil
			}

			return "\tstate = not running\n", nil
		case strings.HasPrefix(call, "launchctl bootstrap"):
			loaded = true
		case strings.HasPrefix(call, "launchctl bootout"):
			loaded = false
		}

		return "", nil
	}

	printJob := "launchctl print " + s.jobTarget()
	bootstrapJob := "launchctl bootstrap " + domain() + " " + s.jobFile()

	g.E(s.Start())
	g.Eq(f.calls, []string{printJob, bootstrapJob})

	b, err := os.ReadFile(s.jobFile())
	g.E(err)
	g.Eq(string(b), s.jobPlist())

	f.calls = nil

	g.E(s.Start())
	g.Eq(f.calls, []string{printJob, "launchctl kickstart " + s.jobTarget()})

	running = true
	f.calls = nil

	g.E(s.Start())
	g.Eq(f.calls, []string{printJob})

	running = false
	s.Exe = "/usr/local/bin/tm"
	f.calls = nil

	g.E(s.Start())
	g.Eq(f.calls, []string{printJob, "launchctl bootout " + s.jobTarget(), bootstrapJob})

	s.Exe = testExe(t)
	g.E(s.installFile(s.Where(), s.launchdPlist()))

	f.calls = nil

	g.E(s.Start())
	g.Eq(f.calls, []string{"launchctl kickstart " + s.target()})
}

// An agent installed from a tm since moved runs a program that is gone, which
// launchd can't start and a kickstart of never answers: Start installs it
// again, for this tm, instead.
func TestStartLaunchdMoved(t *testing.T) {
	g := got.T(t)

	s, f := testService(t, ".tm", []string{testPATH})
	s.Exe = "/gone/tm"
	g.E(s.installFile(s.Where(), s.launchdPlist()))
	g.True(s.programGone())

	f.answer = func(call string) (string, error) {
		if strings.HasPrefix(call, "launchctl kickstart") {
			return "", errors.New("a kickstart of a gone program never answers")
		}

		return "", nil
	}

	s.Exe = testExe(t)

	g.E(s.Start())
	g.Eq(f.calls, []string{
		"launchctl print " + s.target(),
		"launchctl bootout " + s.target(),
		"launchctl bootstrap " + domain() + " " + s.Where(),
	})

	b, err := os.ReadFile(s.Where())
	g.E(err)
	g.Eq(string(b), s.launchdPlist())
	g.False(s.programGone())
}

// The agent's file names the program it runs, as written, & and all.
func TestInstalledExeLaunchd(t *testing.T) {
	g := got.T(t)

	s, _ := testService(t, ".tm", []string{testPATH})
	s.Exe = "/Apps/R&D <x>/tm"

	g.Eq(installedExe(s.launchdPlist()), s.Exe)
	g.Eq(installedExe("<plist/>"), "")
}

// Where launchd won't take the job — a user logged in over ssh alone has no
// GUI domain — Start fails at once, for tm to start the server itself.
func TestStartLaunchdRefused(t *testing.T) {
	g := got.T(t)

	s, f := testService(t, ".tm", []string{testPATH})
	f.answer = func(string) (string, error) { return "", errors.New("125: Domain does not support specified action") }

	g.Err(s.Start())
	g.Eq(f.calls, []string{
		"launchctl print " + s.jobTarget(),
		"launchctl bootstrap " + domain() + " " + s.jobFile(),
	})
}
