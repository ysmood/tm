package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/ysmood/tm/pkg/client"
	"github.com/ysmood/tm/pkg/proto"
	"github.com/ysmood/tm/pkg/store"
	"github.com/ysmood/tm/pkg/transport"
)

const (
	// remoteDialTimeout bounds one attempt to open a stream through a tunnel.
	remoteDialTimeout = 10 * time.Second
	// remoteTimeout bounds a request forwarded to a remote namespace, so an
	// unreachable one fails the request instead of hanging the menu.
	remoteTimeout = 10 * time.Second
	// remoteCheck is how often a connected remote namespace is checked on.
	remoteCheck = 15 * time.Second
	// remoteIdle is how long a remote namespace's tunnel stays up with nothing
	// using it: no open menu, no attached terminal.
	remoteIdle = 5 * time.Minute
	// maxBackoff caps the wait between attempts to reach a remote namespace, or
	// to bring a shared one's listener up.
	maxBackoff = 30 * time.Second
)

// remote is a namespace that lives on another machine's server, reached through
// one tailcat tunnel kept up for every local client: the local server relays
// their requests and streams, so a menu opens instantly and there is one list to
// read. The remote server sees this server as a caller scoped to the namespace.
type remote struct {
	id string
	// key is who the tunnel's streams say they are from: the namespace's server
	// let this machine in by it.
	key *transport.Identity

	mu  sync.Mutex
	ns  proto.Namespace
	tun *transport.Tunnel
	// state is what Namespace.State says (connecting, offline…), sessions the
	// last session list fetched, and c the rpc client while connected.
	state    string
	sessions []proto.Session
	c        *client.Client
	// drops counts the sessions taken off sessions as they ended here (see
	// drop), so a list fetched across one is known to be stale.
	drops int
	// running is set while the watch loop runs; attaches counts the streams
	// relayed through the tunnel; lastUse is when it was last needed.
	running  bool
	attaches int
	lastUse  time.Time
	// spare is a stream dialed ahead of need, so the next attach or history
	// doesn't wait a round trip for its connection: it is taken by openRemote,
	// which has another dialed, and goes with the tunnel it was dialed through.
	// sparing is set while one is being dialed.
	spare   net.Conn
	sparing bool
	// gone is set once the address stopped working for good — rotated or
	// unshared — so nothing retries it until /connect gives a new one, and
	// once the namespace was dropped (see close).
	gone bool

	closed chan struct{}
}

// remote returns the remote namespace id, starting its tunnel when it isn't up,
// or nil when id is no remote namespace.
func (s *Server) remote(id string) *remote {
	if id == "" || id == proto.AllNamespaces {
		return nil
	}

	s.mu.Lock()
	r := s.remotes[id]
	s.mu.Unlock()

	if r == nil {
		if r = s.register(id); r == nil {
			return nil
		}
	}

	s.use(r)

	return r
}

// register starts following remote namespace id, returning nil when id is no
// remote namespace — or no longer one.
func (s *Server) register(id string) *remote {
	ns, err := s.core.st.GetNamespace(id)
	if err != nil || !ns.IsRemote() {
		return nil
	}

	key := s.remoteKey(id)

	s.mu.Lock()

	r := s.remotes[id]
	if r == nil {
		r = &remote{id: id, key: key, ns: ns, closed: make(chan struct{})}
		s.remotes[id] = r
	}
	s.mu.Unlock()

	// A drop deletes the record before it forgets the remote, so one that
	// forgot before r was registered has deleted it by now.
	if _, err := s.core.st.GetNamespace(id); err != nil {
		s.mu.Lock()
		if s.remotes[id] == r {
			delete(s.remotes, id)
		}
		s.mu.Unlock()

		r.close()

		return nil
	}

	return r
}

// use notes that r is needed now, starting its watch loop when it isn't
// running.
func (s *Server) use(r *remote) {
	r.mu.Lock()
	r.lastUse = time.Now()
	start := !r.running && !r.gone

	if start {
		r.running = true
		if r.state == "" {
			r.state = proto.StateConnecting
		}
	}
	r.mu.Unlock()

	if start {
		go s.watchRemote(r)
	}

	r.dialAhead()
}

