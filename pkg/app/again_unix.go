//go:build !windows

package app

import (
	"os"
	"syscall"
)

// startAgain runs tm again in this process, as it was run, from the binary at
// its path — a new one, after an upgrade.
func startAgain() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}

	return syscall.Exec(exe, os.Args, os.Environ())
}
