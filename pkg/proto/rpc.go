package proto

import "encoding/json"

// Request is an rpc call: Op names it and Args carries its arguments. ID
// matches the Reply to it.
type Request struct {
	ID   uint64          `json:"id"`
	Op   string          `json:"op"`
	Args json.RawMessage `json:"args,omitempty"`
}

// Reply answers the Request with the same ID: its Result, or Error.
type Reply struct {
	ID     uint64          `json:"id"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// Event is pushed to an rpc stream that subscribed (OpSubscribe): something
// changed, and the client refetches what it shows.
type Event struct {
	// Kind is EventSessions or EventNamespaces.
	Kind string `json:"kind"`
	// NS is the namespace whose sessions changed, when Kind is EventSessions.
	NS string `json:"ns,omitempty"`
	// Reason is the Bye's reason, when Kind is EventBye.
	Reason string `json:"reason,omitempty"`
}

// Event kinds.
const (
	// EventSessions: a session in Event.NS was added, removed or renamed.
	EventSessions = "sessions"
	// EventNamespaces: a namespace was added, removed, renamed, or changed state.
	EventNamespaces = "namespaces"
	// EventBye: the server closed the rpc stream on purpose (see Event.Reason).
	// The client makes it up when the Bye arrives; no server sends it.
	EventBye = "bye"
)

// Rpc operations.
const (
	OpSubscribe = "subscribe"

	OpNamespacesList   = "namespaces.list"
	OpNamespacesCreate = "namespaces.create"
	OpNamespacesRename = "namespaces.rename"
	OpNamespacesDrop   = "namespaces.drop"
	// OpNamespacesShare shares a local namespace, or returns the address of one
	// already shared. OpNamespacesRotate gives it a new address, cutting off
	// whoever holds the old one; OpNamespacesUnshare stops sharing it.
	OpNamespacesShare   = "namespaces.share"
	OpNamespacesUnshare = "namespaces.unshare"
	OpNamespacesRotate  = "namespaces.rotate"
	// OpNamespacesConnect adds the remote namespace shared at Args.Addr.
	OpNamespacesConnect = "namespaces.connect"

	OpSessionsList    = "sessions.list"
	OpSessionsGet     = "sessions.get"
	OpSessionsPropose = "sessions.propose"
	OpSessionsCreate  = "sessions.create"
	OpSessionsRename  = "sessions.rename"
	OpSessionsKill    = "sessions.kill"
	OpSessionsClear   = "sessions.clear"
	OpSessionsSwitch  = "sessions.switch"
	OpSessionsReap    = "sessions.reap"
	// OpSessionsHold tells the server a tm runs inside session Args.ID, until
	// OpSessionsRelease or the end of the rpc stream: the terminals attached to
	// the session pass the menu key through to it (see MsgInnerTM).
	OpSessionsHold    = "sessions.hold"
	OpSessionsRelease = "sessions.release"

	// OpDirsKnown asks for the directories the user of namespace Args.NS's
	// machine goes to often (a Dirs), and OpDirsList for what its directory
	// Args.Cwd holds (a DirList): what the directory picker shows for a
	// namespace on another machine.
	OpDirsKnown = "dirs.known"
	OpDirsList  = "dirs.list"

	OpStatus        = "status"
	OpServerStop    = "server.stop"
	OpServerRestart = "server.restart"
)

// Args is the argument object rpc operations share: each reads the fields it
// needs.
type Args struct {
	NS     string         `json:"ns,omitempty"`
	ID     string         `json:"id,omitempty"`
	Name   string         `json:"name,omitempty"`
	Cwd    string         `json:"cwd,omitempty"`
	Addr   string         `json:"addr,omitempty"`
	Target *SwitchTarget  `json:"target,omitempty"`
	Create *CreateSession `json:"create,omitempty"`
}
