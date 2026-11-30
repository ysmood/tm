package app

import (
	"errors"
	"testing"

	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/client"
	"github.com/ysmood/tm/pkg/config"
	"github.com/ysmood/tm/pkg/server"
	"github.com/ysmood/tm/pkg/store"
)

// reapNoun pluralizes the reaped-session count for the menu's status line.
func TestReapNoun(t *testing.T) {
	g := got.T(t)
	g.Eq(reapNoun(1), "1 unreachable session")
	g.Eq(reapNoun(3), "3 unreachable sessions")
}

// With nothing to reap, a failed attach reports the relay error so the reopened
// menu explains why the session went away. (The reap-and-remove path is covered
// end to end by TestMenuReapsUnreachableSession.)
func TestAfterAttachErrorWithNothingToReap(t *testing.T) {
	g := got.T(t)
	p := config.Paths{Home: t.TempDir(), Runtime: t.TempDir()}
	g.E(p.EnsureDirs())

	api := inProcess(g, store.New(p))
	g.Eq(afterAttachError(api, errors.New("connection refused")), "session ended: connection refused")
}

// TM_NAMESPACE takes a name or an id prefix; a new name makes the namespace, and
// an ambiguous value is an error naming the candidates.
func TestResolveNamespace(t *testing.T) {
	g := got.T(t)
	p := config.Paths{Home: t.TempDir()}
	g.E(p.EnsureDirs())
	st := store.New(p)
	api := inProcess(g, st)

	g.E(st.SaveNamespace(store.Namespace{ID: "3f2a-1", Name: "work"}))
	g.E(st.SaveNamespace(store.Namespace{ID: "3f2b-1", Name: "play"}))

	id, err := resolveNamespace(api, "")
	g.E(err)
	g.Eq(id, "")

	id, err = resolveNamespace(api, " work ")
	g.E(err)
	g.Eq(id, "3f2a-1")

	id, err = resolveNamespace(api, "3f2b")
	g.E(err)
	g.Eq(id, "3f2b-1")

	id, err = resolveNamespace(api, "*")
	g.E(err)
	g.Eq(id, store.AllNamespaces)

	_, err = resolveNamespace(api, "3f")
	g.Err(err)

	id, err = resolveNamespace(api, "fresh")
	g.E(err)

	ns, err := st.GetNamespace(id)
	g.E(err)
	g.Eq(ns.Name, "fresh")
}

// inProcess runs a server over st in this process and connects a client to it.
func inProcess(g got.G, st *store.Store) *client.Client {
	srv := server.New(server.NewCore(st, ""))
	g.Cleanup(srv.Stop)

	c, err := client.Connect(srv.Dialer())
	g.E(err)
	g.Cleanup(func() { _ = c.Close() })

	return c
}
