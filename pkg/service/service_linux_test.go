package service

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ysmood/got"
)

// The systemctl calls these tests expect more than once: after a unit file
// changed, and to have the unit start at login.
const (
	daemonReload = "systemctl --user daemon-reload"
	enableUnit   = "systemctl --user enable tm.service"
)

// Installing writes the unit, enables and starts it; installing it unchanged
// again only makes sure it runs, and a changed unit is restarted.
func TestInstallSystemd(t *testing.T) {
	g := got.T(t)

	s, f := testService(t, ".tm", []string{testPATH})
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
		daemonReload,
		enableUnit,
		"systemctl --user restart tm.service",
	})

	b, err := os.ReadFile(s.Where())
	g.E(err)
	g.Eq(string(b), s.systemdUnit())

	st, err := s.Status()
	g.E(err)
	g.Eq(st, State{Installed: true, Current: true, Loaded: true, LingerOff: true, PID: 4321})

	f.calls = nil

	g.E(s.Install())
	g.Eq(f.calls, []string{enableUnit, "systemctl --user start tm.service"})

	f.calls = nil
	removed, err := s.Uninstall()
	g.E(err)
	g.True(removed)
	g.Eq(f.calls, []string{"systemctl --user disable --now tm.service", daemonReload})

	_, err = os.Stat(s.Where())
	g.True(os.IsNotExist(err))

	removed, err = s.Uninstall()
	g.E(err)
	g.False(removed)
}

// Once the service is installed, its status says when the user's systemd runs
// only while they are logged in, and how to have it run from boot.
func TestStatusLinger(t *testing.T) {
	g := got.T(t)

	s, f := testService(t, ".tm", nil)
	f.answer = func(call string) (string, error) {
		if strings.Contains(call, " is-enabled ") {
			return "enabled", nil
		}

		return "", nil
	}

	const stopped = "server   not running"

	lines, err := s.Run(ActionStatus)
	g.E(err)
	g.Eq(lines, []string{"service  not installed", stopped})

	g.E(s.installFile(s.Where(), s.systemdUnit()))

	enabled := "service  " + s.Where() + " (systemd, enabled)"

	lines, err = s.Run(ActionStatus)
	g.E(err)
	g.Eq(lines, []string{
		enabled,
		stopped,
		"linger   not enabled: the server starts at login and stops at logout",
		enableLinger,
	})

	u, err := user.Current()
	g.E(err)
	g.E(os.MkdirAll(s.lingerDir, 0o755))
	g.E(os.WriteFile(filepath.Join(s.lingerDir, u.Username), nil, 0o600))

	lines, err = s.Run(ActionStatus)
	g.E(err)
	g.Eq(lines, []string{enabled, stopped})
}

// With no unit installed, Start runs the server as a transient unit, named
// anew each time; with one installed, it starts that, and falls back to a
// transient one when systemd won't.
func TestStartSystemd(t *testing.T) {
	g := got.T(t)

	s, f := testService(t, ".tm", []string{testPATH})

	g.E(s.Start())
	g.Len(f.calls, 1)
	g.Has(f.calls[0], "systemd-run --user --quiet --collect --unit=tm-server-")
	g.Has(f.calls[0], " -- /opt/tm bin/tm server")

	first := f.calls[0]
	f.calls = nil

	g.E(s.Start())
	g.Neq(f.calls[0], first)

	s.Exe = testExe(t)
	g.E(s.installFile(s.Where(), s.systemdUnit()))

	f.calls = nil

	g.E(s.Start())
	g.Eq(f.calls, []string{"systemctl --user start tm.service"})

	f.answer = func(call string) (string, error) {
		if strings.HasPrefix(call, "systemctl ") {
			return "", errors.New("unit tm.service is masked")
		}

		return "", nil
	}
	f.calls = nil

	g.E(s.Start())
	g.Len(f.calls, 2)
	g.Has(f.calls[1], "systemd-run --user ")
}

// A unit installed from a tm since moved runs a program that is gone: Start
// installs it again, for this tm, which restarts it.
func TestStartSystemdMoved(t *testing.T) {
	g := got.T(t)

	s, f := testService(t, ".tm", []string{testPATH})
	s.Exe = "/gone/tm"
	g.E(s.installFile(s.Where(), s.systemdUnit()))
	g.True(s.programGone())

	s.Exe = testExe(t)

	g.E(s.Start())
	g.Eq(f.calls, []string{
		daemonReload,
		enableUnit,
		"systemctl --user restart tm.service",
	})

	b, err := os.ReadFile(s.Where())
	g.E(err)
	g.Eq(string(b), s.systemdUnit())
	g.False(s.programGone())
}

// The unit's file names the program it runs, as written, quoting and all.
func TestInstalledExeSystemd(t *testing.T) {
	g := got.T(t)

	s, _ := testService(t, ".tm", []string{testPATH})
	s.Exe = `/opt/a "b" \c $d 100%/tm`

	g.Eq(installedExe(s.systemdUnit()), s.Exe)
	g.Eq(installedExe("[Service]\n"), "")
}
