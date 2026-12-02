package service

import (
	"fmt"
	"time"

	"github.com/ysmood/tm/pkg/proto"
)

// Action is what `tm service` and the menu's /service do.
type Action string

// The actions, as `tm service` names them.
const (
	ActionStatus    Action = "status"
	ActionInstall   Action = "install"
	ActionUninstall Action = "uninstall"
)

// Actions is every action, in the order they are offered.
var Actions = []Action{ActionStatus, ActionInstall, ActionUninstall}

// Run carries out a and returns what to tell the user, a line each.
func (s *Service) Run(a Action) ([]string, error) {
	switch a {
	case ActionStatus:
		return s.statusLines()
	case ActionInstall:
		return s.install()
	case ActionUninstall:
		return s.uninstall()
	default:
		return nil, fmt.Errorf("unknown action %q: use install, uninstall or status", a)
	}
}

// install installs the service, then waits for the server it starts.
func (s *Service) install() ([]string, error) {
	before, err := s.Status()
	if err != nil {
		return nil, err
	}

	if err := s.Install(); err != nil {
		return nil, err
	}

	var lines []string

	if before.Installed && before.Current && before.Loaded {
		lines = append(lines, "Already installed: "+s.Where())
	} else {
		lines = append(lines, "Installed "+s.Where())
	}

	if before.Running && before.PID == 0 {
		// The server tm started on demand holds the home, so the service's exited
		// at once. Stopping that one to hand over would cut off every terminal
		// attached to it; the service runs the next one instead.
		lines = append(lines, "The tm server starts at login from now on. "+
			"The one tm started earlier keeps serving until then.")
	} else {
		if err := s.waitServer(); err != nil {
			return lines, err
		}

		lines = append(lines, "The tm server starts at login from now on, and is running.")
	}

	if before.LingerOff {
		lines = append(lines, enableLinger)
	}

	return lines, nil
}

// enableLinger is the advice for a user whose systemd runs only while they are
// logged in.
const enableLinger = "To start the server at boot, and keep it running after you log out, run: loginctl enable-linger"

// uninstall removes the service. The server the service manager ran ends as if
// it crashed, so whatever was attached reconnects to a server started on
// demand.
func (s *Service) uninstall() ([]string, error) {
	removed, err := s.Uninstall()
	if err != nil {
		return nil, err
	}

	if !removed {
		return []string{"The tm service is not installed."}, nil
	}

	return []string{
		"Removed " + s.Where(),
		"The tm server no longer starts at login. Your sessions keep running.",
	}, nil
}

// statusLines says whether the service is installed, and whether a server runs.
// On Linux it also says when the user's systemd runs only while they are logged
// in, and how to have it run from boot.
func (s *Service) statusLines() ([]string, error) {
	st, err := s.Status()
	if err != nil {
		return nil, err
	}

	var lines []string

	switch {
	case !st.Installed:
		lines = append(lines, "service  not installed")
	case st.Loaded:
		lines = append(lines, fmt.Sprintf("service  %s (%s, enabled)", s.Where(), s.Manager()))
	default:
		lines = append(lines, fmt.Sprintf("service  %s (%s, not enabled)", s.Where(), s.Manager()))
	}

	switch {
	case st.PID > 0:
		lines = append(lines, fmt.Sprintf("server   running, pid %d, started by the service", st.PID))
	case st.Running:
		lines = append(lines, "server   running, started by tm")
	default:
		lines = append(lines, "server   not running")
	}

	if st.Installed && st.LingerOff {
		lines = append(lines, "linger   not enabled: the server starts at login and stops at logout")
	}

	if st.Installed && !st.Current {
		lines = append(lines, "The service was installed from another tm binary or version: install it again to update it.")
	}

	if st.Installed && st.LingerOff {
		lines = append(lines, enableLinger)
	}

	return lines, nil
}

// startTimeout bounds how long install waits for the service's server to answer.
const startTimeout = 10 * time.Second

// waitServer waits for the home's server to answer, without starting one.
func (s *Service) waitServer() error {
	addr := proto.ServerAddr(s.Paths)
	deadline := time.Now().Add(startTimeout)

	for {
		nc, err := proto.Dial(addr)
		if err == nil {
			return nc.Close()
		}

		if time.Now().After(deadline) {
			return fmt.Errorf("the service did not start the tm server (see %s): %w", s.Paths.ServerLog(), err)
		}

		time.Sleep(50 * time.Millisecond)
	}
}
