//go:build unix

package server

import (
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/proto"
	"github.com/ysmood/tm/pkg/store"
)

// eventually polls check until it holds, failing the test after a while.
func (e *shareEnv) eventually(desc string, check func() bool) {
	e.Helper()

	deadline := time.Now().Add(30 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			e.Logf("never: %s", desc)
			e.FailNow()
		}

		time.Sleep(50 * time.Millisecond)
	}
}

// second is another machine for the test: its own home and server, using the
// same relay as e.
func (e *shareEnv) second(t *testing.T) *shareEnv {
	rt := t.TempDir()
	st := store.New(storePaths(t, rt))
	e.E(st.Paths().EnsureDirs())

	_, err := st.EnsureDefaultNamespace()
	e.E(err)

	b := &shareEnv{G: e.G, st: st, topt: e.topt}
	b.restart()

	return b
}

func (e *shareEnv) namespace(id string) (proto.Namespace, bool) {
	list, err := e.c.Namespaces()
	e.E(err)

	for _, ns := range list {
		if ns.ID == id {
			return ns, true
		}
	}

	return proto.Namespace{}, false
}

// A namespace shared on one machine and connected on another works there like
// one of its own: listed with its host, its sessions kept current from the
// sharing server's events, its renames followed — until the address is
// rotated, which leaves it offline.
func TestRemoteNamespace(t *testing.T) {
	a := setupShare(t)
	b := a.second(t)

	work := a.work()

	addr, err := a.c.ShareNamespace(work.ID)
	a.E(err)

	// Connecting to your own namespace is refused.
	_, err = a.c.Connect(addr)
	a.Has(err.Error(), "local namespace")

	far, err := b.c.Connect(" " + addr[:30] + "\n" + addr[30:]) // as pasted from a wrapped terminal
	b.E(err)
	b.Eq(far.ID, work.ID)
	b.Eq(far.Name, "work")
	b.Eq(far.Remote.Host, store.HostName())

	ns, ok := b.namespace(work.ID)
	b.True(ok)
	b.True(ns.IsRemote())

	// b took the turn the address gave: another machine is refused, until the
	// address is shown again.
	c := a.second(t)

	_, err = c.c.Connect(addr)
	c.Has(err.Error(), "didn't let this one in")

	_, err = a.c.ShareNamespace(work.ID)
	a.E(err)

	_, err = c.c.Connect(addr)
	c.E(err)

	_, err = b.c.ShareNamespace(work.ID)
	b.Has(err.Error(), "only a namespace of this machine")

	// A change there reaches here: a session appears, the namespace is renamed.
	events := b.c.Events()
	_, _ = b.c.Namespaces()

	a.E(a.st.SaveSession(store.Session{ID: "w1", Name: "w1", Namespace: work.ID}))
	a.E(a.c.RenameNamespace(work.ID, "job"))

	select {
	case <-events:
	case <-time.After(30 * time.Second):
		b.Fail()
	}

	b.eventually("the remote session is listed", func() bool {
		list, err := b.c.Sessions(work.ID)

		return err == nil && len(list) == 1 && list[0].ID == "w1"
	})

	// The namespace says how many it has, while connected.
	ns, _ = b.namespace(work.ID)
	b.Eq(ns.Sessions, 1)

	b.eventually("the rename is followed", func() bool {
		ns, _ := b.namespace(work.ID)

		return ns.Name == "job"
	})

	// The "*" view has it too, beside this machine's sessions.
	def, err := b.st.EnsureDefaultNamespace()
	b.E(err)
	b.E(b.st.SaveSession(store.Session{ID: "b1", Name: "b1", Namespace: def.ID}))

	all, err := b.c.Sessions(proto.AllNamespaces)
	b.E(err)

	ids := make([]string, 0, len(all))
	for _, sess := range all {
		ids = append(ids, sess.ID)
	}

	b.Eq(ids, []string{"b1", "w1"})

	got, err := b.c.Session(work.ID, "w1")
	b.E(err)
	b.Eq(got.Name, "w1")

	_, err = a.c.RotateNamespace(work.ID)
	a.E(err)

	b.eventually("the rotated namespace goes offline", func() bool {
		ns, _ := b.namespace(work.ID)

		return strings.Contains(ns.State, proto.ByeRotated)
	})

	b.E(b.c.DropNamespace(work.ID))

	_, ok = b.namespace(work.ID)
	b.False(ok)
}

