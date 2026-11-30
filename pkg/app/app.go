// Package app wires the server, relay, and menu together: the entrypoints for tm
// itself and for the hidden __daemon and __attach subcommands.
package app

import (
	"fmt"
	"os"

	"github.com/ysmood/tm/pkg/daemon"
	"github.com/ysmood/tm/pkg/store"
)

// RunDaemon is the entrypoint for the hidden `tm __daemon --id=<id>` subcommand.
// It opens the session, starts serving, records its PID, signals readiness, and
// blocks until the shell exits.
func RunDaemon(id string) error {
	st, err := store.Open()
	if err != nil {
		return err
	}

	sess, err := st.GetSession(id)
	if err != nil {
		return err
	}

	d, err := daemon.Start(st.Paths(), sess)
	if err != nil {
		return err
	}

	sess.PID = os.Getpid()

	_ = st.SaveSession(sess)

	wErr := os.WriteFile(st.Paths().ReadyFile(id), nil, 0o600)
	if wErr != nil {
		// Non-fatal: the spawner will time out, but the session still runs.
		fmt.Fprintln(os.Stderr, "tm daemon: write ready marker:", wErr)
	}

	return d.Wait()
}
