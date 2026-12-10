package worker

import (
	"sync"
	"time"

	"github.com/ysmood/tm/pkg/proto"
)

// maxQueued bounds the output waiting to be written to one client, in bytes.
// A client that falls further behind — a slow link, a suspended terminal — is
// resynced rather than allowed to hold up the shell or the other clients (see
// client.resync).
const maxQueued = 256 << 10

// maxLag bounds the output waiting to be written to one client by how long it
// has waited. The bytes alone let a slow link fall many seconds behind before
// they add up to maxQueued; a client this far behind while more output comes is
// resynced too, so what it shows — and an interrupt's effect on it — stays close
// to the session. It is long enough for a link to ride out a lost packet or two.
const maxLag = 500 * time.Millisecond

// exitGrace bounds how long a session's end waits for its clients to be told,
// so a client that stopped reading can't keep the worker alive.
const exitGrace = time.Second

// client is one attached terminal. Any number may be attached to a session at
// once: each gets every byte of output through its own queue and writer, so a
// slow one never blocks the shell or the others, and input from any of them goes
// to the same shell.
//
// Every field but conn is guarded by the worker's mutex.
type client struct {
	conn *proto.Conn
	// cols and rows are the client's terminal size; the most recently active
	// client's decides the session's (see Worker.activate).
	cols, rows int

	// q is the frames waiting to be written, oldest first, and queued the bytes
	// of the Output frames among them, which maxQueued bounds; maxLag bounds how
	// long the oldest of them has waited.
	q      []frame
	queued int
	// resync is set when the client fell behind and its queued output was
	// dropped: once it can be written to again, it gets a Resync frame and a
	// paint of the session's screen, and live output carries on from there. The
	// skipped output isn't lost — what scrolled off is in the history log.
	// Disconnecting it instead would loop on a slow link: reconnect, replay,
	// fall behind, and again.
	resync bool
	// closing asks the writer to write what is queued, then close the client.
	closing bool
	// gone tells the writer the client left: it stops at once.
	gone bool

	wake *sync.Cond // on the worker's mutex: the writer waits on it
	done chan struct{}
}

// frame is one queued frame. bounded frames count against maxQueued and
// maxLag; a replay or a control frame doesn't. at is when a bounded frame was
// queued.
type frame struct {
	t       proto.MsgType
	p       []byte
	bounded bool
	at      time.Time
}

// addClient registers a client attached on c with the given terminal size and
// starts its writer. The caller holds w.mu.
func (w *Worker) addClient(c *proto.Conn, cols, rows int) *client {
	cl := &client{conn: c, cols: cols, rows: rows, wake: sync.NewCond(&w.mu), done: make(chan struct{})}
	w.clients[cl] = struct{}{}

	go w.writeLoop(cl)

	return cl
}

// dropClient forgets a client that left (detached, or its stream ended) and
// stops its writer. The caller holds w.mu.
func (w *Worker) dropClient(cl *client) {
	delete(w.clients, cl)

	cl.gone = true
	cl.wake.Signal()

	if w.lastInput == cl {
		w.lastInput = nil
	}

	if w.sizer == cl {
		w.sizer = nil
	}
}

// send queues a frame for cl. The caller holds w.mu.
func (cl *client) send(t proto.MsgType, p []byte) {
	cl.q = append(cl.q, frame{t: t, p: p})
	cl.wake.Signal()
}

// sendOutput queues a stream of output for cl outside the bound, split into
// frames that fit the payload limit: a replay, which goes out whole. The caller
// holds w.mu.
func (cl *client) sendOutput(p []byte) {
	for len(p) > 0 {
		n := min(len(p), proto.MaxPayload)
		cl.q = append(cl.q, frame{t: proto.MsgOutput, p: p[:n]})
		p = p[n:]
	}

	cl.wake.Signal()
}

