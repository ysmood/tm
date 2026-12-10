package server

import (
	"errors"
	"net"
	"sync/atomic"

	"github.com/ysmood/tm/pkg/proto"
)

// forwardTarget is the namespace a local request is about, for routing it.
func forwardTarget(op string, a proto.Args) string {
	switch op {
	case proto.OpNamespacesRename:
		return a.ID
	case proto.OpSessionsCreate:
		if a.Create != nil {
			return a.Create.NS
		}
	case proto.OpSessionsList, proto.OpSessionsGet, proto.OpSessionsPropose, proto.OpSessionsRename,
		proto.OpSessionsKill, proto.OpSessionsClear, proto.OpDirsKnown, proto.OpDirsList:
		return a.NS
	}

	return ""
}

// forward carries out a local request about a remote namespace by relaying it
// to that namespace's server, reporting ok=false for a request about a local
// one. The session list comes from the cache the remote's events keep, so it
// answers at once; the rest wait on the remote, at most remoteTimeout.
func (s *Server) forward(op string, a proto.Args) (res any, ok bool, err error) {
	r := s.remote(forwardTarget(op, a))
	if r == nil {
		return nil, false, nil
	}

	if op == proto.OpSessionsList {
		r.mu.Lock()
		defer r.mu.Unlock()

		return append([]proto.Session{}, r.sessions...), true, nil
	}

	c, err := r.client()
	if err != nil {
		return nil, true, err
	}

	switch op {
	case proto.OpNamespacesRename:
		_, err = timed(func() (any, error) { return nil, c.RenameNamespace(a.ID, a.Name) })
		if err == nil {
			s.syncRemote(r, a.Name, "")
		}
	case proto.OpSessionsGet:
		res, err = timed(func() (proto.Session, error) { return c.Session(a.NS, a.ID) })
	case proto.OpSessionsPropose:
		res, err = timed(func() (string, error) { return c.ProposeName(a.NS, a.Cwd) })
	case proto.OpSessionsCreate:
		// The directory is one of the remote machine's, picked from its sessions'
		// (or typed); the remote server falls back to its own when it has no such
		// directory. Never the local client's environment or shell: they belong
		// to this machine.
		req := proto.CreateSession{NS: a.Create.NS, Name: a.Create.Name, Cwd: a.Create.Cwd}
		res, err = timed(func() (proto.Session, error) { return c.CreateSession(req) })
	case proto.OpSessionsRename:
		_, err = timed(func() (any, error) { return nil, c.RenameSession(a.NS, a.ID, a.Name) })
	case proto.OpSessionsKill:
		_, err = timed(func() (any, error) { return nil, c.KillSession(a.NS, a.ID) })
		if err == nil {
			s.dropRemoteSession(r, a.ID)
		}
	case proto.OpSessionsClear:
		_, err = timed(func() (any, error) { return nil, c.ClearHistory(a.NS, a.ID) })
	case proto.OpDirsKnown:
		res, err = timed(func() (proto.Dirs, error) { return c.KnownDirs(a.NS) })
	case proto.OpDirsList:
		res, err = timed(func() (proto.DirList, error) { return c.ListDir(a.NS, a.Cwd) })
	}

	return res, true, err
}

// openRemote opens a stream of the given kind to remote namespace r's server
// and sends its opening frame, returning once the remote accepted it. Over a
// slow link each round trip shows, so it spends one where it could spend
// three: the connection was dialed ahead (see remote.spare), and the opening
// frame goes out behind the Hello without waiting for its answer. A stream
// dialed ahead may have died since; one that fails before the remote server
// answered is tried again on a new connection.
//
// It returns the stream and what the remote server's OK carried.
func (s *Server) openRemote(r *remote, kind string, t proto.MsgType, payload []byte) (*proto.Conn, []byte, error) {
	if nc := r.takeSpare(); nc != nil {
		r.dialAhead()

		rc, ok, err := openOn(nc, kind, t, payload)
		if err == nil || answered(err) {
			return rc, ok, err
		}
	}

	nc, err := r.dialWith(s.topt)
	if err != nil {
		return nil, nil, errors.New("namespace " + r.ns.Name + " can't be reached: " + err.Error())
	}

	r.dialAhead()

	return openOn(nc, kind, t, payload)
}

