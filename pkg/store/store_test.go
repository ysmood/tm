package store_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/config"
	"github.com/ysmood/tm/pkg/store"
)

// nsDef stands in for a namespace id where which namespace a session is in
// does not matter.
const nsDef = "def"

// Names the namespace tests use.
const (
	nsWork = "work"
	devbox = "devbox"
)

func setup(t *testing.T) (got.G, *store.Store) {
	g := got.T(t)
	p := config.Paths{Home: t.TempDir()}
	g.E(p.EnsureDirs())

	return g, store.New(p)
}

func sess(id, name, ns string, created int64) store.Session {
	return store.Session{
		ID:        id,
		Name:      name,
		Namespace: ns,
		CreatedAt: time.Unix(created, 0),
	}
}

func TestSaveAndGet(t *testing.T) {
	g, st := setup(t)

	in := sess("a1", "web", nsDef, 1)
	in.PID = 4242
	in.Shell = "/bin/zsh"
	g.E(st.SaveSession(in))

	out, err := st.GetSession("a1")
	g.E(err)
	g.Eq(out.Name, "web")
	g.Eq(out.PID, 4242)
	g.Eq(out.Shell, "/bin/zsh")
}

func TestGetMissing(t *testing.T) {
	g, st := setup(t)
	_, err := st.GetSession("nope")
	g.Err(err)
}

func TestListSortedByCreation(t *testing.T) {
	g, st := setup(t)
	g.E(st.SaveSession(sess("b", "b", nsDef, 2)))
	g.E(st.SaveSession(sess("a", "a", nsDef, 1)))

	list, err := st.ListSessions()
	g.E(err)
	g.Len(list, 2)
	g.Eq(list[0].ID, "a")
	g.Eq(list[1].ID, "b")
}

func TestListEmpty(t *testing.T) {
	g, st := setup(t)
	list, err := st.ListSessions()
	g.E(err)
	g.Len(list, 0)
}

func TestNamespaceFilter(t *testing.T) {
	g, st := setup(t)
	g.E(st.SaveSession(sess("1", "x", nsDef, 1)))
	g.E(st.SaveSession(sess("2", "y", "work", 2)))

	def, err := st.ListByNamespace(nsDef)
	g.E(err)
	g.Len(def, 1)
	g.Eq(def[0].ID, "1")

	all, err := st.ListByNamespace(store.AllNamespaces)
	g.E(err)
	g.Len(all, 2)
}

func TestDeleteSession(t *testing.T) {
	g, st := setup(t)
	g.E(st.SaveSession(sess("z", "z", nsDef, 1)))

	g.E(st.DeleteSession("z"))
	_, err := st.GetSession("z")
	g.Err(err)

	// Deleting a missing session is a no-op.
	g.E(st.DeleteSession("z"))
}

// Renaming keeps the session's id — the socket, log and every derived path hang
// off it — so a running session survives being renamed.
func TestRenameSession(t *testing.T) {
	g, st := setup(t)
	g.E(st.SaveSession(sess("a1", "web", nsDef, 1)))

	g.E(st.RenameSession("a1", "  api  ")) // surrounding space is trimmed

	out, err := st.GetSession("a1")
	g.E(err)
	g.Eq(out.ID, "a1")
	g.Eq(out.Name, "api")
}

func TestRenameSessionRejectsEmptyName(t *testing.T) {
	g, st := setup(t)
	g.E(st.SaveSession(sess("a1", "web", nsDef, 1)))

	g.Err(st.RenameSession("a1", "   "))

	out, err := st.GetSession("a1")
	g.E(err)
	g.Eq(out.Name, "web")
}

func TestRenameMissingSession(t *testing.T) {
	g, st := setup(t)
	g.Err(st.RenameSession("nope", "x"))
}

