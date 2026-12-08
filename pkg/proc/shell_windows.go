//go:build windows

package proc

import "os"

// LoginShell is the user's command shell: %COMSPEC%, else cmd.exe.
func LoginShell() string {
	if s := os.Getenv("COMSPEC"); s != "" {
		return s
	}

	return "cmd.exe"
}
