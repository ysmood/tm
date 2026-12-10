package server

import (
	"sync"

	"github.com/ysmood/tm/pkg/proto"
)

// maxQueuedInput bounds the input waiting for a worker, in bytes: past it the
// terminal's stream is no longer read.
const maxQueuedInput = 1 << 20

// window is the flow control of one attached terminal (see proto.MsgAck): how
// much output it has been sent, and how much of that it says it has shown.
type window struct {
	mu          sync.Mutex
	cond        *sync.Cond
	sent, acked uint64
	closed      bool
}

func newWindow() *window {
	w := &window{}
	w.cond = sync.NewCond(&w.mu)

	return w
}

// wait blocks while the terminal is a window behind, reporting false once the
// terminal is gone.
func (w *window) wait() bool {
	w.mu.Lock()
	defer w.mu.Unlock()

	for w.sent-w.acked >= proto.Window && !w.closed {
		w.cond.Wait()
	}

	return !w.closed
}

// add notes n more bytes of output sent to the terminal.
func (w *window) add(n int) {
	w.mu.Lock()
	w.sent += uint64(n)
	w.mu.Unlock()
}

// ack notes that the terminal has shown total bytes of output so far.
func (w *window) ack(total uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()

	// Never back, and never past what was sent: a count can't be trusted to
	// open the window further than it goes.
	if total = min(total, w.sent); total > w.acked {
		w.acked = total
		w.cond.Broadcast()
	}
}

// close lets go of whoever waits: the terminal is gone.
func (w *window) close() {
	w.mu.Lock()
	w.closed = true
	w.cond.Broadcast()
	w.mu.Unlock()
}

// inputQueue is what a terminal sent that its session's worker hasn't taken
// yet. The terminal's stream carries its acknowledgements and probes among its
// input, so it must be read even while the worker takes none — a program that
// doesn't read what is typed at it — or the terminal's output would stop with
// its input.
type inputQueue struct {
	mu     sync.Mutex
	cond   *sync.Cond
	frames []inputFrame
	size   int
	closed bool
}

type inputFrame struct {
	t proto.MsgType
	p []byte
}

func newInputQueue() *inputQueue {
	q := &inputQueue{}
	q.cond = sync.NewCond(&q.mu)

	return q
}

// put queues a frame, waiting for room once maxQueuedInput is queued. It
// reports false once the queue is closed.
func (q *inputQueue) put(t proto.MsgType, p []byte) bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	for q.size >= maxQueuedInput && !q.closed {
		q.cond.Wait()
	}

	if q.closed {
		return false
	}

	q.frames = append(q.frames, inputFrame{t, p})
	q.size += len(p)
	q.cond.Broadcast()

	return true
}

// get takes the oldest frame, waiting for one. It reports false once the queue
// is closed and empty.
func (q *inputQueue) get() (inputFrame, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()

	for len(q.frames) == 0 && !q.closed {
		q.cond.Wait()
	}

	if len(q.frames) == 0 {
		return inputFrame{}, false
	}

	f := q.frames[0]
	q.frames[0] = inputFrame{}
	q.frames = q.frames[1:]
	q.size -= len(f.p)
	q.cond.Broadcast()

	return f, true
}

// close ends the queue: what is queued can still be taken, nothing more put.
func (q *inputQueue) close() {
	q.mu.Lock()
	q.closed = true
	q.cond.Broadcast()
	q.mu.Unlock()
}
