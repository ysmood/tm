package server

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/ysmood/tm/pkg/dirs"
	"github.com/ysmood/tm/pkg/proto"
)

// errStop and errRestart are what the server.stop and server.restart handlers
// return once the reply is ready: the stream loop sends the reply, then stops
// or restarts the server.
var (
	errStop    = errors.New("stop")
	errRestart = errors.New("restart")
)

// serveRPC serves an rpc stream: each request is handled on its own goroutine,
// so a slow one (a create waiting for its worker) holds up no other, and the
// replies go back as they are ready.
func (s *Server) serveRPC(c *proto.Conn, scope string) {
	c.KeepAlive(proto.PingEvery, proto.PingTimeout)

	for {
		mt, payload, err := c.Read()
		if err != nil {
			return
		}

		if mt != proto.MsgRequest {
			continue
		}

		var req proto.Request
		if err := json.Unmarshal(payload, &req); err != nil {
			continue
		}

		go s.answer(c, req, scope)
	}
}

// answer handles one request and writes its reply.
func (s *Server) answer(c *proto.Conn, req proto.Request, scope string) {
	result, err := s.handle(c, req, scope)

	stop, restart := errors.Is(err, errStop), errors.Is(err, errRestart)
	if stop || restart {
		err = nil
	}

	reply := proto.Reply{ID: req.ID}

	if err != nil {
		reply.Error = err.Error()
	} else if result != nil {
		data, merr := json.Marshal(result)
		if merr != nil {
			reply.Error = merr.Error()
		} else {
			reply.Result = data
		}
	}

	if data, merr := json.Marshal(reply); merr == nil {
		_ = c.Write(proto.MsgReply, data)
	}

	switch {
	case stop:
		s.Stop()
	case restart:
		s.Restart()
	}
}

// handle carries out one request, returning its result. A caller scoped to a
// namespace (see serveConn) has the request checked and narrowed to it first.
func (s *Server) handle(c *proto.Conn, req proto.Request, scope string) (any, error) {
	var a proto.Args
	if len(req.Args) > 0 {
		if err := json.Unmarshal(req.Args, &a); err != nil {
			return nil, err
		}
	}

	if scope != "" {
		if err := s.narrow(req.Op, &a, scope); err != nil {
			return nil, err
		}
	} else if res, ok, err := s.forward(req.Op, a); ok {
		return res, err
	}

	switch req.Op {
	case proto.OpSubscribe:
		s.mu.Lock()
		s.subs[c] = struct{}{}
		s.mu.Unlock()

		return true, nil
	case proto.OpServerStop:
		return nil, errStop
	case proto.OpServerRestart:
		return nil, errRestart
	case proto.OpStatus:
		return s.status(a.NS, scope)
	case proto.OpNamespacesList:
		return s.namespaces(scope)
	case proto.OpSessionsHold:
		s.hold(a.ID, c)

		return true, nil
	case proto.OpSessionsRelease:
		s.release(a.ID, c)

		return true, nil
	}

	if res, ok, err := s.handleDirs(req.Op, a); ok {
		return res, err
	}

	if res, ok, err := s.handleNamespaces(req.Op, a); ok {
		return res, err
	}

	res, err := s.handleSessions(req.Op, a)
	s.noteCreated(scope, req.Op, a, err)

	return res, err
}

// handleDirs carries out the requests about this machine's directories,
// which another machine's directory picker makes, reporting ok=false for any
// other.
func (s *Server) handleDirs(op string, a proto.Args) (res any, ok bool, err error) {
	switch op {
	case proto.OpDirsKnown:
		res, err = s.core.KnownDirs(a.NS)
	case proto.OpDirsList:
		res, err = s.core.ListDir(a.NS, a.Cwd)
	default:
		return nil, false, nil
	}

	return res, true, err
}

// noteCreated remembers where a session another machine started — one that
// came in through scope — starts, once request op, which ended with err, has
// started it: it says where that machine's user works here, and leads its
// picker next time (see Core.KnownDirs).
func (s *Server) noteCreated(scope, op string, a proto.Args, err error) {
	if err == nil && scope != "" && op == proto.OpSessionsCreate && a.Create != nil {
		_ = s.core.st.UseRecent(dirs.RecentKey(a.Create.Cwd))
	}
}