// output queues a chunk of live output for cl at time now, within the bounds.
// A client already behind skips it; one that falls behind now — too much is
// queued, or what is has waited too long — has its queued output dropped and is
// marked for a resync. Only new output finds a client behind: with none, what
// is queued is still the latest there is. The caller holds w.mu.
func (cl *client) output(p []byte, now time.Time) {
	if cl.resync || cl.gone {
		return
	}

	if cl.queued+len(p) > maxQueued || cl.lag(now) > maxLag {
		kept := cl.q[:0]

		for _, f := range cl.q {
			if !f.bounded {
				kept = append(kept, f)
			}
		}

		cl.q, cl.queued, cl.resync = kept, 0, true
		cl.wake.Signal()

		return
	}

	cl.q = append(cl.q, frame{t: proto.MsgOutput, p: p, bounded: true, at: now})
	cl.queued += len(p)
	cl.wake.Signal()
}

// lag is how long the oldest live output queued for cl has waited at time now:
// how far behind the session the client is. The caller holds w.mu.
func (cl *client) lag(now time.Time) time.Duration {
	// Whatever is ahead of the oldest live output — a replay, a control frame —
	// is a frame or two, so this stops almost at once.
	for _, f := range cl.q {
		if f.bounded {
			return now.Sub(f.at)
		}
	}

	return 0
}

// writeLoop writes cl's queue to it, one frame at a time, until the client
// leaves, fails a write, or — once its queue is empty — is closing.
func (w *Worker) writeLoop(cl *client) {
	defer close(cl.done)
	defer func() { _ = cl.conn.Close() }()

	w.mu.Lock()
	defer w.mu.Unlock()

	for {
		for len(cl.q) == 0 && !cl.resync && !cl.closing && !cl.gone {
			cl.wake.Wait()
		}

		if cl.gone {
			return
		}

		if cl.resync {
			// The client can be written to again: catch it up with a fresh paint.
			// Taken under the lock, like an attach's, so live output queued from
			// here on follows it exactly.
			cl.resync = false
			cl.send(proto.MsgResync, nil)
			cl.sendOutput(w.resyncStream())
		}

		if len(cl.q) == 0 {
			return // closing, with everything written
		}

		f := cl.q[0]
		cl.q = cl.q[1:]

		if f.bounded {
			cl.queued -= len(f.p)
		}

		w.mu.Unlock()

		err := cl.conn.Write(f.t, f.p)

		w.mu.Lock()

		if err != nil {
			if _, ok := w.clients[cl]; ok {
				w.dropClient(cl)
			}

			return
		}
	}
}

// resyncStream is what catches up a client that fell behind: a soft reset, then
// the screen painted from the top, over whatever the client still shows. The
// caller holds w.mu.
func (w *Worker) resyncStream() []byte {
	b := append([]byte{}, softReset...)
	b = append(b, "\x1b[H\x1b[J"...) // home, and clear what the client still shows

	return append(b, w.sb.Paint()...)
}

// activate makes cl the most recently active client — it typed, attached or
// resized — whose terminal size the session takes, the way tmux's
// window-size latest does: a full-screen app then redraws for it, and the
// other clients see output laid out for that size until they type. It reports
// whether the session was resized. The caller holds w.mu.
func (w *Worker) activate(cl *client) bool {
	w.sizer = cl

	return w.resizeTo(cl.cols, cl.rows)
}

// switchTarget is the client a switch request goes to: the one that sent the
// last input — its user typed the tm that asked — or, failing that, the most
// recently active one. The caller holds w.mu.
func (w *Worker) switchTarget() *client {
	if w.lastInput != nil {
		return w.lastInput
	}

	if w.sizer != nil {
		return w.sizer
	}

	for cl := range w.clients {
		return cl
	}

	return nil
}

// exitClients tells every client the session is over, then waits — at most
// exitGrace — for them to have been told. The caller does not hold w.mu.
func (w *Worker) exitClients() {
	w.mu.Lock()

	clients := make([]*client, 0, len(w.clients))

	for cl := range w.clients {
		cl.send(proto.MsgExit, nil)
		cl.closing = true
		cl.wake.Signal()
		clients = append(clients, cl)
		delete(w.clients, cl)
	}
	w.mu.Unlock()

	timer := time.NewTimer(exitGrace)
	defer timer.Stop()

	expired := false

	for _, cl := range clients {
		if !expired {
			select {
			case <-cl.done:
				continue
			case <-timer.C:
				expired = true
			}
		}

		_ = cl.conn.Close() // unblocks its writer
	}
}
