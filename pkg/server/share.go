package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"time"

	"github.com/ysmood/tm/pkg/proto"
	"github.com/ysmood/tm/pkg/transport"
)

// shareTimeout bounds how long sharing waits for a namespace's listener to come
// up: fetching the relay list and picking a region take a moment.
const shareTimeout = 30 * time.Second

// share is one shared namespace's tailcat listener, and the streams that came
// in through it — what a rotation or an unshare cuts off.
type share struct {
	ns string
	// ready is closed once the listener is up, or failed (err).
	ready chan struct{}
	t     *transport.Share
	err   error
	stale bool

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
	case sh.stale:
		return proto.StateStale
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

		keys, err := s.loadKeys(ns.ID)
		if err != nil || keys == nil {
			log.Printf("namespace %s is shared but has no usable keys: %v", ns.ID, err)

			continue
		}

		s.mu.Lock()
		s.startShare(ns.ID, keys)
		s.mu.Unlock()
	}
}

// startShare starts the listener for namespace id with keys, in the
// background, and records it. The caller holds s.mu.
func (s *Server) startShare(id string, keys *transport.Keys) *share {
	sh := &share{ns: id, ready: make(chan struct{}), streams: map[*proto.Conn]struct{}{}}
	s.shares[id] = sh
	pinned := keys.Region != nil

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), shareTimeout)
		defer cancel()

		t, err := transport.Listen(ctx, keys, s.topt)
		if err == nil && !pinned {
			// The region tailcat picked is pinned from now on.
			err = s.saveKeys(id, keys)
		}

		s.mu.Lock()
		current := s.shares[id] == sh && !s.stopping
		sh.t, sh.err = t, err
		close(sh.ready)
		s.mu.Unlock()

		if err != nil {
			log.Printf("share namespace %s: %v", id, err)
		}

		if t == nil {
			return
		}

		if !current {
			_ = t.Close()

			return
		}

		s.broadcast(proto.Event{Kind: proto.EventNamespaces})

		if pinned {
			go s.checkStale(sh, keys)
		}

		for {
			nc, err := t.Accept()
			if err != nil {
				return
			}

			go s.serveConn(nc, id)
		}
	}()

	return sh
}

// checkStale marks a share whose pinned relay region has changed or gone.
func (s *Server) checkStale(sh *share, keys *transport.Keys) {
	ctx, cancel := context.WithTimeout(context.Background(), shareTimeout)
	defer cancel()

	if !transport.Stale(ctx, keys, s.topt) {
		return
	}

	s.mu.Lock()
	sh.stale = true
	s.mu.Unlock()

	s.broadcast(proto.Event{Kind: proto.EventNamespaces})
}

// waitShare waits for sh's listener and returns its address.
func waitShare(sh *share) (string, error) {
	select {
	case <-sh.ready:
	case <-time.After(shareTimeout):
		return "", errors.New("timed out sharing the namespace")
	}

	if sh.err != nil {
		return "", sh.err
	}

	return sh.t.Addr(), nil
}

// Share shares local namespace id and returns its address, or just returns the
// address of one already shared.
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

	return waitShare(sh)
}

// newShare marks ns shared and starts its listener, with the keys it kept from
// an earlier share or new ones.
func (s *Server) newShare(ns proto.Namespace) (*share, error) {
	keys, err := s.loadKeys(ns.ID)
	if err != nil {
		return nil, err
	}

	if keys == nil {
		keys = transport.NewKeys()
		if err := s.saveKeys(ns.ID, keys); err != nil {
			return nil, err
		}
	}

	ns.Shared = true
	if err := s.core.st.SaveNamespace(ns); err != nil {
		return nil, err
	}

	s.mu.Lock()
	sh := s.startShare(ns.ID, keys)
	s.mu.Unlock()

	s.broadcast(proto.Event{Kind: proto.EventNamespaces})

	return sh, nil
}

// Rotate gives shared namespace id a new address: new keys, a new listener,
// and everyone connected through the old one is sent Bye rotated and cut off.
// Only someone with the new address can connect from now on: this is how access
// is revoked.
func (s *Server) Rotate(id string) (string, error) {
	s.recordMu.Lock()
	defer s.recordMu.Unlock()

	s.mu.Lock()
	old := s.shares[id]
	s.mu.Unlock()

	if old == nil {
		return "", errors.New("the namespace isn't shared")
	}

	keys := transport.NewKeys()
	if err := s.saveKeys(id, keys); err != nil {
		return "", err
	}

	s.mu.Lock()
	sh := s.startShare(id, keys)
	s.mu.Unlock()

	s.cutOff(old, proto.ByeRotated)

	return waitShare(sh)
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

		if sh.t != nil {
			sh.t.StopAccepting()
		}

		s.byeAndDrain(conns, reason)

		if sh.t != nil {
			_ = sh.t.Close()
		}
	}()
}

// closeShares shuts every listener down, for a server that is stopping. Their
// streams were told Bye stopping with the rest.
func (s *Server) closeShares() {
	s.mu.Lock()

	shares := make([]*share, 0, len(s.shares))
	for _, sh := range s.shares {
		shares = append(shares, sh)
	}
	s.mu.Unlock()

	for _, sh := range shares {
		select {
		case <-sh.ready:
			if sh.t != nil {
				_ = sh.t.Close()
			}
		default:
		}
	}
}

// loadKeys reads namespace id's tailcat keys, or nil when it has none.
func (s *Server) loadKeys(id string) (*transport.Keys, error) {
	data, err := s.core.st.Secret(id)
	if err != nil || data == nil {
		return nil, err
	}

	var keys transport.Keys
	if err := json.Unmarshal(data, &keys); err != nil {
		return nil, err
	}

	return &keys, nil
}

func (s *Server) saveKeys(id string, keys *transport.Keys) error {
	data, err := json.Marshal(keys)
	if err != nil {
		return err
	}

	return s.core.st.SaveSecret(id, data)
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
