//go:build !darwin && !linux && !windows

package service

// Manager names the service manager the service is kept by: none here.
func (s *Service) Manager() string { return "" }

// Where is where the service is kept: nowhere here.
func (s *Service) Where() string { return "" }

// Install fails: tm knows no service manager on this system.
func (s *Service) Install() error { return ErrUnsupported }

// Uninstall fails: tm knows no service manager on this system.
func (s *Service) Uninstall() (bool, error) { return false, ErrUnsupported }

// Status fails: tm knows no service manager on this system.
func (s *Service) Status() (State, error) { return State{Running: s.running()}, ErrUnsupported }

// Hints is what to tell the user after installing: nothing here.
func (s *Service) Hints() []string { return nil }
