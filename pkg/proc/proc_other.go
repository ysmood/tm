//go:build !linux && !darwin

package proc

import "errors"

// foreground is unknown here: there is no portable way to ask.
func foreground(int) int { return 0 }

// cwd is unknown here: there is no portable way to ask.
func cwd(int) (string, error) { return "", errors.ErrUnsupported }