// dialAhead has a spare stream dialed, when the namespace is connected and has
// none: the tunnel is up then, so the dial is one round trip and nothing more.
func (r *remote) dialAhead() {
	r.mu.Lock()
	tun := r.tun
	start := r.c != nil && tun != nil && r.spare == nil && !r.sparing && !r.gone

	if start {
		r.sparing = true
	}
	r.mu.Unlock()

	if !start {
		return
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), remoteDialTimeout)
		nc, err := tun.Dial(ctx)

		cancel()

		r.mu.Lock()
		r.sparing = false

		// Only for the tunnel it was dialed through, while that one is still
		// connected: a stream of another's is dead.
		if err == nil && r.tun == tun && r.c != nil && r.spare == nil {
			r.spare, nc = nc, nil
		}
		r.mu.Unlock()

		if nc != nil {
			_ = nc.Close()
		}
	}()
}

// takeSpare returns the stream dialed ahead, or nil when there is none.
func (r *remote) takeSpare() net.Conn {
	r.mu.Lock()
	defer r.mu.Unlock()

	nc := r.spare
	r.spare = nil

	return nc
}

// dropSpare closes the stream dialed ahead, if any: it can't be trusted to
// reach the remote server any more.
func (r *remote) dropSpare() {
	if nc := r.takeSpare(); nc != nil {
		_ = nc.Close()
	}
}

// closeTunnel shuts the tunnel down, and with it the stream dialed ahead
// through it. The caller holds r.mu.
func (r *remote) closeTunnel() {
	if r.spare != nil {
		_ = r.spare.Close()
		r.spare = nil
	}

	if r.tun != nil {
		_ = r.tun.Close()
		r.tun = nil
	}
}

// dialWith opens a stream to the remote server. tailcat's client registers
// with the server only on first use, so after the remote server restarts its
// dials go unanswered: a failed dial pings to register again, and if that fails
// too, the tunnel is rebuilt.
func (r *remote) dialWith(opt transport.Options) (net.Conn, error) {
	try := func() (net.Conn, error) {
		tun, err := r.tunnel(opt)
		if err != nil {
			return nil, err
		}

		ctx, cancel := context.WithTimeout(context.Background(), remoteDialTimeout)
		defer cancel()

		return tun.Dial(ctx)
	}

	nc, err := try()
	if err == nil || errors.Is(err, errRemoteDropped) {
		return nc, err
	}

	tun, err := r.tunnel(opt)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), remoteDialTimeout)
	_, perr := tun.Ping(ctx)

	cancel()

	if perr == nil {
		if nc, err = try(); err == nil {
			return nc, nil
		}
	}

	r.mu.Lock()
	r.closeTunnel()
	r.mu.Unlock()

	return try()
}

// tunnel returns the remote's tunnel, making one when there is none — but not
// for a dropped namespace, whose tunnel nothing would close.
func (r *remote) tunnel(opt transport.Options) (*transport.Tunnel, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	select {
	case <-r.closed:
		return nil, errRemoteDropped
	default:
	}

	if r.tun == nil {
		opt.Identity = r.key
		r.tun = transport.NewTunnel(r.ns.Remote.Addr, opt)
	}

	return r.tun, nil
}

// errRemoteDropped is what reaching a remote namespace that was dropped meanwhile
// fails with.
var errRemoteDropped = errors.New("the namespace was dropped")

// remoteKey is the key this machine proves who it is to remote namespace id
// with, read from the namespace's secret file — or made and saved there. Each
// remote namespace has its own, so the machines sharing them can't tell they
// are one.
func (s *Server) remoteKey(id string) *transport.Identity {
	data, err := s.core.st.Secret(id)
	if err == nil && data != nil {
		var key transport.Identity
		if err = json.Unmarshal(data, &key); err == nil {
			return &key
		}
	}

	if err != nil {
		log.Printf("remote namespace %s: read its key: %v: making a new one", id, err)
	}

	key := transport.NewIdentity()
	s.saveRemoteKey(id, key)

	return key
}

func (s *Server) saveRemoteKey(id string, key *transport.Identity) {
	data, err := json.Marshal(key)
	if err == nil {
		err = s.core.st.SaveSecret(id, data)
	}

	if err != nil {
		log.Printf("remote namespace %s: save its key: %v", id, err)
	}
}

// keyFor is the key to connect to the namespace at addr with: the one used
// before when it is connected already — the namespace may have let it in —
// otherwise a new one.
func (s *Server) keyFor(addr string) *transport.Identity {
	list, err := s.core.st.ListNamespaces()
	if err == nil {
		for _, ns := range list {
			if ns.IsRemote() && ns.Remote.Addr == addr {
				return s.remoteKey(ns.ID)
			}
		}
	}

	return transport.NewIdentity()
}

