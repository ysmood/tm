package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/config"
)

// Each home gets its own server socket, even when homes share a runtime
// directory, and the name doesn't change once the home is created or when it is
// reached through a symlink.
func TestServerSockPerHome(t *testing.T) {
	g := got.T(t)
	root := t.TempDir()
	rt := t.TempDir()

	a := config.Paths{Home: filepath.Join(root, "a"), Runtime: rt}
	b := config.Paths{Home: filepath.Join(root, "b"), Runtime: rt}
	g.Neq(a.ServerSock(), b.ServerSock())
	g.Eq(filepath.Dir(a.ServerSock()), rt)

	before := a.ServerSock()
	g.E(os.MkdirAll(a.Home, 0o700))
	g.Eq(a.ServerSock(), before)

	link := filepath.Join(root, "link")
	g.E(os.Symlink(a.Home, link))
	g.Eq(config.Paths{Home: link, Runtime: rt}.ServerSock(), before)
}