// Names are unique within a namespace, so a name a sibling holds is rejected —
// but the same name in another namespace is free, and renaming a session to the
// name it already has is a no-op rather than a self-collision.
func TestRenameSessionNameCollision(t *testing.T) {
	g, st := setup(t)
	g.E(st.SaveSession(sess("a1", "web", nsDef, 1)))
	g.E(st.SaveSession(sess("a2", "api", nsDef, 2)))
	g.E(st.SaveSession(sess("w1", "other", "work", 3)))

	g.Err(st.RenameSession("a1", "api")) // taken by a2

	out, err := st.GetSession("a1")
	g.E(err)
	g.Eq(out.Name, "web") // left untouched

	g.E(st.RenameSession("a1", "web")) // same name: nothing to do
	g.E(st.RenameSession("w1", "api")) // another namespace: free
	g.Eq(mustGet(g, st, "w1").Name, "api")
}

func mustGet(g got.G, st *store.Store, id string) store.Session {
	s, err := st.GetSession(id)
	g.E(err)

	return s
}

func nsNames(g got.G, st *store.Store) []string {
	g.Helper()

	list, err := st.ListNamespaces()
	g.E(err)

	names := make([]string, 0, len(list))
	for _, n := range list {
		names = append(names, n.Name)
	}

	return names
}

func TestNamespaceCreateAndList(t *testing.T) {
	g, st := setup(t)
	def, err := st.EnsureDefaultNamespace()
	g.E(err)
	g.True(def.Default)
	g.Eq(def.Name, store.HostName())

	work, err := st.CreateNamespace(nsWork)
	g.E(err)
	g.Neq(work.ID, def.ID)
	g.False(work.Default)

	g.Eq(nsNames(g, st), []string{def.Name, nsWork})

	// The metadata lives in the namespace's own directory, private to the user.
	info, err := os.Stat(st.Paths().NamespaceFile(work.ID))
	g.E(err)
	g.Eq(info.Mode().Perm(), os.FileMode(0o600))
	g.Eq(filepath.Dir(st.Paths().NamespaceFile(work.ID)), filepath.Join(st.Paths().Home, "namespaces", work.ID))

	// Ensuring again finds the same default instead of making another.
	again, err := st.EnsureDefaultNamespace()
	g.E(err)
	g.Eq(again.ID, def.ID)
}

// Local namespace names are unique, on create and on rename alike.
func TestNamespaceNamesUnique(t *testing.T) {
	g, st := setup(t)

	work, err := st.CreateNamespace(nsWork)
	g.E(err)
	other, err := st.CreateNamespace("other")
	g.E(err)

	_, err = st.CreateNamespace(" work ")
	g.Err(err)
	_, err = st.CreateNamespace("*")
	g.Err(err)
	_, err = st.CreateNamespace("  ")
	g.Err(err)

	g.Err(st.RenameNamespace(other.ID, nsWork))
	g.E(st.RenameNamespace(work.ID, nsWork)) // its own name is fine
	g.E(st.RenameNamespace(other.ID, " play "))

	got, err := st.GetNamespace(other.ID)
	g.E(err)
	g.Eq(got.Name, "play")
}

// A rename keeps the id, so the sessions in the namespace stay in it.
func TestRenameNamespaceKeepsSessions(t *testing.T) {
	g, st := setup(t)

	work, err := st.CreateNamespace(nsWork)
	g.E(err)
	g.E(st.SaveSession(sess("s1", "s1", work.ID, 1)))

	g.E(st.RenameNamespace(work.ID, "job"))

	list, err := st.ListByNamespace(work.ID)
	g.E(err)
	g.Len(list, 1)
}

func TestDropNamespaceReassignsSessions(t *testing.T) {
	g, st := setup(t)
	def, err := st.EnsureDefaultNamespace()
	g.E(err)

	work, err := st.CreateNamespace(nsWork)
	g.E(err)
	g.E(st.SaveSession(sess("s1", "s1", work.ID, 1)))

	g.E(st.DeleteNamespace(work.ID))

	s1, err := st.GetSession("s1")
	g.E(err)
	g.Eq(s1.Namespace, def.ID)

	g.False(sliceHas(nsNames(g, st), nsWork))
}

