package client_test

import (
	"testing"

	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/client"
	"github.com/ysmood/tm/pkg/proto"
)

const (
	nsWork = "work"
	devbox = "devbox"
)

func TestResolveNamespace(t *testing.T) {
	g := got.T(t)

	list := []proto.Namespace{
		{ID: "3f2a0000", Name: nsWork},
		{ID: "3f2b0000", Name: "play"},
		{ID: "9c000000", Name: nsWork, Remote: &proto.Remote{Host: devbox}},
	}

	ns, found, err := client.ResolveNamespace(list, "play")
	g.E(err)
	g.True(found)
	g.Eq(ns.ID, "3f2b0000")

	ns, found, err = client.ResolveNamespace(list, "9c")
	g.E(err)
	g.True(found)
	g.Eq(ns.ID, "9c000000")

	_, found, err = client.ResolveNamespace(list, "nope")
	g.E(err)
	g.False(found)

	// An ambiguous value is an error naming the candidates.
	_, _, err = client.ResolveNamespace(list, "3f")
	g.Err(err)
	g.Has(err.Error(), nsWork)
	g.Has(err.Error(), "play")

	_, _, err = client.ResolveNamespace(list, nsWork)
	g.Err(err)
	g.Has(err.Error(), "work (3f2a), work (9c00)")
}

// Only namespaces that share a name get a suffix: the start of their id, long
// enough to tell them apart, wherever they live.
func TestDisplayNames(t *testing.T) {
	g := got.T(t)

	list := []proto.Namespace{
		{ID: "aaaa1", Name: nsWork},
		{ID: "bbbb1", Name: nsWork, Remote: &proto.Remote{Host: devbox}},
		{ID: "cccc1", Name: "solo"},
		{ID: "dddd1", Name: "ubuntu", Remote: &proto.Remote{Host: "vm"}},
		{ID: "dddd2", Name: "ubuntu", Remote: &proto.Remote{Host: "vm"}},
	}

	names := client.DisplayNames(list)
	g.Eq(names["aaaa1"], "work (aaaa)")
	g.Eq(names["bbbb1"], "work (bbbb)")
	g.Eq(names["cccc1"], "solo")
	g.Eq(names["dddd1"], "ubuntu (dddd1)")
	g.Eq(names["dddd2"], "ubuntu (dddd2)")
}

// Sessions that share a name within a namespace get the start of their id; the
// same name in another namespace is no clash, the namespace tells them apart.
func TestSessionNames(t *testing.T) {
	g := got.T(t)

	list := []proto.Session{
		{ID: "3f2a0000-1111", Namespace: "a", Name: "tm"},
		{ID: "3f2a0000-2222", Namespace: "a", Name: "tm"},
		{ID: "9c1e0000", Namespace: "a", Name: "solo"},
		{ID: "77770000", Namespace: "b", Name: "tm"},
		{ID: "s1", Namespace: "b", Name: "x"},
		{ID: "s12345", Namespace: "b", Name: "x"},
	}

	names := client.SessionNames(list)
	g.Eq(names["3f2a0000-1111"], "tm (3f2a0000-1)")
	g.Eq(names["3f2a0000-2222"], "tm (3f2a0000-2)")
	g.Eq(names["9c1e0000"], "solo")
	g.Eq(names["77770000"], "tm")
	g.Eq(names["s1"], "x (s1)")
	g.Eq(names["s12345"], "x (s123)")
}
