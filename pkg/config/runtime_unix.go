//go:build !windows

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
)

// defaultRuntime returns a short per-user directory for transient sockets:
// $TM_RUNTIME if set, otherwise /tmp/tm-<uid> — except on Android, where it is
// empty, so the sockets go in the home (see Paths.sock). An Android app such as
// Termux can't use /tmp: there is none, and the system won't let an app make
// one or bind a socket in it.
//
// It deliberately does NOT use $XDG_RUNTIME_DIR. That directory's lifetime is
// bound to the login session — systemd-logind destroys /run/user/<uid> when your
// last session logs out (absent enable-linger), and non-login SSH command exec
// (ssh host 'cmd') often doesn't populate it at all. A tm session worker is
// detached and outlives the connection that spawned it, so a socket under
// XDG_RUNTIME_DIR gets stranded: the worker keeps running while a later
// connection computes a different (or now-empty) path and can't reach it. A
// stable /tmp/tm-<uid> stays put across connect/disconnect, like tmux's
// /tmp/tmux-<uid>. The path is kept short so it stays under the OS sun_path limit.
func defaultRuntime() string {
	if d := os.Getenv(EnvRuntime); d != "" {
		return d
	}

	if onAndroid() {
		return ""
	}

	return filepath.Join("/tmp", "tm-"+strconv.Itoa(os.Getuid()))
}

// onAndroid reports whether tm runs on Android: built for it, as Go in Termux
// builds, or a linux build run there, told apart by the system's build.prop.
func onAndroid() bool {
	if runtime.GOOS == "android" {
		return true
	}

	_, err := os.Stat("/system/build.prop")

	return err == nil
}

// CheckRuntime makes sure the socket directory is safe to listen and dial in,
// creating it if it is missing: it must be a real directory — not a symlink —
// owned by the current user, with mode 0700. The server's socket has a
// guessable name under /tmp, so another user must not be able to plant one
// where tm would dial it. tmux checks /tmp/tmux-<uid> the same way.
func (p Paths) CheckRuntime() error {
	dir := p.sock()

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}

	st, ok := info.Sys().(*syscall.Stat_t)

	switch {
	case !info.IsDir():
		return fmt.Errorf("runtime directory %s is not a directory", dir)
	case !ok || int(st.Uid) != os.Getuid():
		return fmt.Errorf("runtime directory %s is not owned by you", dir)
	case info.Mode().Perm() != 0o700:
		return fmt.Errorf("runtime directory %s has mode %#o, want 0700", dir, info.Mode().Perm())
	}

	return nil
}
