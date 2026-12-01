//go:build !windows

package app

import (
	"os"
	"syscall"

	"github.com/ysmood/tm/pkg/launch"
)

// startAgain runs tm again in this process, as it was run, from the binary at
// its path — a new one, after an upgrade.
func startAgain() error {
	exe, err := launch.Self()
	if err != nil {
		return err
	}

	path, argv, env := launch.Wrap(exe, os.Args[1:], os.Environ())

	return syscall.Exec(path, argv, env)
}
