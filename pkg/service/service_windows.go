package service

import (
	"errors"

	"golang.org/x/sys/windows/registry"

	"github.com/ysmood/tm/pkg/launch"
)

// runKey is the registry key whose entries Windows runs at the user's login.
const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`

// Manager names the service manager the service is kept by.
func (s *Service) Manager() string { return "the registry" }

// Where is the Run entry.
func (s *Service) Where() string { return `HKCU\` + runKey + `\` + s.Name }

// Install adds the Run entry and starts the server, as nothing else will
// before the next login.
func (s *Service) Install() error {
	cmd, err := s.runCommand()
	if err != nil {
		return err
	}

	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}

	defer func() { _ = k.Close() }()

	if err := k.SetStringValue(s.Name, cmd); err != nil {
		return err
	}

	if s.running() {
		return nil
	}

	return launch.Server(s.Exe, s.Paths)
}

// Uninstall removes the Run entry. The server keeps running: Windows doesn't
// manage it. It reports whether there was anything to remove.
func (s *Service) Uninstall() (bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}

	defer func() { _ = k.Close() }()

	err = k.DeleteValue(s.Name)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}

	return err == nil, err
}

// Status reports what is installed and running.
func (s *Service) Status() (State, error) {
	st := State{Running: s.running()}

	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return st, nil
	} else if err != nil {
		return st, err
	}

	defer func() { _ = k.Close() }()

	v, _, err := k.GetStringValue(s.Name)
	if errors.Is(err, registry.ErrNotExist) {
		return st, nil
	} else if err != nil {
		return st, err
	}

	cmd, _ := s.runCommand()
	st.Installed, st.Loaded, st.Current = true, true, v == cmd

	return st, nil
}

// Start fails: the registry starts nothing on demand, so tm starts the server
// itself (see launch.Server).
func (s *Service) Start() error { return ErrUnsupported }

// installedExe is the program the Run entry runs; the Run entry is read only
// at login, never by Start, so it isn't looked for.
func installedExe(string) string { return "" }
