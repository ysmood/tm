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
	g.Has(err.Error(), devbox)
}

// Only namespaces that share a name get a suffix: the host they live on, or a
// short id when the hosts clash too.
func TestDisplayNames(t *testing.T) {
	g := got.T(t)

	list := []proto.Namespace{
		{ID: "aaaa1", Name: nsWork},
		{ID: "bbbb1", Name: nsWork, Remote: &proto.Remote{Host: devbox}},
		{ID: "cccc1", Name: "solo"},
		{ID: "dddd1", Name: "ubuntu", Remote: &proto.Remote{Host: "vm"}},
		{ID: "eeee1", Name: "ubuntu", Remote: &proto.Remote{Host: "vm"}},
	}

	names := client.DisplayNames(list, "laptop")
	g.Eq(names["aaaa1"], "work (laptop)")
	g.Eq(names["bbbb1"], "work (devbox)")
	g.Eq(names["cccc1"], "solo")
	g.Eq(names["dddd1"], "ubuntu (dddd)")
	g.Eq(names["eeee1"], "ubuntu (eeee)")
}
