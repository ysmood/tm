// Package store is a file-backed registry of sessions and namespaces. It holds
// no open handles or locks, so any number of processes may read and write it
// concurrently; writes are made atomic via temp-file-then-rename.
package store

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"uuid"

	"github.com/ysmood/tm/pkg/config"
	"github.com/ysmood/tm/pkg/naming"
)

// errNotFound is returned when a session id has no metadata file. Unexported: no
// caller tells it apart from any other read failure — a session that cannot be read
// is gone either way — so it is a message, not a contract.
var errNotFound = errors.New("session not found")

// Store reads and writes session/namespace state under a Paths root.
type Store struct {
	paths config.Paths
}

// New builds a Store over the given paths.
func New(p config.Paths) *Store { return &Store{paths: p} }

// Open resolves paths from the environment and ensures the directories exist.
func Open() (*Store, error) {
	p, err := config.New()
	if err != nil {
		return nil, err
	}

	if err := p.EnsureDirs(); err != nil {
		return nil, err
	}

	return &Store{paths: p}, nil
}

// Paths exposes the resolved storage locations.
func (s *Store) Paths() config.Paths { return s.paths }

// SaveSession atomically writes a session's metadata file.
func (s *Store) SaveSession(sess Session) error {
	data, err := json.MarshalIndent(sess, "", "  ")
	if err != nil {
		return err
	}

	return atomicWrite(s.paths.SessionFile(sess.ID), data)
}

// GetSession reads one session by id.
func (s *Store) GetSession(id string) (Session, error) {
	return readSession(s.paths.SessionFile(id))
}

// RenameSession changes a session's display name in place, leaving its id — and
// so its socket, log and every other derived path — untouched, which is why a
// rename is safe while the session is running. Names must be unique within a
// namespace (the generated defaults are, see naming.Unique), so a name another
// session in the same namespace already holds is rejected.
func (s *Store) RenameSession(id, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("name cannot be empty")
	}

	sess, err := s.GetSession(id)
	if err != nil {
		return err
	}

	if sess.Name == name {
		return nil // renaming to the same name: nothing to write
	}

	siblings, err := s.ListByNamespace(sess.Namespace)
	if err != nil {
		return err
	}

	for _, sib := range siblings {
		if sib.ID != id && sib.Name == name {
			return errors.New("name already in use: " + name)
		}
	}

	sess.Name = name

	return s.SaveSession(sess)
}

// DeleteSession removes a session's own directory — its metadata, log and worker
// log go with it — plus the transient files it owns outside that directory (its
// socket and ready marker, which live under Sock). Missing files are ignored.
func (s *Store) DeleteSession(id string) error {
	_ = os.Remove(s.paths.SockFile(id))
	_ = os.Remove(s.paths.ReadyFile(id))

	return os.RemoveAll(s.paths.SessionDir(id))
}

// ListSessions returns all sessions sorted by creation time then name. A session
// is a directory holding a metadata file; anything else under Sessions (a stray
// file, a directory with no readable metadata — say, one half-written by a
// concurrent create) is skipped rather than failing the listing.
func (s *Store) ListSessions() ([]Session, error) {
	entries, err := os.ReadDir(s.paths.Sessions())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}

		return nil, err
	}

	var out []Session

	for _, e := range entries {
		if !e.IsDir() {
			continue
		}

		sess, err := readSession(s.paths.SessionFile(e.Name()))
		if err != nil {
			continue
		}

		out = append(out, sess)
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].Name < out[j].Name
		}

		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})

	return out, nil
}

// ListByNamespace returns sessions in ns; ns == AllNamespaces returns everything.
func (s *Store) ListByNamespace(ns string) ([]Session, error) {
	all, err := s.ListSessions()
	if err != nil {
		return nil, err
	}

	if ns == AllNamespaces {
		return all, nil
	}

	var out []Session

	for _, sess := range all {
		if sess.Namespace == ns {
			out = append(out, sess)
		}
	}

	return out, nil
}

// errNoDefault is returned by DefaultNamespace before EnsureDefaultNamespace has
// made one.
var errNoDefault = errors.New("no default namespace")

// SaveNamespace atomically writes a namespace's metadata file.
func (s *Store) SaveNamespace(ns Namespace) error {
	data, err := json.MarshalIndent(ns, "", "  ")
	if err != nil {
		return err
	}

	return atomicWrite(s.paths.NamespaceFile(ns.ID), data)
}

// GetNamespace reads one namespace by id.
func (s *Store) GetNamespace(id string) (Namespace, error) {
	if id == "" || id == AllNamespaces {
		return Namespace{}, errors.New("namespace not found: " + id)
	}

	var ns Namespace

	data, err := os.ReadFile(s.paths.NamespaceFile(id))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Namespace{}, errors.New("namespace not found: " + id)
		}

		return Namespace{}, err
	}

	if err := json.Unmarshal(data, &ns); err != nil {
		return Namespace{}, err
	}

	return ns, nil
}

