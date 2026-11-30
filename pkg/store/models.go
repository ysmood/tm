package store

import "github.com/ysmood/tm/pkg/proto"

// AllNamespaces is the virtual namespace id that matches every local session.
const AllNamespaces = proto.AllNamespaces

// Session is the persisted metadata for one shell session. Volatile locations
// (socket, log) are derived from ID at runtime rather than stored, so the data
// stays valid if the storage root moves.
type Session = proto.Session

// Namespace is the persisted metadata for one namespace, local or remote.
type Namespace = proto.Namespace

// Remote locates a namespace hosted by another server.
type Remote = proto.Remote
