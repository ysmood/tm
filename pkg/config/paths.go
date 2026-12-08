// Package config resolves the on-disk locations tm uses to store its state.
package config

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
)

// EnvHome overrides the default storage root when set.
const EnvHome = "TM_HOME"

// EnvSession names the session a shell belongs to. The worker sets it (to the
// session id) in every session shell's environment, so a tm launched from inside
// a session can tell which session it is running in.
const EnvSession = "TM_SESSION"

// EnvNamespace sets the namespace tm opens in. When set, the menu starts filtered
// to this namespace and new sessions land in it; unset or empty falls back to the
// namespace the menu was last switched to (see LastNamespaceFile), or the default.
const EnvNamespace = "TM_NAMESPACE"

// EnvDERPMapURL points tm at another relay list for tailcat — say, one naming
// relays of your own — instead of tailcat's default. It is passed to tailcat as
// its DERP map URL.
const EnvDERPMapURL = "TM_DERP_MAP_URL"

// EnvDirectServer has tm, when it is set to anything but empty, start a server
// it needs as a plain background process of its own, instead of asking the OS
// service manager (launchd, systemd) to start it (see service.Service.Start).
const EnvDirectServer = "TM_DIRECT_SERVER"

// EnvRuntime overrides the directory holding tm's per-session unix sockets (unix
// only). It defaults to /tmp/tm-<uid> (the home's sock directory on Android); set
// it to relocate the sockets, e.g. onto a per-user runtime tmpfs. It must resolve
// to the same path for every tm that talks to a session — the worker that spawns
// listens there and later attaches dial it — so pin it in a shared profile, not
// per-connection. tm intentionally does not fall back to $XDG_RUNTIME_DIR; see
// defaultRuntime.
const EnvRuntime = "TM_RUNTIME"

// Paths holds the resolved storage locations. Home holds persistent data
// (session metadata, logs); Runtime holds transient unix sockets and is kept
// short on purpose, since socket paths have a ~104-byte OS limit. Runtime is
// unused on Windows, which addresses sessions by named pipe instead.
type Paths struct {
	Home    string
	Runtime string
}

// New resolves Paths from the environment: Home is $TM_HOME if set, else ~/.tm;
// Runtime is the platform's per-user runtime directory.
func New() (Paths, error) {
	var home string
	if h := os.Getenv(EnvHome); h != "" {
		home = h
	} else {
		hd, err := os.UserHomeDir()
		if err != nil {
			return Paths{}, err
		}

		home = filepath.Join(hd, ".tm")
	}

	return Paths{Home: home, Runtime: defaultRuntime()}, nil
}

// Sessions is the directory holding one directory per session.
func (p Paths) Sessions() string { return filepath.Join(p.Home, "sessions") }

// Namespaces is the directory holding one directory per namespace.
func (p Paths) Namespaces() string { return filepath.Join(p.Home, "namespaces") }

// LastNamespaceFile holds the id of the namespace the menu was last switched to
// (or "*"), so the next tm opens in it.
func (p Paths) LastNamespaceFile() string { return filepath.Join(p.Home, "last-namespace") }

// RecentFile lists the keys of the menu rows used last, most recent first
// (see store.Store.Recent).
func (p Paths) RecentFile() string { return filepath.Join(p.Home, "recent") }

// NamespaceDir is a namespace's own directory, named by its id.
func (p Paths) NamespaceDir(id string) string { return filepath.Join(p.Namespaces(), id) }

// SessionDir is a session's own directory: everything persistent it owns — its
// metadata, its scrollback log, its worker's diagnostics — lives inside, so the
// session is one self-contained thing to inspect, back up, or delete.
func (p Paths) SessionDir(id string) string {
	return filepath.Join(p.Sessions(), id)
}

// sock is the directory holding per-session unix sockets. It is Runtime when
// set, otherwise a "sock" subdirectory of Home as a fallback. Sockets stay out
// of the session's own directory: their paths have a ~104-byte OS limit, which
// a deep Home would blow past. Callers reach it through SockFile and ReadyFile
// rather than joining paths themselves.
func (p Paths) sock() string {
	if p.Runtime != "" {
		return p.Runtime
	}

	return filepath.Join(p.Home, "sock")
}

// SessionFile is the metadata file path for a session id.
func (p Paths) SessionFile(id string) string {
	return filepath.Join(p.SessionDir(id), "meta.json")
}

