// Package app wires the server, relay, and menu together: the entrypoints for tm
// itself and for the hidden __worker and __attach subcommands.
package app

import (
	"fmt"
	"os"

	"github.com/ysmood/tm/pkg/store"
	"github.com/ysmood/tm/pkg/worker"
)

// RunWorker is the entrypoint for the hidden `tm __worker --id=<id>` subcommand.
// It opens the session, starts serving, records its PID, signals readiness, and
// blocks until the shell exits.
func RunWorker(id string) error {
	st, err := store.Open()
	if err != nil {
		return err
	}

	sess, err := st.GetSession(id)
	if err != nil {
		return err
	}

	d, err := worker.Start(st.Paths(), sess)
	if err != nil {
		return err
	}

	sess.PID = os.Getpid()

	_ = st.SaveSession(sess)

	wErr := os.WriteFile(st.Paths().ReadyFile(id), nil, 0o600)
	if wErr != nil {
		// Non-fatal: the spawner will time out, but the session still runs.
		fmt.Fprintln(os.Stderr, "tm worker: write ready marker:", wErr)
	}

	return d.Wait()
}
