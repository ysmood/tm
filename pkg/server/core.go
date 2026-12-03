// Package server is the side of tm that owns its state: the session and
// namespace records, the session workers, and the requests clients make of them.
// Clients reach it only through the client.API it implements.
package server

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strconv"
	"sync"
	"time"
	"uuid"

	"github.com/ysmood/tm/pkg/lock"
	"github.com/ysmood/tm/pkg/naming"
	"github.com/ysmood/tm/pkg/proc"
	"github.com/ysmood/tm/pkg/proto"
	"github.com/ysmood/tm/pkg/store"
)

// Core carries out every client request over a store and its session workers.
type Core struct {
	st *store.Store
	// exe is tm's own binary, which a session's worker runs (see Spawn).
	exe  string
	host func() string
}

// NewCore builds a Core over st, starting session workers from exe.
func NewCore(st *store.Store, exe string) *Core {
	return &Core{st: st, exe: exe, host: sync.OnceValue(store.HostName)}
}

// Store is the store the core keeps its records in.
func (c *Core) Store() *store.Store { return c.st }

// Host is this machine's name.
func (c *Core) Host() string { return c.host() }

// Namespaces lists every namespace, making the default one first on a fresh
// home.
func (c *Core) Namespaces() ([]proto.Namespace, error) {
	if _, err := c.st.EnsureDefaultNamespace(); err != nil {
		return nil, err
	}

	return c.st.ListNamespaces()
}

// CreateNamespace makes a new, empty local namespace.
func (c *Core) CreateNamespace(name string) (proto.Namespace, error) {
	return c.st.CreateNamespace(name)
}

// RenameNamespace renames a local namespace.
func (c *Core) RenameNamespace(id, name string) error { return c.st.RenameNamespace(id, name) }

// DropNamespace drops a namespace (see store.DeleteNamespace).
func (c *Core) DropNamespace(id string) error { return c.st.DeleteNamespace(id) }

// Sessions lists the live sessions in ns, removing dead ones first.
func (c *Core) Sessions(ns string) ([]proto.Session, error) {
	if _, err := c.Reap(); err != nil {
		return nil, err
	}

	list, err := c.st.ListByNamespace(ns)
	if err != nil {
		return nil, err
	}

	for i := range list {
		list[i] = withLiveCwd(list[i])
	}

	return list, nil
}

// Session looks one session up by id.
func (c *Core) Session(_, id string) (proto.Session, error) {
	s, err := c.st.GetSession(id)
	if err != nil {
		return s, err
	}

	return withLiveCwd(s), nil
}

// withLiveCwd is s with where its shell is working now in place of where it
// started, so the lists show where each session is rather than where it once
// was. Asked at listing time — a few syscalls a session — rather than tracked,
// so it is never stale and costs nothing between listings. s keeps the start
// directory when the live one can't be read: on Windows, or for a session whose
// worker hasn't recorded its shell yet.
func withLiveCwd(s proto.Session) proto.Session {
	if dir := proc.ForegroundCwd(s.ShellPID); dir != "" {
		s.Cwd = dir
	}

	return s
}

// ProposeName suggests a unique default name for a new session in ns, from the
// directory it starts in (see naming.Generate).
func (c *Core) ProposeName(ns, cwd string) (string, error) {
	base := naming.Generate(cwd, time.Now())
	taken := map[string]bool{}

	sessions, err := c.st.ListByNamespace(ns)
	if err != nil {
		return "", err
	}

	for _, s := range sessions {
		taken[s.Name] = true
	}

	return naming.Unique(base, taken), nil
}

// CreateSession writes a new session record and starts its detached worker,
// whose shell runs in the request's directory with its environment and shell.
func (c *Core) CreateSession(req proto.CreateSession) (proto.Session, error) {
	id, err := c.newSessionID(req.ID)
	if err != nil {
		return proto.Session{}, err
	}

	sess := store.Session{
		ID:        id,
		Name:      req.Name,
		Namespace: req.NS,
		Shell:     req.Shell, // empty: the worker picks the platform's default
		Cwd:       req.Cwd,
		CreatedAt: time.Now(),
	}
	if err := c.st.SaveSession(sess); err != nil {
		return proto.Session{}, err
	}

	if err := Spawn(c.exe, c.st.Paths(), sess, req.Env); err != nil {
		_ = c.st.DeleteSession(sess.ID)

		return proto.Session{}, err
	}

	return c.st.GetSession(sess.ID)
}

// newSessionID is the id for a new session: want when the request picks one —
// it must be a plain name no session has — else a random UUID, so ids never
// collide without having to check the store.
func (c *Core) newSessionID(want string) (string, error) {
	if want == "" {
		return uuid.New().String(), nil
	}

	for _, r := range want {
		ok := r == '-' || r == '_' || r == '.' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		if !ok || want[0] == '.' {
			return "", errors.New("invalid session id: " + want)
		}
	}

	if _, err := c.st.GetSession(want); err == nil {
		return "", errors.New("session id already in use: " + want)
	}

	return want, nil
}

