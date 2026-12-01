//go:build windows

package server

import (
	"os"

	"github.com/ysmood/tm/pkg/config"
	"github.com/ysmood/tm/pkg/launch"
)

// restart starts exe as the server again, once this one has let go of its
// lock: Windows can't exec a program in place.
func restart(p config.Paths, exe string, lk *os.File) error {
	_ = lk.Close()

	return launch.Server(exe, p)
}