// namespaces lists the namespaces a caller sees, with their state: every one
// for a local caller, the one it came in through for a scoped one.
func (s *Server) namespaces(scope string) ([]proto.Namespace, error) {
	list, err := s.core.Namespaces()
	if err != nil {
		return nil, err
	}

	out := list[:0]

	for _, ns := range list {
		if scope != "" && ns.ID != scope {
			continue
		}

		if ns.IsRemote() {
			ns.State, ns.Sessions = s.remoteState(ns.ID), s.remoteCount(ns.ID)
		} else {
			ns.State = s.shareState(ns.ID)
		}

		out = append(out, ns)
	}

	return out, nil
}

// errOutOfScope refuses what a caller that came in through a shared namespace
// may not do: act on the machine as a whole, or manage the namespace's sharing.
var errOutOfScope = errors.New("not allowed through a shared namespace")

// narrow checks a request from a caller scoped to namespace scope, and narrows
// it to that namespace. Such a caller can do everything a local one can within
// the namespace, except manage its sharing or drop it — anyone holding the
// address could otherwise lock every other holder out. This keeps the menu
// simple; it is not a security boundary, since a shell in the namespace runs as
// the user on this machine.
func (s *Server) narrow(op string, a *proto.Args, scope string) error {
	switch op {
	case proto.OpSubscribe, proto.OpSessionsReap, proto.OpNamespacesList:
		return nil
	case proto.OpStatus, proto.OpSessionsList, proto.OpDirsKnown, proto.OpDirsList:
		a.NS = scope

		return nil
	case proto.OpNamespacesRename:
		if a.ID != scope {
			return errOutOfScope
		}

		return nil
	case proto.OpSessionsGet, proto.OpSessionsRename, proto.OpSessionsKill, proto.OpSessionsClear:
		return s.sessionInScope(scope, a.ID)
	case proto.OpSessionsSwitch:
		if a.Target == nil || a.Target.NS != scope {
			return errOutOfScope
		}

		if err := s.sessionInScope(scope, a.ID); err != nil {
			return err
		}

		return s.sessionInScope(scope, a.Target.ID)
	case proto.OpSessionsPropose:
		a.NS, a.Cwd = scope, s.remoteCwd(scope, a.Cwd)

		return nil
	case proto.OpSessionsCreate:
		return s.narrowCreate(a, scope)
	}

	return errOutOfScope
}

// narrowCreate fills in a session created from another machine. Its shell
// starts in the directory the caller picked (see remoteCwd), with this server's
// environment and shell: the caller's own belong to a different machine. The
// name, unless given, is proposed from that directory.
func (s *Server) narrowCreate(a *proto.Args, scope string) error {
	if a.Create == nil {
		return errors.New("create: no session")
	}

	req := proto.CreateSession{NS: scope, Name: a.Create.Name, Cwd: s.remoteCwd(scope, a.Create.Cwd)}

	if req.Name == "" {
		name, err := s.core.ProposeName(scope, req.Cwd)
		if err != nil {
			return err
		}

		req.Name = name
	}

	a.Create = &req

	return nil
}

// remoteCwd is where a session created from another machine starts: picked,
// the directory the caller picked from this machine's — when it is one here —
// else that of the namespace's most recently created session, else the home
// directory.
func (s *Server) remoteCwd(ns, picked string) string {
	if filepath.IsAbs(picked) && dirExists(picked) {
		return filepath.Clean(picked)
	}

	if cwd := s.core.st.LastCwd(ns); cwd != "" {
		return cwd
	}

	home, _ := os.UserHomeDir()

	return home
}

// sessionInScope refuses a session outside the namespace a scoped caller came
// in through, as if it didn't exist.
func (s *Server) sessionInScope(scope, id string) error {
	if scope == "" {
		return nil
	}

	if sess, err := s.core.st.GetSession(id); err != nil || sess.Namespace != scope {
		return errors.New("session not found: " + id)
	}

	return nil
}