// A session that ends while the remote namespace's list is being fetched stays
// off it: the list, made before it ended, is fetched again.
func TestRemoteListKeepsEndedSession(t *testing.T) {
	g := got.T(t)

	r := &remote{sessions: []proto.Session{{ID: "a"}, {ID: "b"}}}

	fetches := 0

	g.E(r.fetchSessions(func() ([]proto.Session, error) {
		fetches++
		if fetches == 1 {
			r.drop("a")

			return []proto.Session{{ID: "a"}, {ID: "b"}}, nil
		}

		return []proto.Session{{ID: "b"}}, nil
	}))

	g.Eq(fetches, 2)
	g.Eq(r.sessions, []proto.Session{{ID: "b"}})
}

// A dropped remote namespace stays dropped: what was following it then — a
// terminal letting go of one of its sessions, a refresh on its way, a lookup —
// neither starts it again, opens it a tunnel nothing would close, nor saves it
// back.
func TestDroppedRemoteStaysDropped(t *testing.T) {
	ts := setupServer(t)
	srv := ts.srv

	ns := store.Namespace{ID: "far", Name: "far", CreatedAt: time.Now(), Remote: &proto.Remote{Addr: "x"}}
	ts.E(srv.core.st.SaveNamespace(ns))

	r := &remote{id: ns.ID, ns: ns, closed: make(chan struct{})}

	srv.mu.Lock()
	srv.remotes[ns.ID] = r
	srv.mu.Unlock()

	ts.E(ts.c.DropNamespace(ns.ID))

	srv.use(r)

	r.mu.Lock()
	running := r.running
	r.mu.Unlock()
	ts.False(running)

	_, err := r.dialWith(srv.topt)
	ts.Is(err, errRemoteDropped)

	srv.syncRemote(r, "renamed", "elsewhere")

	_, err = srv.core.st.GetNamespace(ns.ID)
	ts.Err(err)

	ts.True(srv.remote(ns.ID) == nil)
}

// connected returns a server sharing a namespace with one session in it, whose
// history is text, and a second server connected to the namespace.
func connected(t *testing.T, text string) (a, b *shareEnv, ns string) {
	a = setupShare(t)
	b = a.second(t)

	work := a.work()

	addr, err := a.c.ShareNamespace(work.ID)
	a.E(err)

	a.E(a.st.SaveSession(store.Session{ID: "w1", Name: "w1", Namespace: work.ID}))
	a.E(os.WriteFile(a.st.Paths().LogFile("w1"), []byte(text), 0o600))

	_, err = b.c.Connect(addr)
	b.E(err)

	return a, b, work.ID
}

// spare waits for remote namespace ns to have a stream dialed ahead that
// isn't old, and returns it.
func (e *shareEnv) spare(ns string, old net.Conn) net.Conn {
	e.Helper()

	var nc net.Conn

	e.eventually("a stream is dialed ahead", func() bool {
		_, _ = e.c.Sessions(ns) // using the namespace is what has one dialed

		e.srv.mu.Lock()
		r := e.srv.remotes[ns]
		e.srv.mu.Unlock()

		if r == nil {
			return false
		}

		r.mu.Lock()
		nc = r.spare
		r.mu.Unlock()

		return nc != nil && nc != old
	})

	return nc
}

func (e *shareEnv) history(ns, id string) string {
	e.Helper()

	hist, err := e.c.History(ns, id)
	e.E(err)

	defer func() { _ = hist.Close() }()

	all, err := io.ReadAll(hist)
	e.E(err)

	return string(all)
}

// A stream to a remote namespace opens on a connection dialed ahead of it, and
// has the next one dialed; one that died while it waited costs only a retry.
func TestRemoteStreamUsesSpare(t *testing.T) {
	_, b, ns := connected(t, "what the session printed\n")

	first := b.spare(ns, nil)
	b.Eq(b.history(ns, "w1"), "what the session printed\n")

	second := b.spare(ns, first)

	// The second dies before it is used: the stream is opened all the same.
	b.E(second.Close())
	b.Eq(b.history(ns, "w1"), "what the session printed\n")

	b.spare(ns, second)

	// A refusal is the remote server's answer, not a dead connection.
	_, err := b.c.History(ns, "nope")
	b.Err(err)
}
