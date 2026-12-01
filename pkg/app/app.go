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
	"time"

	"github.com/ysmood/tm/pkg/client"
	"github.com/ysmood/tm/pkg/config"
	"github.com/ysmood/tm/pkg/launch"
	"github.com/ysmood/tm/pkg/lock"
	"github.com/ysmood/tm/pkg/proto"
	"github.com/ysmood/tm/pkg/server"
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
	exe, err := os.Executable()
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

		if err := launch.Server(exe, p); err != nil {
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

// RunServer is the entrypoint for `tm server`: it runs this home's server in the
// foreground (what a launchd or systemd unit runs) until it is stopped. With
// stop, it asks the running server to stop instead, and waits until it has; the
// sessions keep running. With detach, it starts the server in the background,
// unless one is running, and returns once it answers.
func RunServer(stop, detach bool) error {
	p, err := config.New()
	if err != nil {
		return err
	}

	switch {
	case stop && detach:
		return errors.New("--stop and --detach can't be used together")
	case stop:
		return stopServer(p)
	case detach:
		return startDetached(p)
	}

	exe, err := os.Executable()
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

// maxRestartDelay spreads out the workers restarting a crashed server, so they
// don't all start one at the same instant.
const maxRestartDelay = 2 * time.Second

// RunWorker is the entrypoint for the hidden `tm __worker --id=<id>` subcommand.
// It opens the session, starts serving, records its PID, signals readiness, and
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

	if exe, err := os.Executable(); err == nil {
		w.OnServerLost(func() {
			time.Sleep(rand.N(maxRestartDelay))

			if err := launch.Server(exe, st.Paths()); err != nil {
				fmt.Fprintln(os.Stderr, "tm worker: restart the server:", err)
			}
		})
	}

	sess.PID = os.Getpid()

	_ = st.SaveSession(sess)

	wErr := os.WriteFile(st.Paths().ReadyFile(id), nil, 0o600)
	if wErr != nil {
		// Non-fatal: the spawner will time out, but the session still runs.
		fmt.Fprintln(os.Stderr, "tm worker: write ready marker:", wErr)
	}

	return w.Wait()
}