// handleNamespaces carries out the namespace requests, reporting ok=false for
// any other.
func (s *Server) handleNamespaces(op string, a proto.Args) (res any, ok bool, err error) {
	switch op {
	case proto.OpNamespacesCreate:
		res, err = s.record(proto.EventNamespaces, func() (any, error) { return s.core.CreateNamespace(a.Name) })
	case proto.OpNamespacesRename:
		res, err = s.record(proto.EventNamespaces, func() (any, error) { return nil, s.core.RenameNamespace(a.ID, a.Name) })
	case proto.OpNamespacesDrop:
		res, err = s.record(proto.EventNamespaces, func() (any, error) { return nil, s.drop(a.ID) })
		if err == nil {
			s.broadcast(proto.Event{Kind: proto.EventSessions})
		}
	case proto.OpNamespacesShare:
		res, err = s.Share(a.ID)
	case proto.OpNamespacesRotate:
		res, err = s.Rotate(a.ID)
	case proto.OpNamespacesUnshare:
		err = s.Unshare(a.ID)
	case proto.OpNamespacesConnect:
		res, err = s.Connect(a.Addr)
	default:
		return nil, false, nil
	}

	return res, true, err
}

// drop drops namespace id, first stopping sharing it, and stops following it
// when it is a remote one — after deleting its record, so nothing looking it up
// meanwhile follows it again (see remote). The caller holds s.recordMu.
func (s *Server) drop(id string) error {
	if ns, err := s.core.st.GetNamespace(id); err == nil && ns.Shared && !ns.Default {
		if err := s.unshare(id); err != nil {
			return err
		}
	}

	if err := s.core.DropNamespace(id); err != nil {
		return err
	}

	s.forgetRemote(id)

	return nil
}

// handleSessions carries out the session requests.
func (s *Server) handleSessions(op string, a proto.Args) (any, error) {
	switch op {
	case proto.OpSessionsList:
		list, err := s.core.Sessions(a.NS)
		if err != nil {
			return nil, err
		}

		list = s.markIncompatible(list)

		// Only a local caller asks for "*": a scoped one's list is narrowed to
		// its namespace.
		if a.NS == proto.AllNamespaces {
			list = append(list, s.remoteSessions()...)
		}

		return list, nil
	case proto.OpSessionsGet:
		return s.core.Session(a.NS, a.ID)
	case proto.OpSessionsPropose:
		return s.core.ProposeName(a.NS, a.Cwd)
	case proto.OpSessionsCreate:
		return s.create(a.Create)
	case proto.OpSessionsRename:
		return s.record(proto.EventSessions, func() (any, error) { return nil, s.core.RenameSession(a.NS, a.ID, a.Name) })
	case proto.OpSessionsKill:
		return s.changed(nil, s.core.KillSession(a.NS, a.ID))
	case proto.OpSessionsClear:
		return nil, s.core.ClearHistory(a.NS, a.ID)
	case proto.OpSessionsSwitch:
		if a.Target == nil {
			return nil, errors.New("switch: no target")
		}

		// copyScoped would turn the switch into a notice; refusing it here
		// instead lets the tm that asked attach the target itself.
		if !s.reaches(a.ID, a.Target.NS) {
			return nil, errors.New(proto.OutOfReach)
		}

		return nil, s.core.SwitchSession(a.ID, *a.Target)
	case proto.OpSessionsReap:
		n, err := s.core.Reap()
		if n > 0 {
			s.broadcast(proto.Event{Kind: proto.EventSessions})
		}

		return n, err
	}

	return nil, errors.New("unknown request: " + op)
}

// create starts a new session and takes its worker over, as it does the ones
// already running when the server starts.
func (s *Server) create(req *proto.CreateSession) (any, error) {
	if req == nil {
		return nil, errors.New("create: no session")
	}

	sess, err := s.core.CreateSession(*req)
	if err != nil {
		return nil, err
	}

	if err := s.connectWorker(sess.ID); err != nil {
		return nil, err
	}

	return s.changed(sess, nil)
}

// record runs fn, a request that checks the records before writing them, one
// at a time, then tells subscribers about a change of the given kind.
func (s *Server) record(kind string, fn func() (any, error)) (any, error) {
	s.recordMu.Lock()
	res, err := fn()
	s.recordMu.Unlock()

	if err == nil {
		s.broadcast(proto.Event{Kind: kind})
	}

	return res, err
}

// changed passes a session request's result through, telling subscribers the
// sessions changed when it succeeded.
func (s *Server) changed(res any, err error) (any, error) {
	if err == nil {
		s.broadcast(proto.Event{Kind: proto.EventSessions})
	}

	return res, err
}

// markIncompatible flags the sessions whose worker an older tm started.
func (s *Server) markIncompatible(list []proto.Session) []proto.Session {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range list {
		list[i].Incompatible = s.incompatible[list[i].ID]
	}

	return list
}
