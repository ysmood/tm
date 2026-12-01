package app

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/ysmood/tm/pkg/client"
	"github.com/ysmood/tm/pkg/config"
	"github.com/ysmood/tm/pkg/launch"
	"github.com/ysmood/tm/pkg/service"
	"github.com/ysmood/tm/pkg/tui"
	"github.com/ysmood/tm/pkg/upgrade"
)

// RunService is the entrypoint for `tm service [install|uninstall|status]`,
// which sets this home's server up to start at login (see package service).
func RunService(action string, out io.Writer) error {
	svc, err := newService()
	if err != nil {
		return err
	}

	if action == "" {
		action = string(service.ActionStatus)
	}

	lines, err := svc.Run(service.Action(action))
	for _, l := range lines {
		_, _ = fmt.Fprintln(out, l)
	}

	return err
}

// newService is this home's login service, running this tm binary.
func newService() (*service.Service, error) {
	p, err := config.New()
	if err != nil {
		return nil, err
	}

	exe, err := serviceExe()
	if err != nil {
		return nil, err
	}

	return service.New(exe, p, os.Environ())
}

// serviceExe is the tm binary a service should run: this one, by the path it
// was found at in PATH when it was run that way — a package manager's link
// keeps working across upgrades, where the file it points at may not.
func serviceExe() (string, error) {
	exe, err := launch.Self()
	if err != nil {
		return "", err
	}

	if filepath.Base(os.Args[0]) != os.Args[0] {
		return exe, nil
	}

	found, err := exec.LookPath(os.Args[0])
	if err != nil {
		return exe, nil //nolint:nilerr // not found in PATH: use the binary itself
	}

	found, err = filepath.Abs(found)
	if err != nil {
		return exe, nil //nolint:nilerr // use the binary itself
	}

	a, errA := os.Stat(found)
	b, errB := os.Stat(exe)

	if errA == nil && errB == nil && os.SameFile(a, b) {
		return found, nil
	}

	return exe, nil
}

// newUpgrader is what /self-upgrade installs the latest release with: over the
// binary this tm runs from.
func newUpgrader() tui.Upgrader {
	exe, err := launch.Self()
	if err != nil {
		return nil
	}

	return &upgrade.Upgrader{Exe: exe, Current: upgrade.Current()}
}

// startDetached is `tm server --detach`: it starts this home's server in the
// background, unless one answers already, and returns once it does.
func startDetached(p config.Paths) error {
	if err := p.CheckRuntime(); err != nil {
		return err
	}

	exe, err := launch.Self()
	if err != nil {
		return err
	}

	c, err := client.Connect(Dialer(p, exe))
	if err != nil {
		return err
	}

	err = c.Close()
	if errors.Is(err, net.ErrClosed) {
		return nil
	}

	return err
}