// Dropping a remote namespace only forgets it: its sessions live on the other
// machine, so nothing here moves.
func TestDropRemoteNamespace(t *testing.T) {
	g, st := setup(t)

	rem := store.Namespace{ID: "r1", Name: "far", Remote: &store.Remote{Addr: "secret", Host: devbox}}
	g.E(st.SaveNamespace(rem))
	g.E(st.DeleteNamespace(rem.ID))

	_, err := st.GetNamespace(rem.ID)
	g.Err(err)
	g.Err(st.RenameNamespace("r1", "x"))
}

func TestCannotDropReservedNamespaces(t *testing.T) {
	g, st := setup(t)
	def, err := st.EnsureDefaultNamespace()
	g.E(err)

	g.Err(st.DeleteNamespace(def.ID))
	g.Err(st.DeleteNamespace(store.AllNamespaces))
}

// Should two processes race to create the default namespace on a fresh home,
// every reader agrees on the oldest.
func TestDefaultNamespaceRace(t *testing.T) {
	g, st := setup(t)

	g.E(st.SaveNamespace(store.Namespace{ID: "b", Name: "x", Default: true, CreatedAt: time.Unix(2, 0)}))
	g.E(st.SaveNamespace(store.Namespace{ID: "a", Name: "x-2", Default: true, CreatedAt: time.Unix(1, 0)}))

	def, err := st.DefaultNamespace()
	g.E(err)
	g.Eq(def.ID, "a")
}

func TestResolveNamespace(t *testing.T) {
	g := got.T(t)

	list := []store.Namespace{
		{ID: "3f2a0000", Name: nsWork},
		{ID: "3f2b0000", Name: "play"},
		{ID: "9c000000", Name: nsWork, Remote: &store.Remote{Host: devbox}},
	}

	ns, found, err := store.ResolveNamespace(list, "play")
	g.E(err)
	g.True(found)
	g.Eq(ns.ID, "3f2b0000")

	ns, found, err = store.ResolveNamespace(list, "9c")
	g.E(err)
	g.True(found)
	g.Eq(ns.ID, "9c000000")

	_, found, err = store.ResolveNamespace(list, "nope")
	g.E(err)
	g.False(found)

	// An ambiguous value is an error naming the candidates.
	_, _, err = store.ResolveNamespace(list, "3f")
	g.Err(err)
	g.Has(err.Error(), nsWork)
	g.Has(err.Error(), "play")

	_, _, err = store.ResolveNamespace(list, nsWork)
	g.Err(err)
	g.Has(err.Error(), devbox)
}

// Only namespaces that share a name get a suffix: the host they live on, or a
// short id when the hosts clash too.
func TestDisplayNames(t *testing.T) {
	g := got.T(t)

	list := []store.Namespace{
		{ID: "aaaa1", Name: nsWork},
		{ID: "bbbb1", Name: nsWork, Remote: &store.Remote{Host: devbox}},
		{ID: "cccc1", Name: "solo"},
		{ID: "dddd1", Name: "ubuntu", Remote: &store.Remote{Host: "vm"}},
		{ID: "eeee1", Name: "ubuntu", Remote: &store.Remote{Host: "vm"}},
	}

	names := store.DisplayNames(list, "laptop")
	g.Eq(names["aaaa1"], "work (laptop)")
	g.Eq(names["bbbb1"], "work (devbox)")
	g.Eq(names["cccc1"], "solo")
	g.Eq(names["dddd1"], "ubuntu (dddd)")
	g.Eq(names["eeee1"], "ubuntu (eeee)")
}

func TestPrune(t *testing.T) {
	g, st := setup(t)
	g.E(st.SaveSession(sess("live", "live", nsDef, 1)))
	g.E(st.SaveSession(sess("dead", "dead", nsDef, 2)))

	g.E(st.Prune(func(s store.Session) bool { return s.ID == "live" }))

	list, err := st.ListSessions()
	g.E(err)
	g.Len(list, 1)
	g.Eq(list[0].ID, "live")
}

