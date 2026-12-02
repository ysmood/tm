package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"slices"
	"time"

	"tailscale.com/tailcfg"

	"github.com/ysmood/tm/pkg/proto"
	"github.com/ysmood/tm/pkg/transport"
)

const (
	// shareTimeout bounds how long sharing waits for a namespace's listener to
	// come up: fetching the relay list and picking a region take a moment.
	shareTimeout = 30 * time.Second
	// letInWindow is how long a shared namespace lets the next machine in, from
	// when its address is shown.
	letInWindow = 3 * time.Minute
)

// shareSecret is what a shared namespace keeps in its secret file: the keys its
// address comes from, and the machines it let in, by their public keys.
type shareSecret struct {
	transport.Keys

	Clients []string `json:"clients,omitempty"`
}

// share is one shared namespace's tailcat listener, and the streams that came
// in through it — what a rotation or an unshare cuts off.
type share struct {
	ns string
	// ready is closed once the listener is up, or failed (err).
	ready chan struct{}
	t     *transport.Share
	err   error
	// sec is what the share keeps on disk, and until when it lets the next
	// machine in (zero: it doesn't). Both are guarded by Server.mu.
	sec   *shareSecret
	until time.Time

	streams map[*proto.Conn]struct{}
}

// state is how the share is doing, for Namespace.State. The caller holds s.mu.
func (sh *share) state() string {
	select {
	case <-sh.ready:
	default:
		return proto.StateStarting
	}

	switch {
	case sh.err != nil:
		return "error: " + sh.err.Error()
	case time.Now().Before(sh.until):
		return proto.StateLettingIn
	}

	return ""
}

// startShares brings up a listener for every namespace left shared, in the
// background, each with its saved keys so its address doesn't change. Menus
// don't wait for the relay: a namespace shows starting until it is up.
func (s *Server) startShares() {
	list, err := s.core.st.ListNamespaces()
	if err != nil {
		log.Printf("list namespaces: %v", err)

		return
	}

	for _, ns := range list {
		if !ns.Shared || ns.IsRemote() {
			continue
		}

		sec, err := s.loadSecret(ns.ID)
		if err != nil || sec == nil {
			log.Printf("namespace %s is shared but has no usable keys: %v", ns.ID, err)

			continue
		}

		s.mu.Lock()
		s.startShare(ns.ID, sec)
		s.mu.Unlock()
	}
}

// startShare starts the listener for namespace id with sec's keys, in the
// background, and records it. The caller holds s.mu.
func (s *Server) startShare(id string, sec *shareSecret) *share {
	sh := &share{ns: id, ready: make(chan struct{}), sec: sec, streams: map[*proto.Conn]struct{}{}}
	s.shares[id] = sh

	go s.listenShare(sh)

	return sh
}

// listenShare brings sh's listener up, then takes the streams that come in
// through it. One that can't come up — the relay out of reach, as at boot
// before the network is — is tried again, backing off, for as long as sh is
// the namespace's share. sh is ready after the first try either way, so
// whoever shared it hears why it failed, and its state says so until a try
// succeeds.
func (s *Server) listenShare(sh *share) {
	region := sh.sec.Region
	backoff := time.Second

	for first := true; ; first = false {
		t, current := s.tryListen(sh, &region, first)
		if !current {
			return
		}

		if t != nil {
			s.acceptShared(sh, t)

			return
		}

		if !s.waitRetry(sh, backoff) {
			return
		}

		backoff = min(2*backoff, maxBackoff)
	}
}

// tryListen tries once to bring sh's listener up, and records how it went on
// sh: always the first time, which makes sh ready, and after that only while
// sh is still the namespace's share. It returns the listener, if it came up,
// and whether sh is still the share: if not, the listener is closed. region is
// the region last saved for sh's keys, which a listener that picked another
// saves.
func (s *Server) tryListen(sh *share, region *tailcfg.DERPRegionID, first bool) (*transport.Share, bool) {
	sec := sh.sec

	ctx, cancel := context.WithTimeout(context.Background(), shareTimeout)
	t, err := transport.Listen(ctx, &sec.Keys, s.topt)

	cancel()

	if err == nil && sec.Region != *region {
		// The region picked is the address's from now on.
		*region = sec.Region
		err = s.saveSecret(sh.ns, sec)
	}

	s.mu.Lock()
	current := s.shares[sh.ns] == sh && !s.stopping

	if current || first {
		sh.t, sh.err = t, err
	}

	if first {
		close(sh.ready)
	}
	s.mu.Unlock()

	if err != nil {
		log.Printf("share namespace %s: %v", sh.ns, err)
	}

	if !current {
		if t != nil {
			_ = t.Close()
		}

		return nil, false
	}

	s.broadcast(proto.Event{Kind: proto.EventNamespaces})

	return t, true
}

