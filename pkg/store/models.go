package store

import "time"

// AllNamespaces is the virtual namespace id that matches every local session.
// It is a view, not a namespace: it has no directory and no sessions of its own.
const AllNamespaces = "*"

// Session is the persisted metadata for one shell session. Volatile locations
// (socket, log) are derived from ID at runtime rather than stored, so the data
// stays valid if the storage root moves.
type Session struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Namespace is the id (a UUID) of the namespace the session belongs to, not
	// its name, so renaming a namespace touches no session.
	Namespace string    `json:"namespace"`
	PID       int       `json:"pid"`
	Shell     string    `json:"shell"`
	Cwd       string    `json:"cwd"`
	CreatedAt time.Time `json:"createdAt"`
}

// Namespace groups sessions. Its id is a UUID that stays the same on every
// machine that sees it; its name is only a label, unique among this machine's
// local namespaces and changeable at any time.
type Namespace struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Default marks the namespace tm starts in. Exactly one local namespace has it,
	// and it can't be dropped.
	Default   bool      `json:"default"`
	CreatedAt time.Time `json:"createdAt"`
	// Shared is set on a local namespace whose tailcat listener should be up.
	Shared bool `json:"shared"`
	// Remote is set when the namespace lives on another machine's server.
	Remote *Remote `json:"remote,omitempty"`
}

// Remote locates a namespace hosted by another server.
type Remote struct {
	// Addr is the namespace's tailcat address. It is the only credential needed to
	// reach the namespace, so it is a secret: it is stored 0600 and never logged.
	Addr string `json:"addr"`
	// Host is the remote server's hostname, from its hello reply.
	Host string `json:"host"`
}

// IsRemote reports whether the namespace lives on another server.
func (n Namespace) IsRemote() bool { return n.Remote != nil }
