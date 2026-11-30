//go:build !windows

package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/config"
)

// The runtime directory must be a real directory, private to the user: anything
// else could let another user plant the socket tm dials.
func TestCheckRuntime(t *testing.T) {
	g := got.T(t)
	root := t.TempDir()

	fresh := config.Paths{Home: root, Runtime: filepath.Join(root, "fresh")}
	g.E(fresh.CheckRuntime()) // created 0700

	info, err := os.Stat(fresh.Runtime)
	g.E(err)
	g.Eq(info.Mode().Perm(), os.FileMode(0o700))

	open := filepath.Join(root, "open")
	g.E(os.Mkdir(open, 0o700))
	g.E(os.Chmod(open, 0o755))
	g.Err(config.Paths{Home: root, Runtime: open}.CheckRuntime())

	link := filepath.Join(root, "link")
	g.E(os.Symlink(fresh.Runtime, link))
	g.Err(config.Paths{Home: root, Runtime: link}.CheckRuntime())

	file := filepath.Join(root, "file")
	g.E(os.WriteFile(file, nil, 0o600))
	g.Err(config.Paths{Home: root, Runtime: file}.CheckRuntime())
}