// Everything persistent a session owns lives in one directory named after its
// id — its metadata, its scrollback log, its daemon's log — so a session is a
// single self-contained thing on disk, and deleting it removes the lot.
func TestSessionDirLayout(t *testing.T) {
	g := got.T(t)

	p := config.Paths{Home: t.TempDir(), Runtime: t.TempDir()}
	g.E(p.EnsureDirs())
	st := store.New(p)

	g.E(st.SaveSession(sess("s1", "one", nsDef, 1)))

	dir := filepath.Join(p.Home, "sessions", "s1")
	g.Eq(p.SessionDir("s1"), dir)
	g.Eq(p.SessionFile("s1"), filepath.Join(dir, "meta.json"))
	g.Eq(p.LogFile("s1"), filepath.Join(dir, "std.log"))
	g.Eq(p.DaemonLogFile("s1"), filepath.Join(dir, "daemon.log"))

	// Saving the session created the directory and wrote the metadata into it.
	g.E(os.WriteFile(p.LogFile("s1"), []byte("scrollback\n"), 0o600))
	g.E(os.WriteFile(p.DaemonLogFile("s1"), []byte("diagnostics\n"), 0o600))

	names := readDirNames(g, dir)
	g.True(sliceHas(names, "meta.json"))
	g.True(sliceHas(names, "std.log"))
	g.True(sliceHas(names, "daemon.log"))

	// Deleting the session takes the whole directory with it.
	g.E(st.DeleteSession("s1"))

	_, err := os.Stat(dir)
	g.True(os.IsNotExist(err))
}

// A directory under sessions/ with no readable metadata — one half-written by a
// concurrent create, or left behind by hand — is skipped, not listed as a broken
// session and not an error for every other reader.
func TestListSkipsDirWithoutMetadata(t *testing.T) {
	g := got.T(t)

	p := config.Paths{Home: t.TempDir(), Runtime: t.TempDir()}
	g.E(p.EnsureDirs())
	st := store.New(p)

	g.E(st.SaveSession(sess("good", "good", nsDef, 1)))
	g.E(os.MkdirAll(p.SessionDir("orphan"), 0o700))

	list, err := st.ListSessions()
	g.E(err)
	g.Len(list, 1)
	g.Eq(list[0].ID, "good")
}

func readDirNames(g got.G, dir string) []string {
	g.Helper()

	entries, err := os.ReadDir(dir)
	g.E(err)

	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}

	return names
}

// sliceHas reports whether v is present in list.
func sliceHas(list []string, v string) bool {
	return slices.Contains(list, v)
}

// DiskUsage counts everything under the home; SessionDiskUsage one session's own
// directory — its metadata and both logs — and nothing of a session that is gone.
func TestDiskUsage(t *testing.T) {
	g, st := setup(t)
	p := st.Paths()

	g.E(st.SaveSession(sess("a", "a", nsDef, 1)))
	g.E(st.SaveSession(sess("b", "b", nsDef, 2)))
	work, err := st.CreateNamespace("work")
	g.E(err)
	g.E(os.WriteFile(p.LogFile("a"), make([]byte, 1000), 0o600))
	g.E(os.WriteFile(p.DaemonLogFile("a"), make([]byte, 24), 0o600))

	meta, err := os.Stat(p.SessionFile("a"))
	g.E(err)

	g.Eq(st.SessionDiskUsage("a"), meta.Size()+1000+24)
	g.Eq(st.SessionDiskUsage("gone"), int64(0))

	nsMeta, err := os.Stat(p.NamespaceFile(work.ID))
	g.E(err)
	g.Eq(st.DiskUsage(), st.SessionDiskUsage("a")+st.SessionDiskUsage("b")+nsMeta.Size())

	g.Eq(store.New(config.Paths{Home: filepath.Join(t.TempDir(), "missing")}).DiskUsage(), int64(0))
}
