//go:build !windows

package lock

import (
	"errors"
	"os"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

// KeepOnExec has the lock f holds survive this process exec'ing another
// program: its descriptor stays open across the exec, and so the lock stays
// held. It returns what names the descriptor to the new program (see Adopt).
func KeepOnExec(f *os.File) (string, error) {
	fd := f.Fd()

	if _, err := unix.FcntlInt(fd, unix.F_SETFD, 0); err != nil {
		return "", err
	}

	return strconv.FormatUint(uint64(fd), 10), nil
}

// Adopt takes over the lock on path that this process held before it exec'd
// the program now running, through the descriptor ref names (see KeepOnExec).
func Adopt(ref, path string) (*os.File, error) {
	fd, err := strconv.Atoi(ref)
	if err != nil {
		return nil, err
	}

	f := os.NewFile(uintptr(fd), path)
	if f == nil {
		return nil, errors.New("lock: no descriptor " + ref)
	}

	syscall.CloseOnExec(fd)

	// Locking again what the descriptor holds already changes nothing, and
	// confirms it is the lock.
	if err := tryLock(f); err != nil {
		_ = f.Close()

		return nil, err
	}

	return f, nil
}
