//go:build windows

package lock

import (
	"errors"
	"os"
)

var errNoExec = errors.New("lock: Windows can't exec a program in place")

// KeepOnExec is unsupported on Windows, which has no exec.
func KeepOnExec(*os.File) (string, error) { return "", errNoExec }

// Adopt is unsupported on Windows, which has no exec.
func Adopt(string, string) (*os.File, error) { return nil, errNoExec }
