// Package client is the API every tm client — the menu, the relay — uses to
// reach tm: namespaces, sessions, and the streams that attach to a session or
// page its history. A client never touches tm's files or a session's socket
// itself; whatever implements API does that on its behalf.
//
// Sessions are addressed by their namespace and id together, since a namespace
// may live on another machine.
package client

import (
	"io"

	"github.com/ysmood/tm/pkg/proto"
)

// API is everything a client can ask of tm.
type API interface {
	NamespaceAPI
	SessionAPI
	DirAPI
	StreamAPI
	ServerAPI
}

// DirAPI looks at the directories of the machine a namespace lives on, for
// one on another machine: a client reads its own machine's itself.
type DirAPI interface {
	// KnownDirs is the directories the user of namespace ns's machine goes to
	// often: where sessions were started there lately, and what zoxide knows.
	KnownDirs(ns string) (proto.Dirs, error)
	// ListDir is what directory dir of namespace ns's machine holds; "~" is
	// the home directory there.
	ListDir(ns, dir string) (proto.DirList, error)
}

// ServerAPI manages the server itself.
type ServerAPI interface {
	// StopServer stops the server. Its sessions keep running, and the next tm
	// starts it again.
	StopServer() error
	// RestartServer restarts the server from its binary — a new one, after an
	// upgrade. Its sessions keep running, and its clients reconnect.
	RestartServer() error
}

// NamespaceAPI manages namespaces.
type NamespaceAPI interface {
	// Namespaces lists every namespace, local and remote.
	Namespaces() ([]proto.Namespace, error)
	// CreateNamespace makes a new, empty local namespace.
	CreateNamespace(name string) (proto.Namespace, error)
	// RenameNamespace renames a namespace on the server that hosts it.
	RenameNamespace(id, name string) error
	// DropNamespace drops a namespace. A local one's sessions move to the default
	// namespace; a remote one is only forgotten.
	DropNamespace(id string) error

	// ShareNamespace shares a local namespace over tailcat and returns its
	// address, or just returns the address of one already shared. Either way the
	// namespace lets in the next machine to connect, for a few minutes.
	ShareNamespace(id string) (string, error)
	// RotateNamespace gives a shared namespace a new address, cutting off
	// everyone connected with the old one.
	RotateNamespace(id string) (string, error)
	// UnshareNamespace stops sharing a namespace, cutting everyone off.
	UnshareNamespace(id string) error
	// Connect adds the remote namespace shared at addr — another machine's,
	// shown there by /share-namespace — and returns it.
	Connect(addr string) (proto.Namespace, error)
}

// SessionAPI manages sessions.
type SessionAPI interface {
	// Sessions lists the sessions in namespace ns, or every session for
	// proto.AllNamespaces — this machine's and the connected namespaces'.
	// Sessions whose process has died are removed first.
	Sessions(ns string) ([]proto.Session, error)
	// Session looks one session up.
	Session(ns, id string) (proto.Session, error)
	// ProposeName suggests a unique name for a new session in ns started in cwd.
	ProposeName(ns, cwd string) (string, error)
	// CreateSession starts a new session and returns it once its shell runs.
	CreateSession(req proto.CreateSession) (proto.Session, error)
	// RenameSession changes a session's name, which must stay unique in its
	// namespace. The session keeps running.
	RenameSession(ns, id, name string) error
	// KillSession ends a session: its shell is terminated and its files removed.
	KillSession(ns, id string) error
	// ClearHistory wipes a session's recorded history. The session keeps running.
	ClearHistory(ns, id string) error
	// SwitchSession asks the relay attached to session from — the one a tm inside
	// it was launched from — to move to the target session.
	SwitchSession(from string, to proto.SwitchTarget) error
	// Reap removes the sessions whose process has died and reports how many.
	Reap() (int, error)
	// Status is what /status shows, with the rows of namespace ns.
	Status(ns string) (proto.Status, error)
}

// StreamAPI opens the streams that carry a session's terminal.
type StreamAPI interface {
	// Attach opens an attach stream to a session: the Attach frame is sent, and
	// the session's output and control frames follow on the returned connection.
	Attach(ns, id string, att proto.Attach) (*proto.Conn, error)
	// History opens a session's recorded history: its log, then what its screen
	// shows now.
	History(ns, id string) (io.ReadCloser, error)
	// HistoryTail opens the recent end of that history — the last tail bytes of
	// the log, then the screen — for a session too far away to wait for all of
	// it. partial reports that older history was left out.
	HistoryTail(ns, id string, tail int) (hist io.ReadCloser, partial bool, err error)
	// Copy opens a copy stream to the machine of connected namespace req.NS
	// (see proto.KindCopy), returning it once that machine accepted the copy:
	// an upload is then sent on it and a download received (see transfer).
	Copy(req proto.CopyReq) (*proto.Conn, proto.CopyStat, error)
}
