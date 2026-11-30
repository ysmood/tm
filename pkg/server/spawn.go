package server

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/ysmood/tm/pkg/config"
	"github.com/ysmood/tm/pkg/store"
)

// readyTimeout bounds how long a spawner waits for a worker to start serving.
const readyTimeout = 10 * time.Second

// workerEnv is the environment a spawned worker runs with: base (the creating
// client's environment, or this process's own when that is nil), with the
// storage locations pinned to p (see config.EnvHome, config.EnvRuntime). The
// worker resolves its paths from the environment, so it is told where this store
// lives rather than left to inherit whatever the spawner happened to have — a
// spawner whose p differs from its own environment (the tests, so they can run
// in parallel) would otherwise start a worker looking in the wrong place.
func workerEnv(p config.Paths, base []string) []string {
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

// Spawn launches a detached worker for sess by re-executing exe — tm's own binary
// — and returns once that worker is serving (or an error if it fails to start).
// The worker's shell inherits env (nil: this process's own).
//
// The binary is a parameter rather than resolved here: the process doing the
// spawning is not always the one the worker should run. A test drives a built tm
// from its own test binary, and os.Executable() there is the test.
func Spawn(exe string, p config.Paths, sess store.Session, env []string) error {
	if err := p.EnsureDirs(); err != nil {
		return err
	}

	// The worker's log goes in the session's own directory, alongside its metadata
	// and scrollback.
	if err := p.EnsureSessionDir(sess.ID); err != nil {
		return err
	}
	// Clear any stale readiness marker before launching.
	_ = os.Remove(p.ReadyFile(sess.ID))

	logf, err := os.OpenFile(p.WorkerLogFile(sess.ID), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}

	defer func() { _ = logf.Close() }()

	cmd := exec.Command(exe, "__worker", "--id", sess.ID)

	cmd.Env = workerEnv(p, env)

	if dirExists(sess.Cwd) {
		cmd.Dir = sess.Cwd
	}

	cmd.Stdin = nil
	cmd.Stdout = logf
	cmd.Stderr = logf
	configureWorkerSysProc(cmd) // detach from the controlling terminal

	if err := cmd.Start(); err != nil {
		return err
	}

	pid := cmd.Process.Pid
	// Reap the child in the background so it doesn't linger as a zombie while
	// this process lives; it reparents to init if this process exits first.
	go func() { _ = cmd.Wait() }()

	return waitReady(p, sess.ID, pid, readyTimeout)
}

// waitReady polls for the worker's readiness marker, failing early if the
// process dies first or the timeout elapses.
func waitReady(p config.Paths, id string, pid int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)

	ready := p.ReadyFile(id)

	for {
		if fileExists(ready) {
			return nil
		}

		if !processAlive(pid) {
			return fmt.Errorf("session %s worker exited before it was ready (see %s)", id, p.WorkerLogFile(id))
		}

		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for session %s worker", id)
		}

		time.Sleep(20 * time.Millisecond)
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)

	return err == nil
}

func dirExists(path string) bool {
	if path == "" {
		return false
	}

	info, err := os.Stat(path)

	return err == nil && info.IsDir()
}
