//go:build unix

package server

import (
	"bytes"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/ysmood/tm/pkg/dirs"
	"github.com/ysmood/tm/pkg/proto"
	"github.com/ysmood/tm/pkg/transfer"
)

// tree makes a folder with a file, a hidden file and a subfolder holding a
// large file, and returns it with what the large file holds.
func tree(e *shareEnv, t *testing.T) (root string, big []byte) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	e.E(err)

	root = filepath.Join(root, "proj")
	big = make([]byte, 2<<20+5)
	_, _ = rand.Read(big)

	e.E(os.MkdirAll(filepath.Join(root, "sub"), 0o755))
	e.E(os.WriteFile(filepath.Join(root, "notes"), []byte("notes"), 0o644))
	e.E(os.WriteFile(filepath.Join(root, ".env"), []byte("KEY=1"), 0o600))
	e.E(os.WriteFile(filepath.Join(root, "sub", "big"), big, 0o644))

	return root, big
}

// The directory picker of another machine learns this one's directories from
// its server: what a directory holds, "~" being the home directory here, and
// the directories its user goes to often.
func TestRemoteDirs(t *testing.T) {
	a, b, work := connected(t, "")
	root, _ := tree(a, t)

	// A request waits for nothing: the namespace answers once it is connected.
	b.eventually("the namespace is connected", func() bool {
		_, err := b.c.ListDir(work, root)

		return err == nil
	})

	list, err := b.c.ListDir(work, root)
	b.E(err)
	b.Eq(list, proto.DirList{Path: root, Dirs: []string{"sub"}, Files: []string{".env", "notes"}})

	home, err := os.UserHomeDir()
	b.E(err)

	list, err = b.c.ListDir(work, "~")
	b.E(err)
	b.Eq(list.Path, home)

	_, err = b.c.ListDir(work, "relative")
	b.Has(err.Error(), "not an absolute path")

	_, err = b.c.ListDir(work, filepath.Join(root, "missing"))
	b.Err(err)

	// Where sessions were started on a lately, and what its zoxide knows:
	// only what is still a directory there.
	sub := filepath.Join(root, "sub")

	a.E(a.st.UseRecent("session:x"))
	a.E(a.st.UseRecent(dirs.RecentKey(filepath.Join(root, "gone"))))
	a.E(a.st.UseRecent(dirs.RecentKey(sub)))
	a.srv.core.often = func() []string { return []string{root, filepath.Join(root, "notes")} }

	known, err := b.c.KnownDirs(work)
	b.E(err)
	b.Eq(known, proto.Dirs{Home: home, Recent: []string{sub}, Often: []string{root}})
}

// A file or folder is copied to the machine of a connected namespace, and
// from it, through the two servers; what is there already is only replaced
// when asked.
func TestRemoteCopy(t *testing.T) {
	a, b, work := connected(t, "")
	src, big := tree(b, t)
	there, back := t.TempDir(), t.TempDir()

	upload := func(overwrite bool) error {
		c, _, err := b.c.Copy(proto.CopyReq{NS: work, Upload: true, Path: there, Name: "up", Overwrite: overwrite})
		if err != nil {
			return err
		}

		defer func() { _ = c.Close() }()

		stat, err := transfer.Send(c, src, nil)
		b.Eq(stat.Files, 3)

		return err
	}

	b.E(upload(false))

	got, err := os.ReadFile(filepath.Join(there, "up", "sub", "big"))
	a.E(err)
	a.True(bytes.Equal(got, big))

	b.Has(upload(false).Error(), "up is already in")
	b.E(upload(true))

	// Back again, from the other machine.
	c, stat, err := b.c.Copy(proto.CopyReq{NS: work, Path: filepath.Join(there, "up")})
	b.E(err)
	b.Eq(stat, proto.CopyStat{Name: "up", Files: 3, Bytes: int64(len(big) + 10)})

	rcv, err := transfer.Prepare(back, stat.Name, false)
	b.E(err)

	stat, err = rcv.Run(c, nil)
	b.E(err)
	b.Eq(stat.Files, 3)

	_ = c.Close()

	got, err = os.ReadFile(filepath.Join(back, "up", "sub", "big"))
	b.E(err)
	b.True(bytes.Equal(got, big))

	entries, err := os.ReadDir(there)
	a.E(err)
	a.Len(entries, 1) // nothing temporary is left

	// What isn't there can't be copied from, and where there is no directory
	// nothing can be copied to.
	_, _, err = b.c.Copy(proto.CopyReq{NS: work, Path: filepath.Join(there, "missing")})
	b.Has(err.Error(), "no such file")

	_, _, err = b.c.Copy(proto.CopyReq{NS: work, Upload: true, Path: filepath.Join(there, "missing"), Name: "x"})
	b.Has(err.Error(), "not a directory")
}
