// Package lock is a liveness signal a reused PID can't fake: a process holds an
// exclusive lock on a file for as long as it runs, and the OS drops the lock
// however the process ends.
package lock

import (
	"errors"
	"os"
)

// State is what Probe learned about a lock.
type State int

const (
	// Unknown means the lock can't tell: there is no lock file (its process is
	// still starting, or predates the lock) or the filesystem doesn't support
	// locking. The caller falls back to whatever else it knows (the PID).
	Unknown State = iota
	// Held means a process holds the lock, so it is running.
	Held
	// Free means the lock file exists but nothing holds it, so the process
	// that created it has exited — cleanly or not.
	Free
)

// ErrHeld is returned by Hold when another process already holds the lock.
var ErrHeld = errors.New("the lock is held by another process")

// Hold creates the lock file at path and takes its exclusive lock, which the
// caller keeps until it exits. Closing the returned file releases it, and
// so does the process dying any other way, which is the point: the lock's state
// is a liveness signal that a reused PID can't fake (see Probe).
func Hold(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}

	if err := tryLock(f); err != nil {
		_ = f.Close()

		if lockBusy(err) {
			return nil, ErrHeld
		}

		return nil, err
	}

	return f, nil
}

// Probe reports whether a worker holds the lock at path. It takes the lock
// only for an instant when it is free (closing the file drops it), and never
// creates the file, so probing can't stand in for a worker or block one.
func Probe(path string) State {
	f, err := os.Open(path)
	if err != nil {
		return Unknown
	}

	defer func() { _ = f.Close() }()

	err = tryLock(f)

	switch {
	case err == nil:
		return Free
	case lockBusy(err):
		return Held
	default:
		return Unknown
	}
}