// LogFile is the scrollback log path for a session id: every line that scrolled
// off the session's screen, as clean text and color, recorded by its worker —
// the only place its history lives.
func (p Paths) LogFile(id string) string {
	return filepath.Join(p.SessionDir(id), "std.log")
}

// CwdFile holds the directory a session's shell last worked in, as its worker
// last saw it, so a session whose worker died without ending it — a reboot, a
// crash — restarts there (see server.Core.Reap).
func (p Paths) CwdFile(id string) string {
	return filepath.Join(p.SessionDir(id), "cwd")
}

// ScreenFile holds what a session's screen last showed, as history text, as its
// worker last saved it: the part of the session's history not yet in its log,
// which a restarted session adds to the log rather than lose.
func (p Paths) ScreenFile(id string) string {
	return filepath.Join(p.SessionDir(id), "screen.log")
}

// SockFile is the unix socket path for a session id (unix only).
func (p Paths) SockFile(id string) string {
	return filepath.Join(p.sock(), id+".sock")
}

// NamespaceFile is the metadata file of the namespace with the given id. It is
// 0600 whatever the namespace: a remote one holds its tailcat address.
func (p Paths) NamespaceFile(id string) string {
	return filepath.Join(p.NamespaceDir(id), "meta.json")
}

// TailcatFile holds a namespace's keys — a shared one's, from which its address
// is derived, or the one this machine proves who it is to a remote one with: a
// secret either way, so 0600.
func (p Paths) TailcatFile(id string) string {
	return filepath.Join(p.NamespaceDir(id), "tailcat.json")
}

// ReadyFile is the marker a worker writes once it is serving; the spawner polls
// for it as a readiness handshake.
func (p Paths) ReadyFile(id string) string {
	return filepath.Join(p.sock(), id+".ready")
}

// WorkerLogFile captures a worker process's own stdout/stderr for diagnostics
// (distinct from the session's scrollback log).
func (p Paths) WorkerLogFile(id string) string {
	return filepath.Join(p.SessionDir(id), "worker.log")
}

// LockFile is the file a session's worker holds an exclusive lock on for as long
// as it runs. The OS drops the lock when the process dies however it dies, so a
// free lock proves the worker is gone even when its recorded PID has since been
// handed to an unrelated process (see lock.Probe). It lives in the session's
// own directory rather than next to the socket, so a /tmp cleaner can't take it.
func (p Paths) LockFile(id string) string {
	return filepath.Join(p.SessionDir(id), "worker.lock")
}

// ServerLock is the file the running server holds an exclusive lock on, which
// keeps it to one server per home.
func (p Paths) ServerLock() string { return filepath.Join(p.Home, "server.lock") }

// ServerLog captures the server process's own output.
func (p Paths) ServerLog() string { return filepath.Join(p.Home, "server.log") }

// ServerSock is the unix socket the server listens on and clients dial (unix
// only). It is named after the home (see HomeHash), so homes sharing a runtime
// directory each get their own server instead of one taking the other's socket.
func (p Paths) ServerSock() string {
	return filepath.Join(p.sock(), "server-"+p.HomeHash()+".sock")
}

// HomeHash identifies the home in names that live outside it: the first 12 hex
// characters of the SHA-256 of its absolute path, symlinks resolved. The path
// is resolved as far as it exists, so the hash is the same before and after the
// home is created.
func (p Paths) HomeHash() string {
	sum := sha256.Sum256([]byte(canonical(p.Home)))

	return hex.EncodeToString(sum[:])[:12]
}

// canonical is path made absolute with symlinks resolved in its longest
// existing prefix, so it names the same place whether or not it exists yet.
func canonical(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}

	rest := ""

	for dir := abs; ; dir = filepath.Dir(dir) {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(resolved, rest)
		}

		if filepath.Dir(dir) == dir {
			return abs
		}

		rest = filepath.Join(filepath.Base(dir), rest)
	}
}

// EnsureDirs creates Home and the directories shared by every session.
func (p Paths) EnsureDirs() error {
	for _, d := range []string{p.Sessions(), p.Namespaces(), p.sock()} {
		err := os.MkdirAll(d, 0o700)
		if err != nil {
			return err
		}
	}

	return nil
}

// EnsureSessionDir creates a session's own directory, so its metadata, log and
// worker log can be written into it.
func (p Paths) EnsureSessionDir(id string) error {
	return os.MkdirAll(p.SessionDir(id), 0o700)
}
