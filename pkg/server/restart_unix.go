//go:build !windows

package server

import (
	"os"
	"syscall"

	"github.com/ysmood/tm/pkg/config"
	"github.com/ysmood/tm/pkg/lock"
)

// restart runs exe as the server again, in this process, keeping lk — the
// server lock — held across: no other server can start in between, and a
// service manager watching this process sees it carry on. exe is the path
// this server was started from, which holds the new binary after an upgrade.
func restart(_ config.Paths, exe string, lk *os.File) error {
	ref, err := lock.KeepOnExec(lk)
	if err != nil {
		return err
	}

	return syscall.Exec(exe, []string{exe, "server"}, append(os.Environ(), envLock+"="+ref))
}
