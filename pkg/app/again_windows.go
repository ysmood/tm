//go:build windows

package app

import "errors"

// startAgain can't run tm again in this process on Windows, which has no exec.
func startAgain() error { return errors.New("this system can't restart a program in place") }