// waitRetry waits d before sh's listener is tried again, reporting false when
// there is no reason to: the server stopped, or sh is no longer the
// namespace's share — unshared, rotated, or shared again meanwhile.
func (s *Server) waitRetry(sh *share, d time.Duration) bool {
	select {
	case <-time.After(d):
	case <-s.stopped:
		return false
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.shares[sh.ns] == sh
}

// acceptShared serves each stream that comes in through sh's listener t,
// until it is closed.
func (s *Server) acceptShared(sh *share, t *transport.Share) {
	for {
		nc, err := t.Accept()
		if err != nil {
			return
		}

		go s.serveShared(sh, nc)
	}
}

// serveShared serves a stream that came in through sh, if the machine that
// opened it is let in; otherwise it is refused, saying so.
func (s *Server) serveShared(sh *share, nc net.Conn) {
	machine, err := sh.t.Identify(nc)
	if err != nil {
		_ = nc.Close()

		return
	}

	if s.letIn(sh, machine) {
		s.serveConn(nc, sh.ns)

		return
	}

	c := proto.NewConn(nc)
	defer func() { _ = c.Close() }()

	_ = proto.Refuse(c, proto.ByeNotLetIn)
}

// letIn reports whether the machine with public key peer may use sh's
// namespace: one let in before may, and so may the first to come while sh lets
// one in — which is let in for good, and closes the window.
func (s *Server) letIn(sh *share, peer string) bool {
	s.mu.Lock()
	known := slices.Contains(sh.sec.Clients, peer)
	s.mu.Unlock()

	if known {
		return true
	}

	// Holding recordMu, a rotation can't save new keys between the check that
	// sh is still the namespace's share and the save below.
	s.recordMu.Lock()
	defer s.recordMu.Unlock()

	s.mu.Lock()

	if slices.Contains(sh.sec.Clients, peer) {
		s.mu.Unlock()

		return true
	}

	if s.shares[sh.ns] != sh || !time.Now().Before(sh.until) {
		s.mu.Unlock()

		return false
	}

	sh.sec.Clients = append(slices.Clone(sh.sec.Clients), peer)
	sh.until = time.Time{}
	sec := *sh.sec
	s.mu.Unlock()

	if err := s.saveSecret(sh.ns, &sec); err != nil {
		log.Printf("namespace %s: save the machine let in: %v", sh.ns, err)
	}

	log.Printf("namespace %s let a machine in", sh.ns)
	s.broadcast(proto.Event{Kind: proto.EventNamespaces})

	return true
}

// openWindow has sh let in the next machine to connect, for s.window.
func (s *Server) openWindow(sh *share) {
	s.mu.Lock()
	sh.until = time.Now().Add(s.window)
	s.mu.Unlock()

	s.broadcast(proto.Event{Kind: proto.EventNamespaces})

	// The state changes again when the window closes.
	time.AfterFunc(s.window, func() { s.broadcast(proto.Event{Kind: proto.EventNamespaces}) })
}

// waitShare waits for sh's listener and returns its address, opening the
// window that lets the next machine in: the address was asked for to be shown.
func (s *Server) waitShare(sh *share) (string, error) {
	select {
	case <-sh.ready:
	case <-time.After(shareTimeout):
		return "", errors.New("timed out sharing the namespace")
	}

	s.mu.Lock()
	t, err := sh.t, sh.err
	s.mu.Unlock()

	if err != nil {
		return "", err
	}

	s.openWindow(sh)

	return t.Addr(), nil
}

// Share shares local namespace id and returns its address, or just returns the
// address of one already shared. Either way, the namespace lets in the next
// machine to connect, for letInWindow.
func (s *Server) Share(id string) (string, error) {
	s.recordMu.Lock()
	defer s.recordMu.Unlock()

	ns, err := s.core.st.GetNamespace(id)
	if err != nil {
		return "", err
	}

	if ns.IsRemote() {
		return "", errors.New("only a namespace of this machine can be shared")
	}

	s.mu.Lock()

	sh := s.shares[id]
	if sh != nil && sh.state() != proto.StateStarting && sh.err != nil {
		delete(s.shares, id) // it failed to come up: try again

		sh = nil
	}
	s.mu.Unlock()

	if sh == nil {
		if sh, err = s.newShare(ns); err != nil {
			return "", err
		}
	}

	return s.waitShare(sh)
}

// newShare marks ns shared and starts its listener, with the keys it kept from
// an earlier share or new ones.
func (s *Server) newShare(ns proto.Namespace) (*share, error) {
	sec, err := s.loadSecret(ns.ID)
	if err != nil {
		return nil, err
	}

	if sec == nil {
		sec = &shareSecret{Keys: *transport.NewKeys()}
		if err := s.saveSecret(ns.ID, sec); err != nil {
			return nil, err
		}
	}

	ns.Shared = true
	if err := s.core.st.SaveNamespace(ns); err != nil {
		return nil, err
	}

	s.mu.Lock()
	sh := s.startShare(ns.ID, sec)
	s.mu.Unlock()

	s.broadcast(proto.Event{Kind: proto.EventNamespaces})

	return sh, nil
}

// Rotate gives shared namespace id a new address: new keys, a new listener,
// and everyone connected through the old one is sent Bye rotated and cut off.
// The machines let in are forgotten, and only the one to connect next with the
// new address is let in: this is how access is revoked.
func (s *Server) Rotate(id string) (string, error) {
	s.recordMu.Lock()
	defer s.recordMu.Unlock()

	s.mu.Lock()
	old := s.shares[id]
	s.mu.Unlock()

	if old == nil {
		return "", errors.New("the namespace isn't shared")
	}

	sec := &shareSecret{Keys: *transport.NewKeys()}
	if err := s.saveSecret(id, sec); err != nil {
		return "", err
	}

	s.mu.Lock()
	sh := s.startShare(id, sec)
	s.mu.Unlock()

	s.cutOff(old, proto.ByeRotated)

	return s.waitShare(sh)
}

// Unshare stops sharing namespace id: its listener goes, everyone connected
// through it is sent Bye unshared and cut off, and its keys are deleted, so
// sharing it again gives a new address.
func (s *Server) Unshare(id string) error {
	s.recordMu.Lock()
	defer s.recordMu.Unlock()

	return s.unshare(id)
}

// unshare is Unshare for a caller holding s.recordMu.
func (s *Server) unshare(id string) error {
	ns, err := s.core.st.GetNamespace(id)
	if err != nil {
		return err
	}

	s.mu.Lock()
	sh := s.shares[id]
	delete(s.shares, id)
	s.mu.Unlock()

	if sh != nil {
		s.cutOff(sh, proto.ByeUnshared)
	}

	if err := s.core.st.DeleteSecret(id); err != nil {
		return err
	}

	if ns.Shared {
		ns.Shared = false
		if err := s.core.st.SaveNamespace(ns); err != nil {
			return err
		}
	}

	s.broadcast(proto.Event{Kind: proto.EventNamespaces})

	return nil
}

// cutOff stops sh taking streams, says Bye with reason on the ones it took,
// and shuts its tailcat server down once they are told — in the background, so
// the caller doesn't wait on a slow peer.
func (s *Server) cutOff(sh *share, reason string) {
	s.mu.Lock()

	conns := make([]*proto.Conn, 0, len(sh.streams))
	for c := range sh.streams {
		conns = append(conns, c)
	}
	s.mu.Unlock()

	go func() {
		<-sh.ready

		s.mu.Lock()
		t := sh.t
		s.mu.Unlock()

		if t != nil {
			t.StopAccepting()
		}

		s.byeAndDrain(conns, reason)

		if t != nil {
			_ = t.Close()
		}
	}()
}

// stopShares stops every listener taking streams, for a server that is
// restarting: a machine reconnecting must wait for the new one.
func (s *Server) stopShares() {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, sh := range s.shares {
		if sh.t != nil {
			sh.t.StopAccepting()
		}
	}
}

// closeShares shuts every listener that is up down, for a server that is
// stopping: one still coming up closes itself, seeing the server stop. Their
// streams were told Bye with the rest.
func (s *Server) closeShares() {
	s.mu.Lock()

	listeners := make([]*transport.Share, 0, len(s.shares))
	for _, sh := range s.shares {
		if sh.t != nil {
			listeners = append(listeners, sh.t)
		}
	}
	s.mu.Unlock()

	for _, t := range listeners {
		_ = t.Close()
	}
}

// loadSecret reads namespace id's secret file, or nil when it has none.
func (s *Server) loadSecret(id string) (*shareSecret, error) {
	data, err := s.core.st.Secret(id)
	if err != nil || data == nil {
		return nil, err
	}

	var sec shareSecret
	if err := json.Unmarshal(data, &sec); err != nil {
		return nil, err
	}

	return &sec, nil
}

func (s *Server) saveSecret(id string, sec *shareSecret) error {
	data, err := json.Marshal(sec)
	if err != nil {
		return err
	}

	return s.core.st.SaveSecret(id, data)
}

// shareAddr reports whether addr is the address of a namespace this server
// shares.
func (s *Server) shareAddr(addr string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, sh := range s.shares {
		if sh.t != nil && sh.t.Addr() == addr {
			return true
		}
	}

	return false
}

// shareState is the state of namespace id's share, for Namespace.State.
func (s *Server) shareState(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()

	if sh := s.shares[id]; sh != nil {
		return sh.state()
	}

	return ""
}