// watchRemote keeps remote namespace r connected while it is needed: it opens
// an rpc stream through the tunnel, keeps the session list cached from the
// remote server's events, and marks the namespace offline — retrying with
// backoff — when it can't be reached.
func (s *Server) watchRemote(r *remote) {
	defer func() {
		r.mu.Lock()
		r.running = false
		r.mu.Unlock()
	}()

	backoff := time.Second

	for !s.isStopping() {
		c, err := client.Connect(func() (net.Conn, error) { return r.dialWith(s.topt) })
		if notLetIn(err) {
			// Trying again could only take the next machine's turn.
			s.remoteBye(r, proto.ByeNotLetIn)

			return
		}

		if err != nil {
			s.setRemoteState(r, proto.StateOffline)

			if !s.wait(r, backoff) {
				return
			}

			backoff = min(2*backoff, maxBackoff)

			continue
		}

		backoff = time.Second

		r.mu.Lock()
		r.c = c
		r.mu.Unlock()

		r.dialAhead()

		stop := s.followRemote(r, c)

		r.mu.Lock()
		r.c = nil
		r.mu.Unlock()

		// The connection was lost, or is being let go: a stream dialed while
		// it was up may be as dead.
		r.dropSpare()

		_ = c.Close()

		if stop {
			return
		}
	}
}

// followRemote follows a connected remote namespace until the connection is
// lost (false: reconnect) or there is no reason to go on (true): the address
// stopped working, the namespace was dropped, the server is stopping, or
// nothing has needed it for a while.
func (s *Server) followRemote(r *remote, c *client.Client) (stop bool) {
	events := c.Events()

	if s.refreshRemote(r, c) != nil {
		return false
	}

	tick := time.NewTicker(remoteCheck)
	defer tick.Stop()

	for {
		select {
		case ev := <-events:
			if ev.Kind == proto.EventBye {
				return s.remoteBye(r, ev.Reason)
			}

			if s.refreshRemote(r, c) != nil {
				return false
			}
		case <-tick.C:
			if s.idle(r) {
				s.setRemoteState(r, "")

				r.mu.Lock()
				r.closeTunnel()
				r.mu.Unlock()

				return true
			}

			if s.refreshRemote(r, c) != nil {
				return false
			}
		case <-r.closed:
			return true
		case <-s.stopped:
			return true
		}
	}
}

// notLetIn reports whether err is a shared namespace's server refusing this
// machine, as one it hasn't let in.
func notLetIn(err error) bool {
	var bye *proto.ByeError

	return errors.As(err, &bye) && bye.Reason == proto.ByeNotLetIn
}

// remoteBye handles the remote server closing the stream on purpose. A rotated
// or unshared address will never work again, nor will one that didn't let this
// machine in; a stopped server may come back.
func (s *Server) remoteBye(r *remote, reason string) (stop bool) {
	if reason == proto.ByeStopping {
		s.setRemoteState(r, proto.StateOffline+": its server stopped")

		return false
	}

	r.mu.Lock()
	r.gone = true
	r.mu.Unlock()

	s.setRemoteState(r, proto.StateOffline+": "+reason)

	return true
}

// idle reports whether nothing has needed r for remoteIdle: no menu open, no
// terminal attached through it, no request.
func (s *Server) idle(r *remote) bool {
	s.mu.Lock()
	subs := len(s.subs)
	s.mu.Unlock()

	r.mu.Lock()
	defer r.mu.Unlock()

	return subs == 0 && r.attaches == 0 && time.Since(r.lastUse) > remoteIdle
}

// wait sleeps for d, reporting false if r was dropped or the server is
// stopping meanwhile.
func (s *Server) wait(r *remote, d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-r.closed:
		return false
	case <-s.stopped:
		return false
	}
}

// refreshRemote refetches the remote namespace's sessions — and its name and
// host, which can change there — and tells local subscribers.
func (s *Server) refreshRemote(r *remote, c *client.Client) error {
	err := r.fetchSessions(func() ([]proto.Session, error) {
		return timed(func() ([]proto.Session, error) { return c.Sessions(r.id) })
	})
	if err != nil {
		log.Printf("remote namespace %s: list sessions: %v", r.id, err)
		s.setRemoteState(r, proto.StateOffline)

		return err
	}

	list, err := timed(c.Namespaces)
	if err == nil && len(list) == 1 && list[0].ID == r.id {
		s.syncRemote(r, list[0].Name, c.Host())
	}

	s.setRemoteState(r, "")
	s.broadcast(proto.Event{Kind: proto.EventSessions, NS: r.id})

	return nil
}