// ListNamespaces returns every namespace this home knows, local and remote,
// sorted by name (then id, so the order is stable). A directory with no readable
// metadata is skipped, like a half-written session.
func (s *Store) ListNamespaces() ([]Namespace, error) {
	entries, err := os.ReadDir(s.paths.Namespaces())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}

		return nil, err
	}

	var out []Namespace

	for _, e := range entries {
		if !e.IsDir() {
			continue
		}

		ns, err := s.GetNamespace(e.Name())
		if err != nil {
			continue
		}

		out = append(out, ns)
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Name == out[j].Name {
			return out[i].ID < out[j].ID
		}

		return out[i].Name < out[j].Name
	})

	return out, nil
}

// DefaultNamespace returns the local namespace tm starts in. Should two claim it
// (two processes racing to create it on a fresh home), the oldest wins, so every
// reader agrees.
func (s *Store) DefaultNamespace() (Namespace, error) {
	all, err := s.ListNamespaces()
	if err != nil {
		return Namespace{}, err
	}

	var def *Namespace

	for i, ns := range all {
		if !ns.Default || ns.IsRemote() {
			continue
		}

		if def == nil || ns.CreatedAt.Before(def.CreatedAt) ||
			(ns.CreatedAt.Equal(def.CreatedAt) && ns.ID < def.ID) {
			def = &all[i]
		}
	}

	if def == nil {
		return Namespace{}, errNoDefault
	}

	return *def, nil
}

// EnsureDefaultNamespace returns the default namespace, creating it first on a
// fresh home. It is named after this machine (see HostName) once, at creation:
// the name is never recomputed, so a later rename sticks.
func (s *Store) EnsureDefaultNamespace() (Namespace, error) {
	if def, err := s.DefaultNamespace(); err == nil {
		return def, nil
	} else if !errors.Is(err, errNoDefault) {
		return Namespace{}, err
	}

	taken, err := s.localNames("")
	if err != nil {
		return Namespace{}, err
	}

	ns := Namespace{
		ID:        uuid.New().String(),
		Name:      naming.Unique(HostName(), taken),
		Default:   true,
		CreatedAt: time.Now(),
	}

	return ns, s.SaveNamespace(ns)
}

// CreateNamespace makes a new, empty local namespace called name.
func (s *Store) CreateNamespace(name string) (Namespace, error) {
	name, err := s.checkName("", name)
	if err != nil {
		return Namespace{}, err
	}

	ns := Namespace{ID: uuid.New().String(), Name: name, CreatedAt: time.Now()}

	return ns, s.SaveNamespace(ns)
}

// RenameNamespace changes a namespace's name. Its id, and so every session in
// it, is untouched. A local namespace's name must stay unique among the local
// ones; a remote namespace's name is the remote server's business, so it is
// renamed there, not here.
func (s *Store) RenameNamespace(id, name string) error {
	ns, err := s.GetNamespace(id)
	if err != nil {
		return err
	}

	if ns.IsRemote() {
		return errors.New("a remote namespace is renamed on the server that hosts it")
	}

	name, err = s.checkName(id, name)
	if err != nil {
		return err
	}

	if ns.Name == name {
		return nil
	}

	ns.Name = name

	return s.SaveNamespace(ns)
}

// checkName validates a name for the local namespace id ("" for a new one): it
// is trimmed, must not be empty or "*", and must not be held by another local
// namespace. It returns the trimmed name.
func (s *Store) checkName(id, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || name == AllNamespaces {
		return "", errors.New("invalid namespace name")
	}

	taken, err := s.localNames(id)
	if err != nil {
		return "", err
	}

	if taken[name] {
		return "", errors.New("namespace name already in use: " + name)
	}

	return name, nil
}

// localNames is the set of names held by local namespaces other than except.
func (s *Store) localNames(except string) (map[string]bool, error) {
	all, err := s.ListNamespaces()
	if err != nil {
		return nil, err
	}

	taken := map[string]bool{}

	for _, ns := range all {
		if ns.ID != except && !ns.IsRemote() {
			taken[ns.Name] = true
		}
	}

	return taken, nil
}

// DeleteNamespace drops a namespace. A local namespace's sessions move to the
// default namespace, so dropping a group loses nothing it grouped; the default
// namespace itself can't be dropped. A remote namespace is only forgotten here.
func (s *Store) DeleteNamespace(id string) error {
	ns, err := s.GetNamespace(id)
	if err != nil {
		return err
	}

	if ns.Default {
		return errors.New("the default namespace can't be dropped")
	}

	if !ns.IsRemote() {
		if err := s.moveSessions(id); err != nil {
			return err
		}
	}

	return os.RemoveAll(s.paths.NamespaceDir(id))
}

// SaveSecret atomically writes a namespace's secret file (see
// config.Paths.TailcatFile), readable only by the user.
func (s *Store) SaveSecret(id string, data []byte) error {
	return atomicWrite(s.paths.TailcatFile(id), data)
}