// RenameSession renames a session (see store.RenameSession).
func (c *Core) RenameSession(_, id, name string) error { return c.st.RenameSession(id, name) }

// SwitchSession hands the relay attached to session from over to another
// session: it dials from's worker, sends the switch request, and waits for the
// worker to forward it (signalled by the worker closing the connection).
func (c *Core) SwitchSession(from string, to proto.SwitchTarget) error {
	nc, err := proto.Dial(proto.SockAddr(c.st.Paths(), from))
	if err != nil {
		return err
	}

	defer func() { _ = nc.Close() }()

	if to.Name == "" {
		if s, gerr := c.st.GetSession(to.ID); gerr == nil {
			to.Name = s.Name
		}
	}

	conn := proto.NewConn(nc)
	if err := conn.Write(proto.MsgSwitch, to.Encode()); err != nil {
		return err
	}

	// Block until the worker has forwarded the request and closed, so the switch
	// is delivered before the caller moves on.
	_ = nc.SetReadDeadline(time.Now().Add(KillTimeout))
	_ = awaitClose(conn)

	return nil
}

// awaitClose blocks until the worker closes conn (or a read deadline set on the
// underlying connection expires), discarding any frames and returning the read
// error that ended the wait. The control requests (switch, kill) are
// acknowledged by the worker closing the connection once it has acted, so
// waiting for the close is how a sender knows its request was carried out.
func awaitClose(conn *proto.Conn) error {
	for {
		if _, _, err := conn.Read(); err != nil {
			return err
		}
	}
}

// KillTimeout bounds how long a worker control request (KillSession,
// ClearHistory) waits for the worker to act. A wedged worker — say, blocked
// writing output to a suspended client — would otherwise hang the menu
// forever. A var so tests can shorten it.
var KillTimeout = 5 * time.Second

// request sends one no-payload control request to a session's worker and waits
// for the worker to close the connection — its acknowledgement that it has acted
// — so the caller only carries on once the session is really gone (or really
// cleared). The wait is bounded by KillTimeout; act names the request in the
// timeout message ("timed out waiting for the session to ..."). A worker that
// can't be asked at all — the dial or the write failed — falls back to
// unreachable, which decides what to do from whether the session's process is
// still there (see requireDead).
//
// On timeout nothing is undone: the worker may still be mid-teardown, and if it
// truly is wedged the session is at least still visible (and retryable) rather
// than silently orphaned.
func (c *Core) request(id string, mt proto.MsgType, act string, unreachable func(string) error) error {
	nc, err := proto.Dial(proto.SockAddr(c.st.Paths(), id))
	if err != nil {
		return unreachable(id)
	}

	defer func() { _ = nc.Close() }()

	conn := proto.NewConn(nc)
	if err := conn.Write(mt, nil); err != nil {
		return unreachable(id)
	}

	_ = nc.SetReadDeadline(time.Now().Add(KillTimeout))

	if err := awaitClose(conn); errors.Is(err, os.ErrDeadlineExceeded) {
		return errors.New("timed out waiting for the session to " + act)
	}

	return nil
}

// requireDead reports an error unless the session's process is really gone. It
// guards the fallbacks for a worker that could not be asked: only a session whose
// process has exited is treated as dead — mirroring Reap — because a live worker
// can lose its socket file (e.g. to a /tmp cleaner pruning the runtime dir) while
// it and its shell run on, and acting behind its back would orphan the session
// (deleting its record) or leave it half-cleared (truncating a log it is still
// appending to).
func (c *Core) requireDead(id string) error {
	sess, err := c.st.GetSession(id)
	if err != nil {
		return err
	}

	if c.sessionLive(sess) {
		return errors.New("session is alive but unreachable (pid " + strconv.Itoa(sess.PID) + ")")
	}

	return nil
}

// KillSession ends a session by asking its worker to shut down, which kills the
// shell and removes the session's files. It blocks until teardown is done, so the
// caller rebuilds its list only after the session is gone.
func (c *Core) KillSession(_, id string) error {
	return c.request(id, proto.MsgKill, "shut down", c.killUnreachable)
}

// killUnreachable kills a session whose worker can't be asked: a dead one is
// simply removed from the store.
func (c *Core) killUnreachable(id string) error {
	if err := c.requireDead(id); err != nil {
		return err
	}

	return c.st.DeleteSession(id)
}

// ClearHistory wipes a session's recorded history by asking its worker to
// truncate the log file it records to, so nothing of the session's past (say, a
// secret echoed to the terminal) survives on disk or can be replayed on a later
// attach. The session keeps running.
func (c *Core) ClearHistory(_, id string) error {
	return c.request(id, proto.MsgClear, "clear its history", c.clearUnreachable)
}