// fetchSessions keeps the session list fetch returns as r's, fetching again
// when a session was dropped while it was on its way: a list the remote server
// made before the session ended would put it back.
func (r *remote) fetchSessions(fetch func() ([]proto.Session, error)) error {
	for {
		r.mu.Lock()
		drops := r.drops
		r.mu.Unlock()

		sessions, err := fetch()
		if err != nil {
			return err
		}

		r.mu.Lock()

		fresh := r.drops == drops
		if fresh {
			r.sessions = sessions
		}
		r.mu.Unlock()

		if fresh {
			return nil
		}
	}
}

// drop takes session id, which ended, off r's list.
func (r *remote) drop(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.sessions = slices.DeleteFunc(slices.Clone(r.sessions), func(sess proto.Session) bool { return sess.ID == id })
	r.drops++
}

// dropRemoteSession takes session id, which ended, off r's list at once and
// tells subscribers. The list is otherwise refreshed only once the remote
// server's event about it has come back through the tunnel, by when the menu
// has long reopened on the old one.
func (s *Server) dropRemoteSession(r *remote, id string) {
	r.drop(id)
	s.broadcast(proto.Event{Kind: proto.EventSessions, NS: r.id})
}

// remoteSessions is the sessions of every connected remote namespace, for the
// "*" view. It brings up those that aren't connected: their sessions join the
// view as each connects, which an event says. One that is offline adds none.
func (s *Server) remoteSessions() []proto.Session {
	list, err := s.core.st.ListNamespaces()
	if err != nil {
		return nil
	}

	var out []proto.Session

	for _, ns := range list {
		if !ns.IsRemote() {
			continue
		}

		r := s.remote(ns.ID)
		if r == nil {
			continue
		}

		r.mu.Lock()
		if r.state == "" {
			out = append(out, r.sessions...)
		}
		r.mu.Unlock()
	}

	return out
}

// syncRemote records a remote namespace's name and host, as its server now
// reports them — unless it was dropped meanwhile, which saving would undo.
func (s *Server) syncRemote(r *remote, name, host string) {
	// A drop forgets r holding recordMu: either it is still known here, or
	// its record is gone and must stay gone.
	s.recordMu.Lock()
	defer s.recordMu.Unlock()

	s.mu.Lock()
	known := s.remotes[r.id] == r
	s.mu.Unlock()

	if !known {
		return
	}

	r.mu.Lock()
	changed := r.ns.Name != name || (host != "" && r.ns.Remote.Host != host)

	if changed {
		r.ns.Name = name

		if host != "" {
			r.ns.Remote.Host = host
		}
	}

	ns := r.ns
	r.mu.Unlock()

	if !changed {
		return
	}

	if err := s.core.st.SaveNamespace(ns); err != nil {
		log.Printf("save remote namespace %s: %v", ns.ID, err)
	}

	s.broadcast(proto.Event{Kind: proto.EventNamespaces})
}

// setRemoteState records r's state, telling subscribers — and the log — when
// it changed.
func (s *Server) setRemoteState(r *remote, state string) {
	r.mu.Lock()
	changed := r.state != state
	r.state = state
	r.mu.Unlock()

	if changed {
		log.Printf("remote namespace %s: %s", r.id, cmp.Or(state, "connected"))
		s.broadcast(proto.Event{Kind: proto.EventNamespaces})
	}
}

