package client

import (
	"testing"

	"github.com/ysmood/got"

	"github.com/ysmood/tm/pkg/proto"
)

// Change events coalesce — one pending is all a refetch needs — but a Bye is
// never lost behind one: it replaces it, so whoever reads learns the stream
// ended, and why.
func TestByeIsNeverDropped(t *testing.T) {
	g := got.T(t)

	c := &Client{events: make(chan proto.Event, 1)}

	c.push(proto.Event{Kind: proto.EventSessions})
	c.push(proto.Event{Kind: proto.EventNamespaces}) // coalesced into the pending one
	c.push(proto.Event{Kind: proto.EventBye, Reason: proto.ByeRotated})

	g.Eq(<-c.events, proto.Event{Kind: proto.EventBye, Reason: proto.ByeRotated})
	g.Len(c.events, 0)
}
