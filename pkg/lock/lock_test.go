package lock

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ysmood/got"
)

// The lock's three states, as a menu probing a session sees them: no file yet
// (unknown), a running worker holding it (held), and a worker gone (free) —
// closing the file is how any exit, clean or not, releases it.
func TestLockStates(t *testing.T) {
	g := got.T(t)
	path := filepath.Join(t.TempDir(), "worker.lock")

	g.Eq(Probe(path), Unknown)

	f, err := Hold(path)
	g.E(err)

	g.Eq(Probe(path), Held)
	g.Eq(Probe(path), Held) // probing never takes a held lock away

	g.E(f.Close())
	g.Eq(Probe(path), Free)

	_, err = os.Stat(path)
	g.E(err) // the file outlives its holder; only its lock state changes
}

// A second worker for the same session is refused rather than running alongside
// the first.
func TestLockRefusesSecondHolder(t *testing.T) {
	g := got.T(t)
	path := filepath.Join(t.TempDir(), "worker.lock")

	f, err := Hold(path)
	g.E(err)
	g.Cleanup(func() { _ = f.Close() })

	_, err = Hold(path)
	g.Is(err, ErrHeld)
}