// remoteState is what Namespace.State says of remote namespace id.
func (s *Server) remoteState(id string) string {
	s.mu.Lock()
	r := s.remotes[id]
	s.mu.Unlock()

	if r == nil {
		return ""
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	return r.state
}

// remoteCount is how many sessions remote namespace id has, when it is
// connected; 0 when it isn't, which it is not brought up to tell.
func (s *Server) remoteCount(id string) int {
	s.mu.Lock()
	r := s.remotes[id]
	s.mu.Unlock()

	if r == nil {
		return 0
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.c == nil {
		return 0
	}

	return len(r.sessions)
}

// timed runs a request forwarded to a remote namespace, giving up after
// remoteTimeout.
func timed[T any](fn func() (T, error)) (T, error) {
	type result struct {
		v   T
		err error
	}

	done := make(chan result, 1)

	go func() {
		v, err := fn()
		done <- result{v, err}
	}()

	select {
	case res := <-done:
		return res.v, res.err
	case <-time.After(remoteTimeout):
		var zero T

		return zero, errors.New("the namespace's server did not answer")
	}
}

// client returns r's rpc client, or an error naming why there is none.
func (r *remote) client() (*client.Client, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.c == nil {
		if r.state == "" || r.state == proto.StateConnecting {
			return nil, errors.New("namespace " + r.ns.Name + " is connecting")
		}

		return nil, errors.New("namespace " + r.ns.Name + " is " + r.state)
	}

	return r.c, nil
}

// close stops r's watch loop and tunnel for good, for a namespace being
// dropped.
func (r *remote) close() {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.gone = true

	select {
	case <-r.closed:
	default:
		close(r.closed)
	}

	r.closeTunnel()
}

// Connect adds the namespace shared at addr, as a remote namespace: it reaches
// the namespace's server, learns the namespace's id, name and host, and
// remembers the address (0600, like every file holding one).
func (s *Server) Connect(addr string) (proto.Namespace, error) {
	addr, err := transport.CleanAddr(addr)
	if err != nil {
		return proto.Namespace{}, err
	}

	// Checked before dialing, which would let this machine into its own
	// namespace — and spend the turn of the machine the address is for.
	if s.shareAddr(addr) {
		return proto.Namespace{}, errLocalNamespace
	}

	key := s.keyFor(addr)
	probe := &remote{key: key, ns: proto.Namespace{Remote: &proto.Remote{Addr: addr}}, closed: make(chan struct{})}

	c, err := client.Connect(func() (net.Conn, error) { return probe.dialWith(s.topt) })
	if notLetIn(err) {
		probe.close()

		return proto.Namespace{}, errors.New("the namespace's machine didn't let this one in: " +
			"open /share-namespace there to show its address, then connect within 3 minutes")
	}

	if err != nil {
		probe.close()

		return proto.Namespace{}, errors.New("can't reach the namespace: " + err.Error())
	}

	list, err := timed(c.Namespaces)
	host := c.Host()

	_ = c.Close()

	probe.close()

	if err != nil {
		return proto.Namespace{}, err
	}

	if len(list) != 1 {
		return proto.Namespace{}, errors.New("the address names no single namespace")
	}

	return s.addRemote(list[0], addr, host, key)
}

// addRemote records the remote namespace ns, reached at addr on host with key.
func (s *Server) addRemote(ns proto.Namespace, addr, host string, key *transport.Identity) (proto.Namespace, error) {
	s.recordMu.Lock()
	defer s.recordMu.Unlock()

	if old, err := s.core.st.GetNamespace(ns.ID); err == nil && !old.IsRemote() {
		return proto.Namespace{}, errLocalNamespace
	}

	rec := store.Namespace{
		ID: ns.ID, Name: ns.Name, CreatedAt: time.Now(),
		Remote: &proto.Remote{Addr: addr, Host: host},
	}

	if err := s.core.st.SaveNamespace(rec); err != nil {
		return proto.Namespace{}, err
	}

	s.saveRemoteKey(ns.ID, key)

	// A namespace connected again — say, with a rotated address — starts over.
	s.forgetRemote(ns.ID)
	s.remote(ns.ID)
	s.broadcast(proto.Event{Kind: proto.EventNamespaces})

	return rec, nil
}

// errLocalNamespace is an address /connect was given of a namespace of this
// machine.
var errLocalNamespace = errors.New("this is a local namespace")

// forgetRemote stops following remote namespace id.
func (s *Server) forgetRemote(id string) {
	s.mu.Lock()
	r := s.remotes[id]
	delete(s.remotes, id)
	s.mu.Unlock()

	if r != nil {
		r.close()
	}
}

// closeRemotes stops following every remote namespace, for a server that is
// stopping.
func (s *Server) closeRemotes() {
	s.mu.Lock()

	remotes := make([]*remote, 0, len(s.remotes))
	for _, r := range s.remotes {
		remotes = append(remotes, r)
	}
	s.mu.Unlock()

	for _, r := range remotes {
		r.close()
	}
}
