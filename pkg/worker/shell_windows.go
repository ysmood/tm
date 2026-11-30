//go:build windows

package worker

import "os"

// defaultShell is the fallback shell when a session record has none set.
func defaultShell() string {
	if s := os.Getenv("COMSPEC"); s != "" {
		return s
	}

	return "cmd.exe"
}