// openOn opens a stream of the given kind on connection nc, with its opening
// frame, returning it and what the other end's OK carried once it accepted the
// stream. It closes nc on failure.
func openOn(nc net.Conn, kind string, t proto.MsgType, payload []byte) (*proto.Conn, []byte, error) {
	rc := proto.NewConn(nc)

	var ok []byte

	_, err := proto.OpenWith(rc, proto.Hello{Proto: proto.Version, Kind: kind}, "remote server", t, payload)
	if err == nil {
		ok, err = proto.ReadReply(rc)
	}

	if err != nil {
		_ = rc.Close()

		return nil, nil, err
	}

	return rc, ok, nil
}

// answered reports whether err is the other end's answer to a stream being
// opened — a refusal, a Bye, another protocol — rather than the connection
// failing under it.
func answered(err error) bool {
	var (
		refused  *proto.RemoteError
		bye      *proto.ByeError
		mismatch *proto.MismatchError
	)

	return errors.As(err, &refused) || errors.As(err, &bye) || errors.As(err, &mismatch)
}

// attachRemote relays an attach stream to a session of remote namespace r.
// Frames are copied both ways as they are, Pings included — the relay and the
// remote worker keep the stream alive between them. A stream the remote end
// loses is lost here too, so the relay reconnects; a Bye from the remote server
// is passed on, except that its stopping is not this server's.
func (s *Server) attachRemote(c *proto.Conn, r *remote, att proto.Attach) {
	rc, _, err := s.openRemote(r, proto.KindAttach, proto.MsgAttach, att.Encode())
	if err != nil {
		_ = c.WriteString(proto.MsgError, err.Error())

		return
	}

	defer func() { _ = rc.Close() }()

	r.mu.Lock()
	r.attaches++
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		r.attaches--
		r.mu.Unlock()
		s.use(r)
	}()

	if c.Write(proto.MsgOK, nil) != nil {
		return
	}

	// The remote server says Exit too when the worker lets go of a terminal that
	// detached, so only an Exit with no Detach before it ended the session.
	var detached atomic.Bool

	go func() {
		copyDetach(rc, c, &detached)
		_ = rc.Close()
	}()

	for {
		mt, payload, err := rc.Read()
		if err != nil {
			return
		}

		// Before the terminal hears of it, so the menu it goes back to no
		// longer lists the session.
		if mt == proto.MsgExit && !detached.Load() {
			s.dropRemoteSession(r, att.ID)
		}

		if mt == proto.MsgBye && (string(payload) == proto.ByeStopping || string(payload) == proto.ByeRestarting) {
			payload = []byte(proto.ByeRemoteStopped)
		}

		if c.Write(mt, payload) != nil {
			return
		}
	}
}

// copyDetach copies a terminal's frames from src to dst, as copyFrames does,
// setting detached once the terminal detaches.
func copyDetach(dst, src *proto.Conn, detached *atomic.Bool) {
	for {
		mt, payload, err := src.Read()
		if err != nil {
			return
		}

		if mt == proto.MsgDetach {
			detached.Store(true)
		}

		if dst.Write(mt, payload) != nil {
			return
		}
	}
}

// historyRemote relays a history stream from a session of remote namespace r.
func (s *Server) historyRemote(c *proto.Conn, r *remote, req proto.HistoryReq) {
	rc, ok, err := s.openRemote(r, proto.KindHistory, proto.MsgHistory, req.Encode())
	if err != nil {
		_ = c.WriteString(proto.MsgError, err.Error())

		return
	}

	defer func() { _ = rc.Close() }()

	if c.Write(proto.MsgOK, ok) != nil {
		return
	}

	copyFrames(c, rc)
}

// switchOutOfScope is shown on a terminal attached through a shared namespace
// when a tm in its session tried to switch it to a session outside the
// namespace, which that terminal can't reach.
var switchOutOfScope = []byte("\r\n\x1b[38;5;245m[tm can't switch out of a shared namespace]\x1b[0m\r\n")
