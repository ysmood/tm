// Package app wires the client, server, relay, and menu together: the
// entrypoints for tm itself, `tm server`, and the hidden __worker subcommand.
package app

import (
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"time"

	"github.com/ysmood/tm/pkg/client"
	"github.com/ysmood/tm/pkg/config"
	"github.com/ysmood/tm/pkg/launch"
	"github.com/ysmood/tm/pkg/lock"
	"github.com/ysmood/tm/pkg/proto"
	"github.com/ysmood/tm/pkg/server"
	"github.com/ysmood/tm/pkg/service"
	"github.com/ysmood/tm/pkg/store"
	"github.com/ysmood/tm/pkg/worker"
)

// serverStartTimeout bounds how long a client waits for a server it started to
// answer.
const serverStartTimeout = 10 * time.Second

// connect opens a client to this home's server, starting the server first when
// none answers (see Dialer).
func connect() (*client.Client, error) {
	p, err := config.New()
	if err != nil {
		return nil, err
	}

	if err := p.CheckRuntime(); err != nil {
		return nil, err
	}

	// The server, and the workers it starts, run this same tm binary.
	exe, err := launch.Self()
	if err != nil {
		return nil, err
	}

	return client.Connect(Dialer(p, exe))
}

// Dialer is how a local client reaches its server: it dials the server's
// socket and, when nothing answers, starts `tm server` and dials again until one
// answers or serverStartTimeout passes. It does not watch the server it started:
// several clients may start servers at once, all but one exit on the server
// lock, and whichever answers is the right one. Every new stream goes through
// it, so a client whose server crashed starts a fresh one.
func Dialer(p config.Paths, exe string) client.Dialer {
	return func() (net.Conn, error) {
		addr := proto.ServerAddr(p)

		if nc, err := proto.Dial(addr); err == nil {
			return nc, nil
		}

		if err := startServer(exe, p); err != nil {
			return nil, err
		}

		deadline := time.Now().Add(serverStartTimeout)

		for {
			nc, err := proto.Dial(addr)
			if err == nil {
				return nc, nil
			}

			if time.Now().After(deadline) {
				return nil, fmt.Errorf("the tm server did not start (see %s): %w", p.ServerLog(), err)
			}

			time.Sleep(20 * time.Millisecond)
		}
	}
}

// startServer starts home p's server from exe, in the background. Where the OS
// has a service manager it has it start the server (see service.Service.Start),
// so the server — and every session's worker it starts — runs apart from
// whatever app this tm runs in, which could otherwise take them down with it.
// It starts the server itself where there is none — or none installed, such as
// a Linux without systemd — when that fails (saying why in the server's log),
// or when EnvDirectServer says to.
func startServer(exe string, p config.Paths) error {
	if os.Getenv(config.EnvDirectServer) != "" {
		return launch.Server(exe, p)
	}

	svc, err := service.New(exe, p, os.Environ())
	if err == nil {
		err = svc.Start()
	}

	if err == nil {
		return nil
	}

	if !errors.Is(err, service.ErrUnsupported) && !errors.Is(err, exec.ErrNotFound) {
		logServerf(p, "start the server under the service manager: %v; starting it directly", err)
	}

	return launch.Server(exe, p)
}

