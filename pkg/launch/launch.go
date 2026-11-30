// Package launch starts tm's background processes — the server, a session's
// worker — detached from the terminal that asked for them, so they outlive it.
package launch

import (
	"os"
	"os/exec"
	"strings"

	"github.com/ysmood/tm/pkg/config"
)

// Env is the environment a background process runs with: base (this process's
// own when nil), with the storage locations pinned to p (see config.EnvHome,
// config.EnvRuntime). A background process resolves its paths from the
// environment, so it is told where this home lives rather than left to inherit
// whatever the launcher happened to have — a launcher whose p differs from its
// own environment (the tests, so they can run in parallel) would otherwise start
// one looking in the wrong place.
func Env(p config.Paths, base []string) []string {
	if base == nil {
		base = os.Environ()
	}

	out := make([]string, 0, len(base)+2)

	for _, kv := range base {
		if strings.HasPrefix(kv, config.EnvHome+"=") || strings.HasPrefix(kv, config.EnvRuntime+"=") {
			continue
		}

		out = append(out, kv)
	}

	return append(out, config.EnvHome+"="+p.Home, config.EnvRuntime+"="+p.Runtime)
}

// Server starts `exe server` for home p in the background, its output appended
// to the server log, and returns without waiting for it: the caller dials until
// a server answers. Several may be started at once — every one but the first
// finds the server lock taken and exits quietly — so the server that answers is
// always the right one.
func Server(exe string, p config.Paths) error {
	if err := os.MkdirAll(p.Home, 0o700); err != nil {
		return err
	}

	logf, err := os.OpenFile(p.ServerLog(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}

	defer func() { _ = logf.Close() }()

	cmd := exec.Command(exe, "server")
	cmd.Env = Env(p, nil)
	cmd.Stdout = logf
	cmd.Stderr = logf
	// The server's working directory is the home, so it pins no directory a
	// user might want to remove.
	cmd.Dir = p.Home
	Detach(cmd)

	if err := cmd.Start(); err != nil {
		return err
	}

	// Reap it in the background so it doesn't linger as a zombie while this
	// process lives; it reparents to init if this process exits first.
	go func() { _ = cmd.Wait() }()

	return nil
}
