package proto

import "time"

// AllNamespaces is the virtual namespace id that matches every session: this
// machine's, and those of the namespaces connected from other machines. It is a
// view, not a namespace: it has no directory and no sessions of its own.
const AllNamespaces = "*"

// Session describes one shell session.
type Session struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Namespace is the id (a UUID) of the namespace the session belongs to, not
	// its name, so renaming a namespace touches no session.
	Namespace string `json:"namespace"`
	PID       int    `json:"pid"`
	// ShellPID is the session's shell process, a child of the worker (PID); 0
	// until the worker records it.
	ShellPID int    `json:"shellPid,omitempty"`
	Shell    string `json:"shell"`
	// Cwd is where the session's shell started, as stored. A server's session
	// listings replace it with where the shell — or the program it runs in the
	// foreground — is working now, when that can be read (see proc.ForegroundCwd).
	Cwd       string    `json:"cwd"`
	CreatedAt time.Time `json:"createdAt"`
	// RestartedAt is when the server last restarted the session after its worker
	// died without ending it (see server.Core.Reap); zero if it never has.
	RestartedAt time.Time `json:"restartedAt,omitzero"`
	// Incompatible marks a session whose worker speaks another worker protocol:
	// an older tm started it, so it can only be killed.
	Incompatible bool `json:"incompatible,omitempty"`
}

// Namespace groups sessions. Its id is a UUID that stays the same on every
// machine that sees it; its name is only a label, unique among a server's local
// namespaces and changeable at any time.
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

	// State is how a shared or remote namespace is doing right now, as the
	// server reports it; empty when there is nothing to say. It is never stored.
	State string `json:"state,omitempty"`
	// Sessions is how many sessions a remote namespace has while connected,
	// as the server last heard; 0 when it isn't — it isn't brought up to count
	// them. It is never stored.
	Sessions int `json:"sessions,omitempty"`
}

// Namespace states (see Namespace.State).
const (
	// StateStarting: a shared namespace's listener is coming up.
	StateStarting = "starting"
	// StateLettingIn: a shared namespace lets in the next machine to connect,
	// for a few minutes after its address was shown.
	StateLettingIn = "letting a machine in"
	// StateConnecting: a remote namespace's tunnel is coming up.
	StateConnecting = "connecting"
	// StateOffline: a remote namespace can't be reached.
	StateOffline = "offline"
)

// Remote locates a namespace hosted by another server.
type Remote struct {
	// Addr is the namespace's tailcat address. It is what a machine needs to
	// reach the namespace and be let in, so it is a secret: it is stored 0600
	// and never logged.
	Addr string `json:"addr"`
	// Host is the remote server's hostname, from its hello reply.
	Host string `json:"host"`
}

// IsRemote reports whether the namespace lives on another server.
func (n Namespace) IsRemote() bool { return n.Remote != nil }

// CreateSession asks for a new session. The shell starts in Cwd with Env and
// Shell when they are set — a local client sends its own, so the session looks
// like it was started from the terminal that created it.
type CreateSession struct {
	// ID picks the new session's id; empty, the server makes a random one.
	ID    string   `json:"id,omitempty"`
	NS    string   `json:"ns"`
	Name  string   `json:"name"`
	Cwd   string   `json:"cwd,omitempty"`
	Env   []string `json:"env,omitempty"`
	Shell string   `json:"shell,omitempty"`
}

// Status is what /status shows: tm as a whole, then the sessions of one
// namespace.
type Status struct {
	// Sessions and Namespaces count across every local namespace, and Disk is
	// everything under the home, so the overview describes tm as a whole however
	// the menu is filtered.
	Sessions   int    `json:"sessions"`
	Namespaces int    `json:"namespaces"`
	Disk       int64  `json:"disk"`
	Home       string `json:"home"`
	// Sockets is the socket directory; empty where there is none (Windows).
	Sockets string `json:"sockets"`
	// Rows are the sessions of the namespace asked about.
	Rows []StatusRow `json:"rows"`

	// ServerPID and ServerStarted are the server process's id and start time.
	ServerPID     int       `json:"serverPid,omitempty"`
	ServerStarted time.Time `json:"serverStarted"`

	// Shared and Remotes are the namespaces this server shares, and the remote
	// ones it has connected — never with their addresses.
	Shared  []StatusNamespace `json:"shared,omitempty"`
	Remotes []StatusNamespace `json:"remotes,omitempty"`
}

// StatusNamespace is a shared or remote namespace in /status.
type StatusNamespace struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	State string `json:"state,omitempty"`
	// Host, RTT and Path are a connected remote namespace's machine, the round
	// trip to it through the relay, and whether traffic goes "direct" or is
	// "relayed".
	Host string        `json:"host,omitempty"`
	RTT  time.Duration `json:"rtt,omitempty"`
	Path string        `json:"path,omitempty"`
}

// StatusRow is one session in the /status table.
type StatusRow struct {
	Session

	// Disk is what the session's directory holds: mostly its history log.
	Disk int64 `json:"disk"`
}

// Dirs is the directories the user of a machine goes to often, for the
// directory picker of a namespace that lives there. Every one is a directory
// on that machine, in that machine's form.
type Dirs struct {
	// Home is the user's home directory, shown as "~".
	Home string `json:"home"`
	// Recent is the directories sessions were started in lately, most recent
	// first, and Often what zoxide knows, most used first.
	Recent []string `json:"recent,omitempty"`
	Often  []string `json:"often,omitempty"`
}

// DirList is what one directory of a machine holds.
type DirList struct {
	// Path is the directory, absolute: a "~" asked for is the home directory.
	Path string `json:"path"`
	// Dirs is the names of its subdirectories, a link to a directory among
	// them, and Files of everything else.
	Dirs  []string `json:"dirs,omitempty"`
	Files []string `json:"files,omitempty"`
	// More says the directory holds more than is listed.
	More bool `json:"more,omitempty"`
}
