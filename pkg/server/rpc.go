package server

import (
	"encoding/json"
	"errors"
	"os"

	"github.com/ysmood/tm/pkg/proto"
)

// errStop is what the server.stop handler returns once the reply is ready: the
// stream loop sends the reply, then stops the server.
var errStop = errors.New("stop")

// serveRPC serves an rpc stream: each request is handled on its own goroutine,
// so a slow one (a create waiting for its worker) holds up no other, and the
// replies go back as they are ready.
func (s *Server) serveRPC(c *proto.Conn) {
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

		go s.answer(c, req)
	}
}

// answer handles one request and writes its reply.
func (s *Server) answer(c *proto.Conn, req proto.Request) {
	result, err := s.handle(c, req)

	stop := errors.Is(err, errStop)
	if stop {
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

	if stop {
		s.Stop()
	}
}

// handle carries out one request, returning its result.
func (s *Server) handle(c *proto.Conn, req proto.Request) (any, error) {
	var a proto.Args
	if len(req.Args) > 0 {
		if err := json.Unmarshal(req.Args, &a); err != nil {
			return nil, err
		}
	}

	switch req.Op {
	case proto.OpSubscribe:
		s.mu.Lock()
		s.subs[c] = struct{}{}
		s.mu.Unlock()

		return true, nil
	case proto.OpServerStop:
		return nil, errStop
	case proto.OpStatus:
		st, err := s.core.Status(a.NS)
		st.ServerPID, st.ServerStarted = os.Getpid(), s.started

		return st, err
	}

	if res, ok, err := s.handleNamespaces(req.Op, a); ok {
		return res, err
	}

	return s.handleSessions(req.Op, a)
}

// handleNamespaces carries out the namespace requests, reporting ok=false for
// any other.
func (s *Server) handleNamespaces(op string, a proto.Args) (res any, ok bool, err error) {
	switch op {
	case proto.OpNamespacesList:
		res, err = s.core.Namespaces()

		return res, true, err
	case proto.OpNamespacesCreate:
		res, err = s.record(proto.EventNamespaces, func() (any, error) { return s.core.CreateNamespace(a.Name) })
	case proto.OpNamespacesRename:
		res, err = s.record(proto.EventNamespaces, func() (any, error) { return nil, s.core.RenameNamespace(a.ID, a.Name) })
	case proto.OpNamespacesDrop:
		res, err = s.record(proto.EventNamespaces, func() (any, error) { return nil, s.core.DropNamespace(a.ID) })
		if err == nil {
			s.broadcast(proto.Event{Kind: proto.EventSessions})
		}
	default:
		return nil, false, nil
	}

	return res, true, err
}

// handleSessions carries out the session requests.
func (s *Server) handleSessions(op string, a proto.Args) (any, error) {
	switch op {
	case proto.OpSessionsList:
		list, err := s.core.Sessions(a.NS)
		if err != nil {
			return nil, err
		}

		return s.markIncompatible(list), nil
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
