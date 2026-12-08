package service

import (
	"html"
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

	return s.bootstrap(s.Where())
}

// jobTarget is the on-demand job in its launchd domain.
func (s *Service) jobTarget() string { return domain() + "/" + s.jobLabel() }

// jobFile is where the on-demand job is kept: in the home, not with the
// agents, so launchd doesn't load it at login.
func (s *Service) jobFile() string { return filepath.Join(s.Paths.Home, "server.plist") }

// Start has launchd start the home's server. A process keeps the coalition of
// the app it was started from however it detaches — setsid, a new process
// group, being reparented to launchd — and macOS kills an app's whole coalition
// when the app is force quit: a server tm started itself from a terminal in an
// app, and every session's worker that server started, would go down with it.
// One launchd starts is in a coalition of its own, which the workers inherit.
//
// It kickstarts the agent when one is installed, and otherwise the job jobFile
// keeps, loading it first unless it is loaded, from that very file, already.
// A job whose server runs is left alone: that server answers soon, or exits on
// the server lock.
func (s *Service) Start() error {
	if _, err := os.Stat(s.Where()); err == nil {
		// An agent installed from a tm since moved runs a program that is gone:
		// it is installed again, for this tm, which starts the server.
		if s.programGone() {
			return s.Install()
		}

		if _, err := s.run("launchctl", "kickstart", s.target()); err == nil {
			return nil
		}
	}

	path, content := s.jobFile(), s.jobPlist()
	_, current := fileState(path, content)

	out, err := s.run("launchctl", "print", s.jobTarget())
	loaded := err == nil

	switch {
	case loaded && pidLine.MatchString(out):
		return nil
	case loaded && current:
		_, err := s.run("launchctl", "kickstart", s.jobTarget())

		return err
	case !current:
		if err := s.installFile(path, content); err != nil {
			return err
		}
	}

	if loaded {
		if _, err := s.run("launchctl", "bootout", s.jobTarget()); err != nil {
			return err
		}

		return s.bootstrap(path)
	}

	_, err = s.run("launchctl", "bootstrap", domain(), path)

	return err
}

// bootstrapTimeout bounds how long loading a job is retried: launchd can
// refuse it for a moment after the old one was unloaded.
const bootstrapTimeout = 5 * time.Second

// bootstrap loads the job in file, retrying while launchd refuses it.
func (s *Service) bootstrap(file string) error {
	deadline := time.Now().Add(bootstrapTimeout)

	for {
		_, err := s.run("launchctl", "bootstrap", domain(), file)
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

// agentProgram is where an agent's file gives the program it runs: the first
// of its ProgramArguments.
var agentProgram = regexp.MustCompile(`<key>ProgramArguments</key>\s*<array>\s*<string>([^<]*)</string>`)

// installedExe is the tm binary the agent's file runs, "" when it names none.
func installedExe(file string) string {
	m := agentProgram.FindStringSubmatch(file)
	if m == nil {
		return ""
	}

	return html.UnescapeString(m[1])
}

// pidLine is where `launchctl print` gives a running job's process id.
var pidLine = regexp.MustCompile(`(?m)^\s*pid = (\d+)$`)

// loaded reports whether launchd has the agent.
func (s *Service) loaded() bool {
	_, err := s.run("launchctl", "print", s.target())

	return err == nil
}
