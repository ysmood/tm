//go:build unix

package server

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/client"
	"github.com/ysmood/tm/pkg/proto"
	"github.com/ysmood/tm/pkg/store"
	"github.com/ysmood/tm/pkg/transport"
	"github.com/ysmood/tm/pkg/transport/transporttest"
)

// shareEnv is a server in this process that can share namespaces through a
// local relay, and a local client of it.
type shareEnv struct {
	got.G

	st   *store.Store
	srv  *Server
	topt transport.Options
	c    *client.Client
}

func setupShare(t *testing.T) *shareEnv {
	g := got.T(t)
	g.PanicAfter(2 * time.Minute)

	rt, err := os.MkdirTemp("/tmp", "tmshr")
	g.E(err)
	g.Cleanup(func() { _ = os.RemoveAll(rt) })

	st := store.New(storePaths(t, rt))
	g.E(st.Paths().EnsureDirs())

	_, err = st.EnsureDefaultNamespace()
	g.E(err)

	e := &shareEnv{G: g, st: st, topt: transport.Options{DERPMapURL: transporttest.Relay(t)}}
	e.restart()

	return e
}

// restart runs a fresh server over the same home, as after `tm server --stop`
// and the next tm.
func (e *shareEnv) restart() {
	if e.srv != nil {
		e.srv.Stop()
	}

	e.srv = New(NewCore(e.st, ""))
	e.srv.topt = e.topt
	e.srv.startShares()
	e.Cleanup(e.srv.Stop)

	c, err := client.Connect(e.srv.Dialer())
	e.E(err)
	e.Cleanup(func() { _ = c.Close() })
	e.c = c
}

// remote connects to a shared namespace at addr, as another machine would.
func (e *shareEnv) remote(addr string) (*client.Client, error) {
	tun := transport.NewTunnel(addr, e.topt)
	e.Cleanup(func() { _ = tun.Close() })

	return client.Connect(func() (net.Conn, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		return tun.Dial(ctx)
	})
}

func (e *shareEnv) work() proto.Namespace {
	ns, err := e.c.CreateNamespace("work")
	e.E(err)

	return ns
}

// A shared namespace's caller sees and acts on that namespace only, and can't
// manage its sharing or act on the machine as a whole.
func TestSharedNamespaceScope(t *testing.T) {
	e := setupShare(t)
	work := e.work()

	e.E(e.st.SaveSession(store.Session{ID: "w1", Name: "w1", Namespace: work.ID}))
	e.E(e.st.SaveSession(store.Session{ID: "d1", Name: "d1", Namespace: "elsewhere"}))

	addr, err := e.c.ShareNamespace(work.ID)
	e.E(err)

	again, err := e.c.ShareNamespace(work.ID) // sharing again just shows the address
	e.E(err)
	e.Eq(again, addr)

	info, err := os.Stat(e.st.Paths().TailcatFile(work.ID))
	e.E(err)
	e.Eq(info.Mode().Perm(), os.FileMode(0o600))

	r, err := e.remote(addr)
	e.E(err)
	e.Cleanup(func() { _ = r.Close() })

	list, err := r.Namespaces()
	e.E(err)
	e.Len(list, 1)
	e.Eq(list[0].ID, work.ID)
	e.Eq(r.Host(), store.HostName())

	sessions, err := r.Sessions(proto.AllNamespaces)
	e.E(err)
	e.Len(sessions, 1)
	e.Eq(sessions[0].ID, "w1")

	_, err = r.Session("", "d1")
	e.Err(err)

	e.E(r.RenameNamespace(work.ID, "job"))

	_, err = r.CreateNamespace("mine")
	e.Has(err.Error(), "not allowed")
	e.Has(r.DropNamespace(work.ID).Error(), "not allowed")
	e.Has(r.UnshareNamespace(work.ID).Error(), "not allowed")
	e.Has(r.StopServer().Error(), "not allowed")

	_, err = r.Attach("", "d1", proto.Attach{})
	e.Err(err)
}

// A shared namespace keeps its address across server restarts: its keys are
// saved, and the new server brings its listener back up with them.
func TestSharedAddressSurvivesRestart(t *testing.T) {
	e := setupShare(t)
	work := e.work()

	addr, err := e.c.ShareNamespace(work.ID)
	e.E(err)

	e.restart()

	again, err := e.c.ShareNamespace(work.ID)
	e.E(err)
	e.Eq(again, addr)

	r, err := e.remote(addr)
	e.E(err)
	e.E(r.Close())
}

// waitBye waits for the Bye among events, skipping the change events that may
// come first — the namespace's own, as it stops being shared.
func waitBye(g got.G, events <-chan proto.Event) proto.Event {
	g.Helper()

	timeout := time.After(10 * time.Second)

	for {
		select {
		case ev := <-events:
			if ev.Kind == proto.EventBye {
				return ev
			}
		case <-timeout:
			g.Fatal("no Bye")
		}
	}
}

// Rotating gives a new address and cuts off everyone connected with the old
// one: they are told why.
func TestRotateCutsOffClients(t *testing.T) {
	e := setupShare(t)
	work := e.work()

	addr, err := e.c.ShareNamespace(work.ID)
	e.E(err)

	r, err := e.remote(addr)
	e.E(err)
	e.Cleanup(func() { _ = r.Close() })

	events := r.Events()
	_, err = r.Namespaces()
	e.E(err)

	rotated, err := e.c.RotateNamespace(work.ID)
	e.E(err)
	e.Neq(rotated, addr)

	e.Eq(waitBye(e.G, events).Reason, proto.ByeRotated)

	nr, err := e.remote(rotated)
	e.E(err)
	e.E(nr.Close())
}

