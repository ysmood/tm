//go:build unix

package server

import (
	"net"
	"testing"
	"time"

	"github.com/ysmood/tm/pkg/proto"
)

// relayed is a terminal and a worker with ts's relay between them, each end a
// pipe the test holds: nothing moves unless the test reads it.
type relayed struct {
	*testServer

	term, worker     *proto.Conn
	termNC, workerNC net.Conn
}

func relay(t *testing.T) *relayed {
	ts := setupServer(t)

	termNC, c := net.Pipe()
	workerNC, wc := net.Pipe()

	r := &relayed{
		testServer: ts,
		term:       proto.NewConn(termNC), worker: proto.NewConn(workerNC),
		termNC: termNC, workerNC: workerNC,
	}

	done := make(chan struct{})

	go func() {
		defer close(done)

		sc := proto.NewConn(c)
		ts.srv.relayLocal(sc, proto.NewConn(wc), "s1", "")
		_ = sc.Close()
	}()

	ts.Cleanup(func() {
		_ = termNC.Close()
		_ = workerNC.Close()

		<-done
	})

	return r
}

// output has the worker print n chunks of size bytes each, as fast as the
// relay takes them.
func (r *relayed) output(n, size int) {
	go func() {
		for range n {
			if r.worker.Write(proto.MsgOutput, make([]byte, size)) != nil {
				return
			}
		}
	}()
}

// take reads n frames of output at the terminal.
func (r *relayed) take(n int) (bytes int) {
	r.Helper()

	for range n {
		mt, p, err := r.term.Read()
		r.E(err)
		r.Eq(mt, proto.MsgOutput)

		bytes += len(p)
	}

	return bytes
}

// held checks that nothing more reaches the terminal for now.
func (r *relayed) held() {
	r.Helper()

	_ = r.termNC.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	_, _, err := r.term.Read()
	_ = r.termNC.SetReadDeadline(time.Time{})

	r.Err(err)
}

// A terminal is sent a window of output and no more until it says how much of
// it has shown; the rest stays with the worker.
func TestTerminalBehindIsSentNoMore(t *testing.T) {
	r := relay(t)

	const chunk = proto.AckEvery

	r.output(64, chunk)

	shown := r.take(proto.Window / chunk)
	r.held()

	// Showing one more chunk's worth lets exactly one more through.
	r.E(r.term.Write(proto.MsgAck, proto.EncodeAck(chunk)))
	shown += r.take(1)
	r.held()

	// A count past what was sent opens the window no further than all of it.
	r.E(r.term.Write(proto.MsgAck, proto.EncodeAck(1<<40)))
	r.take(proto.Window / chunk)
	r.held()

	r.Eq(shown, proto.Window+chunk)
}

// While its window is shut a terminal still types and still hears from the
// server: input reaches the worker, without the acknowledgements and probes
// among it, and a probe comes straight back.
func TestTerminalBehindStillTypes(t *testing.T) {
	r := relay(t)

	r.output(64, proto.AckEvery)
	r.take(proto.Window / proto.AckEvery)
	r.held()

	r.E(r.term.Write(proto.MsgProbe, []byte("are you there")))

	mt, p, err := r.term.Read()
	r.E(err)
	r.Eq(mt, proto.MsgProbe)
	r.Eq(string(p), "are you there")

	r.E(r.term.Write(proto.MsgInput, []byte{3})) // Ctrl-C

	mt, p, err = r.worker.Read()
	r.E(err)
	r.Eq(mt, proto.MsgInput)
	r.Eq(p, []byte{3})
}

// A worker that takes no input — a program that reads none — doesn't stop its
// terminal's output: the acknowledgements behind the input are still read.
func TestInputHeldUpDoesNotStopOutput(t *testing.T) {
	r := relay(t)

	// Nothing reads the worker's end, so none of this is taken.
	for range 50 {
		r.E(r.term.Write(proto.MsgInput, []byte("typed at a program that isn't reading\n")))
	}

	const chunks = 4 * proto.Window / proto.AckEvery

	r.output(chunks, proto.AckEvery)

	shown := 0

	for range chunks {
		shown += r.take(1)
		r.E(r.term.Write(proto.MsgAck, proto.EncodeAck(uint64(shown))))
	}

	r.Eq(shown, 4*proto.Window)
}
