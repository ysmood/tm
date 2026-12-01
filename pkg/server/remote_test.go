//go:build unix

package server

import (
	"strings"
	"testing"
	"time"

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

	b.eventually("the rename is followed", func() bool {
		ns, _ := b.namespace(work.ID)

		return ns.Name == "job"
	})

	// The "*" view stays local.
	all, err := b.c.Sessions(proto.AllNamespaces)
	b.E(err)
	b.Len(all, 0)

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
