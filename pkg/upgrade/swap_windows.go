//go:build windows

package upgrade

import (
	"os"
	"strconv"
	"time"
)

// swap puts the new binary in place of the old one. Windows won't replace a
// binary a process runs, but lets it be renamed: the old one moves aside, to a
// name a later upgrade removes once nothing runs it.
func swap(newBin, old string) error {
	aside := old + ".old"
	if err := os.Remove(aside); err != nil && !os.IsNotExist(err) {
		// Still running from an earlier upgrade: pick a name of its own.
		aside += "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}

	if err := os.Rename(old, aside); err != nil {
		return err
	}

	if err := os.Rename(newBin, old); err != nil {
		_ = os.Rename(aside, old)

		return err
	}

	return nil
}
