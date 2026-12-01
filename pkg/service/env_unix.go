//go:build !windows

package service

// keptEnv is the environment a service on unix keeps from the shell that
// installed it, beyond tm's own: a service manager starts it with next to none.
var keptEnv = []string{"PATH", "SHELL", "LANG", "LC_ALL", "LC_CTYPE"}
