package dirs_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/dirs"
	"github.com/ysmood/tm/pkg/proto"
)

// A directory's subdirectories are listed apart from everything else in it,
// and a link to a directory is one.
func TestList(t *testing.T) {
	g := got.T(t)
	root := t.TempDir()

	g.E(os.Mkdir(filepath.Join(root, "sub"), 0o755))
	g.E(os.WriteFile(filepath.Join(root, "file"), nil, 0o644))
	g.E(os.Symlink("sub", filepath.Join(root, "to-dir")))
	g.E(os.Symlink("file", filepath.Join(root, "to-file")))
	g.E(os.Symlink("nowhere", filepath.Join(root, "broken")))

	l, err := dirs.List(root)
	g.E(err)
	g.Eq(l, proto.DirList{Path: root, Dirs: []string{"sub", "to-dir"}, Files: []string{"broken", "file", "to-file"}})

	_, err = dirs.List(filepath.Join(root, "missing"))
	g.Err(err)

	_, err = dirs.List(filepath.Join(root, "file"))
	g.Err(err)
}

// A directory too large to send whole is cut short and says so; the machine
// that asks about its own gets all of it.
func TestListCapped(t *testing.T) {
	g := got.T(t)
	root := t.TempDir()

	const many = 5100

	for i := range many {
		g.E(os.WriteFile(filepath.Join(root, fmt.Sprintf("f%05d", i)), nil, 0o644))
	}

	l, err := dirs.List(root)
	g.E(err)
	g.True(l.More)
	g.Len(l.Files, 5000)

	l, err = dirs.ListAll(root)
	g.E(err)
	g.False(l.More)
	g.Len(l.Files, many)
}

// "~" is the home directory; a path that starts nowhere is refused.
func TestExpand(t *testing.T) {
	g := got.T(t)

	home, err := os.UserHomeDir()
	g.E(err)

	for path, want := range map[string]string{
		"~": home, "~/": home, "~/a/b": filepath.Join(home, "a", "b"), "/srv//x/": "/srv/x", "/": "/",
	} {
		got, err := dirs.Expand(path)
		g.E(err)
		g.Desc("%s", path).Eq(got, want)
	}

	for _, path := range []string{"", "rel", "~user", "./x"} {
		_, err := dirs.Expand(path)
		g.Desc("%q", path).Err(err)
	}
}

// A directory's key among the rows used recently names it, and nothing else
// does.
func TestRecentKey(t *testing.T) {
	g := got.T(t)

	path, ok := dirs.FromRecentKey(dirs.RecentKey("/srv/with space"))
	g.True(ok)
	g.Eq(path, "/srv/with space")

	_, ok = dirs.FromRecentKey("session:abc")
	g.False(ok)
}
