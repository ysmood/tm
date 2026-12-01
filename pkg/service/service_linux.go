package service

import (
	"os"
	"os/user"
	"path/filepath"
	"strconv"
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
	st := State{Running: s.running()}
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

// Hints is what to tell the user after installing: that a user's systemd only
// runs once they log in, unless lingering is on.
func (s *Service) Hints() []string {
	u, err := user.Current()
	if err != nil {
		return nil
	}

	if _, err := os.Stat(filepath.Join("/var/lib/systemd/linger", u.Username)); err == nil {
		return nil
	}

	return []string{"To start it at boot rather than at login, run: loginctl enable-linger"}
}
