//go:build !windows

package upgrade

import "os"

// swap renames the new binary over the old one, in one step: a tm running the
// old one keeps it, as the file it opened, until it restarts.
func swap(newBin, old string) error { return os.Rename(newBin, old) }
