package service

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"
)

// Manager names the service manager the service is kept by.
func (s *Service) Manager() string { return "launchd" }

// Where is the launchd agent's file.
func (s *Service) Where() string {
	return filepath.Join(s.home, "Library", "LaunchAgents", s.launchdLabel()+".plist")
}

// domain is the launchd domain of the user's login session, where agents run.
func domain() string { return "gui/" + strconv.Itoa(os.Getuid()) }

// target is the service in its launchd domain.
func (s *Service) target() string { return domain() + "/" + s.launchdLabel() }

// Install writes the agent and loads it, which starts the server unless one
// is running already. An agent loaded from an older file is reloaded.
func (s *Service) Install() error {
	_, current := fileState(s.Where(), s.launchdPlist())
	loaded := s.loaded()

	if current && loaded {
		if s.running() {
			return nil
		}

		_, err := s.run("launchctl", "kickstart", s.target())

		return err
	}

	if err := s.installFile(s.Where(), s.launchdPlist()); err != nil {
		return err
	}

	if loaded {
		if _, err := s.run("launchctl", "bootout", s.target()); err != nil {
			return err
		}
	}

	return s.bootstrap()
}

// bootstrapTimeout bounds how long loading the agent is retried: launchd can
// refuse it for a moment after the old one was unloaded.
const bootstrapTimeout = 5 * time.Second

func (s *Service) bootstrap() error {
	deadline := time.Now().Add(bootstrapTimeout)

	for {
		_, err := s.run("launchctl", "bootstrap", domain(), s.Where())
		if err == nil || time.Now().After(deadline) {
			return err
		}

		time.Sleep(200 * time.Millisecond)
	}
}

// Uninstall unloads the agent, which ends the server it runs, and removes its
// file. It reports whether there was anything to remove.
func (s *Service) Uninstall() (bool, error) {
	loaded := s.loaded()

	if loaded {
		if _, err := s.run("launchctl", "bootout", s.target()); err != nil {
			return true, err
		}
	}

	err := os.Remove(s.Where())
	if os.IsNotExist(err) {
		return loaded, nil
	}

	return true, err
}

// Status reports what is installed and running.
func (s *Service) Status() (State, error) {
	st := State{Running: s.running()}
	st.Installed, st.Current = fileState(s.Where(), s.launchdPlist())

	if out, err := s.run("launchctl", "print", s.target()); err == nil {
		st.Loaded = true

		if m := pidLine.FindStringSubmatch(out); m != nil {
			st.PID, _ = strconv.Atoi(m[1])
		}
	}

	return st, nil
}

// pidLine is where `launchctl print` gives a running job's process id.
var pidLine = regexp.MustCompile(`(?m)^\s*pid = (\d+)$`)

// loaded reports whether launchd has the agent.
func (s *Service) loaded() bool {
	_, err := s.run("launchctl", "print", s.target())

	return err == nil
}

// Hints is what to tell the user after installing: nothing on macOS.
func (s *Service) Hints() []string { return nil }