// logServerf adds a line to home p's server log, which is where the reason a
// server is the way it is gets looked for.
func logServerf(p config.Paths, format string, args ...any) {
	f, err := os.OpenFile(p.ServerLog(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}

	defer func() { _ = f.Close() }()

	log.New(f, "", log.LstdFlags).Printf(format, args...)
}

// ServerMode is what `tm server` does.
type ServerMode int

const (
	// ServerRun runs the server in the foreground (what a launchd or systemd
	// unit runs) until it is stopped.
	ServerRun ServerMode = iota
	// ServerStop asks the running server to stop, and waits until it has; the
	// sessions keep running.
	ServerStop
	// ServerRestart asks the running server to restart from tm's binary — a new
	// one, after an upgrade — and waits until it is back; the sessions keep
	// running, and so do attached terminals. With none running, it starts one.
	ServerRestart
	// ServerDetach starts the server in the background, unless one is running,
	// and returns once it answers.
	ServerDetach
)

// RunServer is the entrypoint for `tm server`, which does what mode says to
// this home's server.
func RunServer(mode ServerMode) error {
	p, err := config.New()
	if err != nil {
		return err
	}

	switch mode {
	case ServerRun:
	case ServerStop:
		return stopServer(p)
	case ServerRestart:
		return restartServer(p)
	case ServerDetach:
		return startDetached(p)
	}

	exe, err := launch.Self()
	if err != nil {
		return err
	}

	log.SetFlags(log.LstdFlags)

	return server.Run(p, exe)
}

// stopTimeout bounds how long `tm server --stop` waits for the server to go.
const stopTimeout = 10 * time.Second

// stopServer asks home p's server to stop and waits until its lock is free, so
// whatever runs next finds no server. With no server running it does nothing;
// one still starting — it holds the lock, but doesn't answer yet — is waited for.
func stopServer(p config.Paths) error {
	addr := proto.ServerAddr(p)
	deadline := time.Now().Add(stopTimeout)

	var c *client.Client

	for {
		var err error

		c, err = client.Connect(func() (net.Conn, error) { return proto.Dial(addr) })
		if err == nil {
			break
		}

		if lock.Probe(p.ServerLock()) != lock.Held {
			return nil
		}

		if time.Now().After(deadline) {
			return fmt.Errorf("the tm server holds %s but doesn't answer: %w", p.ServerLock(), err)
		}

		time.Sleep(20 * time.Millisecond)
	}

	defer func() { _ = c.Close() }()

	if err := c.StopServer(); err != nil {
		if _, ok := errors.AsType[*proto.ByeError](err); !ok {
			return err
		}
	}

	for lock.Probe(p.ServerLock()) == lock.Held {
		if time.Now().After(deadline) {
			return errors.New("the tm server did not stop")
		}

		time.Sleep(20 * time.Millisecond)
	}

	return nil
}

// restartServer asks home p's server to restart and waits until the new one
// answers. With no server answering, it starts one.
func restartServer(p config.Paths) error {
	dial := func() (net.Conn, error) { return proto.Dial(proto.ServerAddr(p)) }

	c, err := client.Connect(dial)
	if err != nil {
		return startDetached(p)
	}

	old, err := c.Status(proto.AllNamespaces)
	if err == nil {
		err = c.RestartServer()
	}

	_ = c.Close()

	if err != nil {
		return err
	}

	// The server keeps its process across a restart, so it is told apart by
	// when it started.
	deadline := time.Now().Add(stopTimeout)

	for {
		if c, err := client.Connect(dial); err == nil {
			st, err := c.Status(proto.AllNamespaces)
			_ = c.Close()

			if err == nil && st.ServerStarted.After(old.ServerStarted) {
				return nil
			}
		}

		if time.Now().After(deadline) {
			return errors.New("the tm server did not come back")
		}

		time.Sleep(20 * time.Millisecond)
	}
}

// maxRestartDelay spreads out the workers restarting a crashed server, so they
// don't all start one at the same instant.
const maxRestartDelay = 2 * time.Second

// RunWorker is the entrypoint for the hidden `tm __worker --id=<id>` subcommand.
// It opens the session, starts serving, records its PIDs, signals readiness, and
// blocks until the shell exits. Should its server die, it starts a new one.
func RunWorker(id string) error {
	st, err := store.Open()
	if err != nil {
		return err
	}

	sess, err := st.GetSession(id)
	if err != nil {
		return err
	}

	w, err := worker.Start(st.Paths(), sess)
	if err != nil {
		return err
	}

	if exe, err := launch.Self(); err == nil {
		w.OnServerLost(func() {
			time.Sleep(rand.N(maxRestartDelay))

			if err := startServer(exe, st.Paths()); err != nil {
				fmt.Fprintln(os.Stderr, "tm worker: restart the server:", err)
			}
		})
	}

	sess.PID = os.Getpid()
	sess.ShellPID = w.ShellPID()

	_ = st.SaveSession(sess)

	wErr := os.WriteFile(st.Paths().ReadyFile(id), nil, 0o600)
	if wErr != nil {
		// Non-fatal: the spawner will time out, but the session still runs.
		fmt.Fprintln(os.Stderr, "tm worker: write ready marker:", wErr)
	}

	return w.Wait()
}