// Unsharing cuts everyone off and forgets the keys, so sharing again makes a
// new address.
func TestUnshare(t *testing.T) {
	e := setupShare(t)
	work := e.work()

	addr, err := e.c.ShareNamespace(work.ID)
	e.E(err)

	r, err := e.remote(addr)
	e.E(err)
	e.Cleanup(func() { _ = r.Close() })

	events := r.Events()
	_, err = r.Namespaces()
	e.E(err)

	e.E(e.c.UnshareNamespace(work.ID))

	e.Eq(waitBye(e.G, events).Reason, proto.ByeUnshared)

	_, err = r.Namespaces()

	var bye *proto.ByeError
	e.True(errors.As(err, &bye))

	ns, err := e.st.GetNamespace(work.ID)
	e.E(err)
	e.False(ns.Shared)

	_, err = os.Stat(e.st.Paths().TailcatFile(work.ID))
	e.True(os.IsNotExist(err))

	fresh, err := e.c.ShareNamespace(work.ID)
	e.E(err)
	e.Neq(fresh, addr)
}

// stateOf is the state e's server reports for namespace id.
func (e *shareEnv) stateOf(id string) string {
	list, err := e.c.Namespaces()
	e.E(err)

	for _, ns := range list {
		if ns.ID == id {
			return ns.State
		}
	}

	return "missing"
}

// visitAs connects to the namespace shared at addr as the machine with key id,
// then hangs up — tunnel and all, so the key can be used again — returning
// what connecting did.
func (e *shareEnv) visitAs(addr string, id *transport.Identity) error {
	opt := e.topt
	opt.Identity = id

	tun := transport.NewTunnel(addr, opt)
	defer func() { _ = tun.Close() }()

	c, err := client.Connect(func() (net.Conn, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		return tun.Dial(ctx)
	})
	if err != nil {
		return err
	}

	return c.Close()
}

// notLetIn checks that err is the refusal of a machine not let in.
func (e *shareEnv) notLetIn(err error) {
	e.Helper()

	var bye *proto.ByeError
	if !errors.As(err, &bye) || bye.Reason != proto.ByeNotLetIn {
		e.Logf("want a refusal, got: %v", err)
		e.FailNow()
	}
}

// Showing the address lets in the first machine to connect, for good; any other
// is refused until the address is shown again. Who was let in survives a
// restart, and rotating the address forgets them all.
func TestLetInWindow(t *testing.T) {
	e := setupShare(t)
	work := e.work()

	one, two, three := transport.NewIdentity(), transport.NewIdentity(), transport.NewIdentity()

	addr, err := e.c.ShareNamespace(work.ID)
	e.E(err)
	e.Eq(e.stateOf(work.ID), proto.StateLettingIn)

	e.E(e.visitAs(addr, one))
	e.Eq(e.stateOf(work.ID), "") // the window closed behind it

	e.notLetIn(e.visitAs(addr, two))
	e.E(e.visitAs(addr, one)) // known now, with no window open

	_, err = e.c.ShareNamespace(work.ID) // shown again: one more machine
	e.E(err)
	e.E(e.visitAs(addr, two))

	e.restart()

	e.E(e.visitAs(addr, one))
	e.E(e.visitAs(addr, two))
	e.notLetIn(e.visitAs(addr, three))

	rotated, err := e.c.RotateNamespace(work.ID)
	e.E(err)

	e.E(e.visitAs(rotated, three))
	e.notLetIn(e.visitAs(rotated, one))
}

// The window closes by itself, after which a machine never seen is refused.
func TestLetInWindowCloses(t *testing.T) {
	e := setupShare(t)
	e.srv.window = 200 * time.Millisecond
	work := e.work()

	events := e.c.Events()

	addr, err := e.c.ShareNamespace(work.ID)
	e.E(err)
	e.Eq(e.stateOf(work.ID), proto.StateLettingIn)

	for e.stateOf(work.ID) == proto.StateLettingIn {
		<-events // the server says when the window closed
	}

	_, err = e.remote(addr)
	e.notLetIn(err)
}

// unreachableRelay points e's servers and machines at a relay list that can't
// be fetched, as before the network is up, until reach is called: from then on
// it serves the real one. Its URL is new, so no copy of the list cached from
// before stands in for it.
func (e *shareEnv) unreachableRelay() (reach func()) {
	var reachable atomic.Bool

	upstream := e.topt.DERPMapURL
	list := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !reachable.Load() {
			http.Error(w, "offline", http.StatusServiceUnavailable)

			return
		}

		res, err := http.Get(upstream) //nolint:noctx // a local test server
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)

			return
		}

		defer func() { _ = res.Body.Close() }()

		_, _ = io.Copy(w, res.Body)
	}))
	e.Cleanup(list.Close)

	e.topt.DERPMapURL = list.URL

	return func() { reachable.Store(true) }
}

// A namespace left shared whose listener can't come up when the server starts
// — the relay out of reach, as at boot before the network is — says so, and
// comes up by itself, at its address, once the relay can be reached.
func TestShareRetries(t *testing.T) {
	e := setupShare(t)
	work := e.work()
	one := transport.NewIdentity()

	addr, err := e.c.ShareNamespace(work.ID)
	e.E(err)
	e.E(e.visitAs(addr, one))

	reach := e.unreachableRelay()
	e.restart()

	events := e.c.Events()

	for !strings.HasPrefix(e.stateOf(work.ID), "error: ") {
		<-events
	}

	reach()

	for e.stateOf(work.ID) != "" {
		<-events
	}

	e.E(e.visitAs(addr, one))
}
