package server

import (
	"time"

	"github.com/ysmood/tm/pkg/proto"
)

// innerTMWait bounds how long telling a session's terminals that a tm runs
// inside it waits on a terminal that isn't reading, so one stuck stream can't
// hold up the tm that asked.
const innerTMWait = 2 * time.Second

// terms is what the server knows of the terminals attached to one local
// session — every attach stream to its worker passes through here — and of
// the tms running inside its shell.
type terms struct {
	// scopes is each attached terminal's stream, with the namespace it came in
	// through ("" for the local socket).
	scopes map[*proto.Conn]string
	// typed is the terminal that last sent input, and active the one that last
	// typed, attached or resized. They mirror the worker's choice of where a
	// switch goes (see worker.switchTarget): the terminal its user typed the tm
	// that asked into.
	typed, active *proto.Conn
	// holds is the rpc streams of the tms running inside the session (see
	// OpSessionsHold).
	holds map[*proto.Conn]struct{}
}

// termsOf returns session id's terms, making them when there are none. The
// caller holds s.mu.
func (s *Server) termsOf(id string) *terms {
	t := s.terms[id]
	if t == nil {
		t = &terms{scopes: map[*proto.Conn]string{}, holds: map[*proto.Conn]struct{}{}}
		s.terms[id] = t
	}

	return t
}

// forgetTerms drops session id's terms once nothing is left in them. The
// caller holds s.mu.
func (s *Server) forgetTerms(id string) {
	if t := s.terms[id]; t != nil && len(t.scopes) == 0 && len(t.holds) == 0 {
		delete(s.terms, id)
	}
}

// addTerm records terminal c, which came in through scope, attached to
// session id, and tells it whether a tm runs inside the session.
func (s *Server) addTerm(id string, c *proto.Conn, scope string) {
	s.innerMu.Lock()
	defer s.innerMu.Unlock()

	s.mu.Lock()
	t := s.termsOf(id)
	t.scopes[c] = scope
	t.active = c
	held := len(t.holds) > 0
	s.mu.Unlock()

	if held {
		tellInnerTM([]*proto.Conn{c}, true)
	}
}

// dropTerm forgets terminal c, which left session id.
func (s *Server) dropTerm(id string, c *proto.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()

	t := s.terms[id]
	if t == nil {
		return
	}

	delete(t.scopes, c)

	if t.typed == c {
		t.typed = nil
	}

	if t.active == c {
		t.active = nil
	}

	s.forgetTerms(id)
}

// noteTerm records that terminal c of session id typed (typed) or resized.
func (s *Server) noteTerm(id string, c *proto.Conn, typed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	t := s.terms[id]
	if t == nil {
		return
	}

	if typed {
		t.typed = c
	}

	t.active = c
}

// reaches reports whether the terminal a switch from session id would move
// can reach namespace ns: one that came in through a shared namespace reaches
// only that namespace.
func (s *Server) reaches(id, ns string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	t := s.terms[id]
	if t == nil {
		return true
	}

	c := t.typed
	if c == nil {
		c = t.active
	}

	scope, ok := t.scopes[c]
	if !ok {
		for _, sc := range t.scopes {
			scope, ok = sc, true

			break
		}
	}

	return !ok || scope == "" || scope == ns
}

// hold records that the tm on rpc stream c runs inside session id. The
// session's terminals are told before it returns when it is the first, so the
// menu that tm draws next reaches them after the news.
func (s *Server) hold(id string, c *proto.Conn) {
	s.innerMu.Lock()
	defer s.innerMu.Unlock()

	s.mu.Lock()
	t := s.termsOf(id)
	first := len(t.holds) == 0
	t.holds[c] = struct{}{}
	conns := t.conns()
	s.mu.Unlock()

	if first {
		tellInnerTM(conns, true)
	}
}

// release records that the tm on rpc stream c left session id. The session's
// terminals are told before it returns when it was the last, so its shell's
// prompt reaches them after the news.
func (s *Server) release(id string, c *proto.Conn) {
	s.innerMu.Lock()
	defer s.innerMu.Unlock()

	s.mu.Lock()

	t := s.terms[id]
	if t == nil {
		s.mu.Unlock()

		return
	}

	_, had := t.holds[c]
	delete(t.holds, c)
	last := had && len(t.holds) == 0
	conns := t.conns()

	s.forgetTerms(id)
	s.mu.Unlock()

	if last {
		tellInnerTM(conns, false)
	}
}

// releaseAll releases every session the tm on rpc stream c held: its stream
// ended, so it is gone.
func (s *Server) releaseAll(c *proto.Conn) {
	s.mu.Lock()

	var ids []string

	for id, t := range s.terms {
		if _, ok := t.holds[c]; ok {
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()

	for _, id := range ids {
		s.release(id, c)
	}
}

// conns lists t's terminals. The caller holds s.mu.
func (t *terms) conns() []*proto.Conn {
	out := make([]*proto.Conn, 0, len(t.scopes))
	for c := range t.scopes {
		out = append(out, c)
	}

	return out
}

// tellInnerTM tells each terminal whether a tm runs inside its session,
// waiting at most innerTMWait for them all.
func tellInnerTM(conns []*proto.Conn, on bool) {
	if len(conns) == 0 {
		return
	}

	payload := []byte{0}
	if on {
		payload[0] = 1
	}

	done := make(chan struct{}, len(conns))

	for _, c := range conns {
		go func() {
			_ = c.Write(proto.MsgInnerTM, payload)

			done <- struct{}{}
		}()
	}

	timeout := time.After(innerTMWait)

	for range conns {
		select {
		case <-done:
		case <-timeout:
			return
		}
	}
}
