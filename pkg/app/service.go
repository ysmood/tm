package app

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/ysmood/tm/pkg/client"
	"github.com/ysmood/tm/pkg/config"
	"github.com/ysmood/tm/pkg/proto"
	"github.com/ysmood/tm/pkg/service"
)

// RunService is the entrypoint for `tm service [install|uninstall|status]`,
// which sets this home's server up to start at login (see package service).
func RunService(action string, out io.Writer) error {
	p, err := config.New()
	if err != nil {
		return err
	}

	exe, err := serviceExe()
	if err != nil {
		return err
	}

	svc, err := service.New(exe, p, os.Environ())
	if err != nil {
		return err
	}

	switch action {
	case "install":
		return installService(svc, out)
	case "uninstall":
		return uninstallService(svc, out)
	case "", "status":
		return serviceStatus(svc, out)
	default:
		return fmt.Errorf("unknown action %q: use install, uninstall or status", action)
	}
}

// installService installs svc, then waits for the server it starts.
func installService(svc *service.Service, out io.Writer) error {
	before, err := svc.Status()
	if err != nil {
		return err
	}

	if err := svc.Install(); err != nil {
		return err
	}

	if before.Installed && before.Current && before.Loaded {
		_, _ = fmt.Fprintf(out, "Already installed: %s\n", svc.Where())
	} else {
		_, _ = fmt.Fprintf(out, "Installed %s\n", svc.Where())
	}

	if before.Running && before.PID == 0 {
		// The server tm started on demand holds the home, so the service's exited
		// at once. Stopping that one to hand over would cut off every terminal
		// attached to it; the service runs the next one instead.
		_, _ = fmt.Fprintln(out, "The tm server starts at login from now on. "+
			"The one tm started earlier keeps serving until then.")
	} else {
		if err := waitServer(svc.Paths); err != nil {
			return err
		}

		_, _ = fmt.Fprintln(out, "The tm server starts at login from now on, and is running.")
	}

	for _, h := range svc.Hints() {
		_, _ = fmt.Fprintln(out, h)
	}

	return nil
}

// uninstallService removes svc. The server the service manager ran ends as if
// it crashed, so whatever was attached reconnects to a server started on
// demand.
func uninstallService(svc *service.Service, out io.Writer) error {
	removed, err := svc.Uninstall()
	if err != nil {
		return err
	}

	if !removed {
		_, _ = fmt.Fprintln(out, "The tm service is not installed.")

		return nil
	}

	_, _ = fmt.Fprintf(out, "Removed %s\n", svc.Where())
	_, _ = fmt.Fprintln(out, "The tm server no longer starts at login. Your sessions keep running.")

	return nil
}

// serviceStatus prints whether svc is installed, and whether a server runs.
func serviceStatus(svc *service.Service, out io.Writer) error {
	st, err := svc.Status()
	if err != nil {
		return err
	}

	switch {
	case !st.Installed:
		_, _ = fmt.Fprintln(out, "service  not installed (tm service install sets it up)")
	case st.Loaded:
		_, _ = fmt.Fprintf(out, "service  %s (%s, enabled)\n", svc.Where(), svc.Manager())
	default:
		_, _ = fmt.Fprintf(out, "service  %s (%s, not enabled)\n", svc.Where(), svc.Manager())
	}

	switch {
	case st.PID > 0:
		_, _ = fmt.Fprintf(out, "server   running, pid %d, started by the service\n", st.PID)
	case st.Running:
		_, _ = fmt.Fprintln(out, "server   running, started by tm")
	default:
		_, _ = fmt.Fprintln(out, "server   not running")
	}

	if st.Installed && !st.Current {
		_, _ = fmt.Fprintln(out, "The service was installed from another tm binary or version: "+
			"run tm service install to update it.")
	}

	return nil
}

// waitServer waits for home p's server to answer, without starting one.
func waitServer(p config.Paths) error {
	addr := proto.ServerAddr(p)
	deadline := time.Now().Add(serverStartTimeout)

	for {
		nc, err := proto.Dial(addr)
		if err == nil {
			return nc.Close()
		}

		if time.Now().After(deadline) {
			return fmt.Errorf("the service did not start the tm server (see %s): %w", p.ServerLog(), err)
		}

		time.Sleep(50 * time.Millisecond)
	}
}

// serviceExe is the tm binary a service should run: this one, by the path it
// was found at in PATH when it was run that way — a package manager's link
// keeps working across upgrades, where the file it points at may not.
func serviceExe() (string, error) {
	exe, err := os.Executable()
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

// startDetached is `tm server --detach`: it starts this home's server in the
// background, unless one answers already, and returns once it does.
func startDetached(p config.Paths) error {
	if err := p.CheckRuntime(); err != nil {
		return err
	}

	exe, err := os.Executable()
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
