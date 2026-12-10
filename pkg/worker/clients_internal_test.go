package worker

// The bounds on a client's queue are a matter of timing, so their tests hand
// the queue its clock rather than wait on a real one.

import (
	"sync"
	"testing"
	"time"

	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/proto"
)

// queuedClient is a client with no writer: what is queued for it stays queued.
func queuedClient() *client {
	return &client{wake: sync.NewCond(&sync.Mutex{})}
}

// A client whose oldest queued output has waited longer than maxLag when more
// arrives is behind, however little is queued: the output is dropped for a
// resync.
func TestClientFallsBehindByTime(t *testing.T) {
	g := got.T(t)
	cl := queuedClient()
	start := time.Now()

	cl.output([]byte("a"), start)
	cl.output([]byte("b"), start.Add(maxLag)) // at the bound, not past it

	g.False(cl.resync)
	g.Eq(len(cl.q), 2)

	cl.output([]byte("c"), start.Add(maxLag+time.Millisecond))

	g.True(cl.resync)
	g.Eq(len(cl.q), 0)
	g.Eq(cl.queued, 0)

	// Until the writer resyncs it, the client skips what comes.
	cl.output([]byte("d"), start.Add(time.Hour))
	g.Eq(len(cl.q), 0)
}

// The lag is that of the oldest output still queued: a client being written to
// keeps up, however long output has been coming.
func TestClientKeepsUpWhileWritten(t *testing.T) {
	g := got.T(t)
	cl := queuedClient()
	start := time.Now()
	step := maxLag / 2

	for i := range 10 {
		cl.output([]byte("x"), start.Add(time.Duration(i)*step))

		if i > 0 {
			cl.q = cl.q[1:] // the writer took the frame before this one
			cl.queued--
		}
	}

	g.False(cl.resync)
	g.Eq(len(cl.q), 1)
}

// A replay and control frames don't count as output that waited, and stay
// queued when the output around them is dropped.
func TestClientLagSkipsUnboundedFrames(t *testing.T) {
	g := got.T(t)
	cl := queuedClient()
	start := time.Now()

	cl.sendOutput([]byte("replay"))
	g.Eq(cl.lag(start.Add(time.Hour)), time.Duration(0))

	cl.output([]byte("a"), start)
	cl.send(proto.MsgSwitchTo, nil)
	g.Eq(cl.lag(start.Add(maxLag)), maxLag)

	cl.output([]byte("b"), start.Add(2*maxLag))

	g.True(cl.resync)
	g.Eq(len(cl.q), 2)
	g.Eq(cl.q[0].p, []byte("replay"))
	g.Eq(cl.q[1].t, proto.MsgSwitchTo)
}