// clearUnreachable clears a session whose worker can't be asked. A dead
// session's history is just its leftover log file, so that is truncated
// directly — the record itself is left for Reap.
func (c *Core) clearUnreachable(id string) error {
	if err := c.requireDead(id); err != nil {
		return err
	}

	if err := os.Truncate(c.st.Paths().LogFile(id), 0); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	return nil
}

// sessionLive reports whether a session's worker is still running. A
// not-yet-recorded PID (<= 0, set only briefly while a session is spawning)
// counts as live so a session mid-spawn is never reaped.
//
// The worker's lock decides the rest (see lock.Probe): a worker takes it
// before its PID is recorded, so a recorded PID with a free lock means that
// worker has exited, however alive the PID looks — after a reboot, or once PIDs
// wrap, a dead session's PID can belong to an unrelated process, and trusting it
// would keep the session listed (and unkillable) forever. Only when the lock
// can't tell (a worker from a tm that predates it) does the PID alone decide.
func (c *Core) sessionLive(s store.Session) bool {
	if s.PID <= 0 {
		return true
	}

	switch lock.Probe(c.st.Paths().LockFile(s.ID)) {
	case lock.Held:
		return true
	case lock.Free:
		return false
	case lock.Unknown:
	}

	return processAlive(s.PID)
}

// Reap drops sessions whose worker is no longer running and reports how many it
// removed. A session whose worker was killed (or whose socket vanished, e.g.
// after a reboot) lingers in the store with a stale PID, so attaching bounces
// straight back to the menu — and without reaping it the user can reselect it
// and bounce forever.
func (c *Core) Reap() (int, error) {
	before, err := c.st.ListSessions()
	if err != nil {
		return 0, err
	}

	if err := c.st.Prune(c.sessionLive); err != nil {
		return 0, err
	}

	after, err := c.st.ListSessions()
	if err != nil {
		return 0, err
	}

	return len(before) - len(after), nil
}

// Status snapshots tm as a whole and the sessions of namespace ns, as the store
// holds them: the menu reaps dead sessions as it opens, so this leaves that to it.
func (c *Core) Status(ns string) (proto.Status, error) {
	all, err := c.st.ListSessions()
	if err != nil {
		return proto.Status{}, err
	}

	names, err := c.Namespaces()
	if err != nil {
		return proto.Status{}, err
	}

	p := c.st.Paths()

	s := proto.Status{
		Sessions:   len(all),
		Namespaces: len(names),
		Disk:       c.st.DiskUsage(),
		Home:       p.Home,
		Sockets:    p.Runtime,
	}

	for _, sess := range all {
		if ns != proto.AllNamespaces && sess.Namespace != ns {
			continue
		}

		s.Rows = append(s.Rows, proto.StatusRow{Session: sess, Disk: c.st.SessionDiskUsage(sess.ID)})
	}

	return s, nil
}

// Attach dials a session's worker and sends the attach request, returning the
// connection the session's output then flows on.
func (c *Core) Attach(_, id string, att proto.Attach) (*proto.Conn, error) {
	nc, err := proto.Dial(proto.SockAddr(c.st.Paths(), id))
	if err != nil {
		return nil, err
	}

	conn := proto.NewConn(nc)
	if err := conn.Write(proto.MsgAttach, att.Encode()); err != nil {
		_ = nc.Close()

		return nil, err
	}

	return conn, nil
}

// History opens a session's recorded history: the std.log its worker records
// (every line that scrolled off the session's screen), followed by what the
// screen shows now (see screenSnapshot), so a pager ends where the session is. A
// session whose worker is gone has only its log.
func (c *Core) History(_, id string) (io.ReadCloser, error) {
	log, err := os.Open(c.st.Paths().LogFile(id))
	if err != nil {
		return nil, err
	}

	return readCloser{io.MultiReader(log, bytes.NewReader(c.screenSnapshot(id))), log}, nil
}

type readCloser struct {
	io.Reader
	io.Closer
}

// screenSnapshot asks a session's worker for what its main screen shows, as
// history text (see proto.MsgScreen) — nil if the worker can't be reached or
// doesn't answer within KillTimeout.
func (c *Core) screenSnapshot(id string) []byte {
	nc, err := proto.Dial(proto.SockAddr(c.st.Paths(), id))
	if err != nil {
		return nil
	}

	defer func() { _ = nc.Close() }()

	conn := proto.NewConn(nc)
	if conn.Write(proto.MsgScreen, nil) != nil {
		return nil
	}

	_ = nc.SetReadDeadline(time.Now().Add(KillTimeout))

	var snap []byte

	for {
		mt, payload, err := conn.Read()
		if err != nil {
			return snap // the worker closes the connection once it has sent it all
		}

		if mt == proto.MsgOutput {
			snap = append(snap, payload...)
		}
	}
}