// Secret reads a namespace's secret file, or returns nil when it has none.
func (s *Store) Secret(id string) ([]byte, error) {
	data, err := os.ReadFile(s.paths.TailcatFile(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}

	return data, err
}

// DeleteSecret removes a namespace's secret file, so sharing it again makes a
// new address.
func (s *Store) DeleteSecret(id string) error {
	err := os.Remove(s.paths.TailcatFile(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	return err
}

// LastNamespace is the namespace the menu was last switched to — an id, or
// AllNamespaces — or "" when it never was. The namespace may have been dropped
// since; the caller checks.
func (s *Store) LastNamespace() string {
	data, _ := os.ReadFile(s.paths.LastNamespaceFile())

	return strings.TrimSpace(string(data))
}

// SaveLastNamespace remembers ns as the namespace the menu was last switched
// to, for LastNamespace.
func (s *Store) SaveLastNamespace(ns string) error {
	return atomicWrite(s.paths.LastNamespaceFile(), []byte(ns))
}

// maxRecent is how many uses Recent remembers.
const maxRecent = 50

// Recent is the keys of the menu rows used last, most recent first (see
// UseRecent). What a key names — a session, a namespace — may be gone since.
func (s *Store) Recent() []string {
	data, _ := os.ReadFile(s.paths.RecentFile())

	var list []string

	for line := range strings.Lines(string(data)) {
		if key := strings.TrimRight(line, "\r\n"); key != "" {
			list = append(list, key)
		}
	}

	return list
}

// UseRecent puts key first in Recent, keeping the newest maxRecent. Keys are
// stored a line each, so one may hold spaces — a directory's path — but not a
// line break: such a key is not remembered.
func (s *Store) UseRecent(key string) error {
	if key == "" || strings.ContainsAny(key, "\r\n") {
		return nil
	}

	list := slices.DeleteFunc(s.Recent(), func(k string) bool { return k == key })
	list = append([]string{key}, list...)
	list = list[:min(len(list), maxRecent)]

	return atomicWrite(s.paths.RecentFile(), []byte(strings.Join(list, "\n")+"\n"))
}

// LastCwd is the working directory of the most recently created session in
// namespace ns, or "" when it has none.
func (s *Store) LastCwd(ns string) string {
	sessions, _ := s.ListByNamespace(ns)

	for _, session := range slices.Backward(sessions) {
		if session.Cwd != "" {
			return session.Cwd
		}
	}

	return ""
}

// moveSessions reassigns every session in namespace id to the default namespace.
func (s *Store) moveSessions(id string) error {
	def, err := s.EnsureDefaultNamespace()
	if err != nil {
		return err
	}

	sessions, err := s.ListByNamespace(id)
	if err != nil {
		return err
	}

	for _, sess := range sessions {
		sess.Namespace = def.ID

		if err := s.SaveSession(sess); err != nil {
			return err
		}
	}

	return nil
}

// DiskUsage reports how many bytes tm keeps under its home: every session's
// metadata and logs, plus the namespaces' metadata. It is best-effort — a file that
// vanishes or can't be read mid-walk (a session ending, the temp file of a
// concurrent atomic write) is skipped rather than failing the count — since it
// only feeds a summary.
func (s *Store) DiskUsage() int64 { return dirSize(s.paths.Home) }

// SessionDiskUsage reports how many bytes one session's own directory holds: its
// metadata, its history log and its worker's log. A session whose directory is
// gone holds nothing. Best-effort, like DiskUsage.
func (s *Store) SessionDiskUsage(id string) int64 { return dirSize(s.paths.SessionDir(id)) }

// dirSize sums the sizes of the regular files under root, skipping anything it
// can't read.
func dirSize(root string) int64 {
	var n int64

	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, ierr := d.Info(); ierr == nil {
				n += info.Size()
			}
		}

		return nil
	})

	return n
}

// Prune removes every session for which alive returns false.
func (s *Store) Prune(alive func(Session) bool) error {
	sessions, err := s.ListSessions()
	if err != nil {
		return err
	}

	for _, sess := range sessions {
		if !alive(sess) {
			err := s.DeleteSession(sess.ID)
			if err != nil {
				return err
			}
		}
	}

	return nil
}

func readSession(path string) (Session, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Session{}, errNotFound
		}

		return Session{}, err
	}

	var sess Session
	if err := json.Unmarshal(data, &sess); err != nil {
		return Session{}, err
	}

	return sess, nil
}

// atomicWrite writes data to path via a temp file in the same directory followed
// by an atomic rename, so readers never observe a partial file. The file is
// readable only by the user, like everything in the home.
func atomicWrite(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}

	tmp := f.Name()

	defer func() { _ = os.Remove(tmp) }()

	if _, err := f.Write(data); err != nil {
		_ = f.Close()

		return err
	}

	if err := f.Sync(); err != nil {
		_ = f.Close()

		return err
	}

	if err := f.Close(); err != nil {
		return err
	}

	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}

	return os.Rename(tmp, path)
}
