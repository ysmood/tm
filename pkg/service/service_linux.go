package service

import (
	"fmt"
	"math/rand/v2"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
)

// Manager names the service manager the service is kept by.
func (s *Service) Manager() string { return "systemd" }

// unit is the service's systemd unit name.
func (s *Service) unit() string { return s.Name + ".service" }

// Where is the systemd unit's file.
func (s *Service) Where() string { return filepath.Join(s.configDir, "systemd", "user", s.unit()) }

// systemctl runs systemctl on the user's own service manager.
func (s *Service) systemctl(args ...string) (string, error) {
	return s.run("systemctl", append([]string{"--user"}, args...)...)
}

// Install writes the unit, enables it and starts it, which starts the server
// unless one is running already. A unit that changed is restarted, so the
// change takes effect.
func (s *Service) Install() error {
	_, current := fileState(s.Where(), s.systemdUnit())

	if !current {
		if err := s.installFile(s.Where(), s.systemdUnit()); err != nil {
			return err
		}

		if _, err := s.systemctl("daemon-reload"); err != nil {
			return err
		}
	}

	if _, err := s.systemctl("enable", s.unit()); err != nil {
		return err
	}

	op := "start"
	if !current {
		op = "restart"
	}

	_, err := s.systemctl(op, s.unit())

	return err
}

// Start has the user's systemd start the home's server. A process keeps the
// cgroup of the app it was started from however it detaches, and a cgroup can
// be killed whole — by systemd-oomd under memory pressure, say: a server tm
// started itself from a terminal in an app, and every session's worker that
// server started, would go down with the app's. One systemd starts is in a
// cgroup of its own, which the workers inherit.
//
// It starts the unit when one is installed, and otherwise a transient one.
// Each transient unit is named anew: one whose server stopped stays loaded for
// as long as workers it started run in its cgroup, and systemd won't load
// another under its name.
func (s *Service) Start() error {
	if _, err := os.Stat(s.Where()); err == nil {
		// A unit installed from a tm since moved runs a program that is gone: it
		// is installed again, for this tm, which starts the server.
		if s.programGone() {
			return s.Install()
		}

		if _, err := s.systemctl("start", s.unit()); err == nil {
			return nil
		}
	}

	if err := os.MkdirAll(s.Paths.Home, 0o700); err != nil {
		return err
	}

	unit := fmt.Sprintf("%s-%08x.service", s.jobName(), rand.Uint32())

	_, err := s.run("systemd-run", s.systemdRunArgs(unit)...)

	return err
}

// Uninstall disables and stops the unit, which ends the server it runs, and
// removes its file. It reports whether there was anything to remove.
func (s *Service) Uninstall() (bool, error) {
	if _, err := os.Stat(s.Where()); os.IsNotExist(err) {
		return false, nil
	}

	if _, err := s.systemctl("disable", "--now", s.unit()); err != nil {
		return true, err
	}

	if err := os.Remove(s.Where()); err != nil {
		return true, err
	}

	_, err := s.systemctl("daemon-reload")

	return true, err
}

// Status reports what is installed and running.
func (s *Service) Status() (State, error) {
	st := State{Running: s.running(), LingerOff: !s.lingering()}
	st.Installed, st.Current = fileState(s.Where(), s.systemdUnit())

	if !st.Installed {
		return st, nil
	}

	out, _ := s.systemctl("is-enabled", s.unit())
	st.Loaded = out == "enabled"

	if out, err := s.systemctl("show", "--property=MainPID", "--value", s.unit()); err == nil {
		st.PID, _ = strconv.Atoi(out)
	}

	return st, nil
}

// lingering reports whether the user's systemd runs from boot to shutdown,
// rather than from their login to their logout. Not knowing who the user is,
// it says yes, so tm doesn't advise on what it couldn't check.
func (s *Service) lingering() bool {
	u, err := user.Current()
	if err != nil {
		return true
	}

	_, err = os.Stat(filepath.Join(s.lingerDir, u.Username))

	return err == nil
}

// installedExe is the tm binary the unit's file runs, "" when it names none:
// its ExecStart's program, as systemdQuote wrote it.
func installedExe(file string) string {
	for line := range strings.Lines(file) {
		v, ok := strings.CutPrefix(strings.TrimSpace(line), "ExecStart=")
		if !ok {
			continue
		}

		v, ok = strings.CutSuffix(v, " server")
		if !ok || len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
			return ""
		}

		v = strings.ReplaceAll(v[1:len(v)-1], "$$", "$")
		v = strings.NewReplacer(`\\`, `\`, `\"`, `"`).Replace(v)

		return strings.ReplaceAll(v, "%%", "%")
	}

	return ""
}
