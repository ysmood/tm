//go:build windows

package config

// defaultRuntime is empty on Windows: sessions are addressed by named pipe
// rather than by a socket file in a directory.
func defaultRuntime() string { return "" }

// CheckRuntime has nothing to check on Windows, where named pipes stand in for
// a socket directory.
func (Paths) CheckRuntime() error { return nil }
