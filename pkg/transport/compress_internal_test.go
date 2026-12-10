package transport

// A stream's compression is seen on the wire under it, so these tests put a
// stream on a pipe they can watch.

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/proto"
)

// wire is the connection under a stream, recording what the stream sends on it.
type wire struct {
	net.Conn

	mu     sync.Mutex
	writes int
	sent   []byte
}

func (w *wire) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.writes++
	w.sent = append(w.sent, p...)
	w.mu.Unlock()

	return w.Conn.Write(p)
}

func (w *wire) seen() (writes int, sent []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()

	return w.writes, append([]byte(nil), w.sent...)
}

// streams returns the two ends of a stream, and the wire under the first.
func streams(t *testing.T) (got.G, *stream, *stream, *wire) {
	g := got.T(t)
	g.PanicAfter(30 * time.Second)

	x, y := net.Pipe()
	w := &wire{Conn: x}
	a, b := newStream(w), newStream(y)

	g.Cleanup(func() {
		_ = a.Conn.Close()
		_ = b.Conn.Close()
	})

	return g, a, b, w
}

// queued waits until n bytes wait to be sent on s.
func queued(g got.G, s *stream, n int) {
	g.Helper()

	for {
		s.mu.Lock()
		pending := len(s.pending)
		s.mu.Unlock()

		if pending >= n {
			return
		}

		time.Sleep(time.Millisecond)
	}
}

// The Hello and its answer cross the stream plain, so a tm of another version
// can read them; what follows is compressed, both ways.
func TestHandshakeTurnsCompressionOn(t *testing.T) {
	g, a, b, w := streams(t)
	client, server := proto.NewConn(a), proto.NewConn(b)

	go func() {
		if _, err := proto.Accept(server, proto.Version, "devbox"); err != nil {
			return
		}

		for {
			mt, p, err := server.Read()
			if err != nil {
				return
			}

			_ = server.Write(mt, p)
		}
	}()

	hello := proto.Hello{Proto: proto.Version, Kind: proto.KindAttach}

	_, err := proto.Open(client, hello, "server")
	g.E(err)

	_, sent := w.seen()
	g.Eq(sent, append([]byte{byte(proto.MsgHello), 0, 0, 0, byte(len(hello.Encode()))}, hello.Encode()...))

	screen := bytes.Repeat([]byte("\x1b[32mok\x1b[0m  \tgithub.com/ysmood/tm/pkg/worker\t0.41s\r\n"), 100)

	for range 20 {
		g.E(client.Write(proto.MsgOutput, screen))

		mt, p, err := client.Read()
		g.E(err)
		g.Eq(mt, proto.MsgOutput)
		g.True(bytes.Equal(p, screen))
	}

	_, all := w.seen()
	g.Lt(len(all)-len(sent), 20*len(screen)/20)
}

// A mismatch is told plain, and leaves the stream plain.
func TestMismatchStaysPlain(t *testing.T) {
	g, a, b, _ := streams(t)
	client, server := proto.NewConn(a), proto.NewConn(b)

	go func() { _, _ = proto.Accept(server, proto.Version, "devbox") }()

	_, err := proto.Open(client, proto.Hello{Proto: proto.Version + 1, Kind: proto.KindRPC}, "server")

	var mismatch *proto.MismatchError

	g.True(errors.As(err, &mismatch))
	g.Nil(a.dec.Load())
	g.Nil(b.dec.Load())
}

// Frames written while the link is busy leave together, as one block: far
// fewer sends than writes, and everything arrives in order.
func TestBacklogIsSentAsOneBatch(t *testing.T) {
	g, a, b, w := streams(t)

	g.E(a.CompressWrites(false))
	g.E(a.CompressReads())
	g.E(b.CompressWrites(false))
	g.E(b.CompressReads())

	const lines = 4000

	var want bytes.Buffer
	for i := range lines {
		fmt.Fprintf(&want, "line %d of the build's output\r\n", i)
	}

	done := make(chan error, 1)

	go func() {
		rest := want.Bytes()

		for len(rest) > 0 {
			n := bytes.IndexByte(rest, '\n') + 1

			if _, err := a.Write(rest[:n]); err != nil {
				done <- err

				return
			}

			rest = rest[n:]
		}

		done <- nil
	}()

	// Nothing reads the other end yet, so the first send blocks and the writer
	// fills what may wait behind it.
	queued(g, a, maxPending)

	all := make([]byte, want.Len())
	_, err := io.ReadFull(b, all)
	g.E(err)
	g.E(<-done)
	g.True(bytes.Equal(all, want.Bytes()))

	writes, sent := w.seen()
	g.Lt(writes, 40)
	g.Lt(len(sent), want.Len()/4)
}

// What was written before a close still arrives, and the stream then ends
// like any other.
func TestCloseSendsWhatWasWritten(t *testing.T) {
	g, a, b, _ := streams(t)

	g.E(a.CompressWrites(false))
	g.E(a.CompressReads())
	g.E(b.CompressWrites(false))
	g.E(b.CompressReads())

	go func() {
		_, _ = a.Write([]byte("bye"))
		_ = a.Close()
	}()

	all, err := io.ReadAll(b)
	g.E(err)
	g.Eq(string(all), "bye")
}

// A peer that stopped reading can't hold up a close, and a writer blocked on
// it is let go.
func TestCloseGivesUpOnAStalledPeer(t *testing.T) {
	g, a, _, _ := streams(t)

	a.drain = 20 * time.Millisecond
	g.E(a.CompressWrites(false))
	g.E(a.CompressReads())

	blocked := make(chan error, 1)

	go func() {
		for {
			if _, err := a.Write(make([]byte, maxPending)); err != nil {
				blocked <- err

				return
			}
		}
	}()

	queued(g, a, maxPending)

	_ = a.Close()

	g.Err(<-blocked)
}

// A send that failed is reported by the next write.
func TestWriteReportsAFailedSend(t *testing.T) {
	g, a, b, _ := streams(t)

	g.E(a.CompressWrites(false))
	g.E(a.CompressReads())
	g.E(b.Conn.Close())

	_, err := a.Write([]byte("into the void"))
	g.E(err)

	<-a.sent

	_, err = a.Write([]byte("again"))
	g.Err(err)
}

// A stream that carries files looks further back than one that carries a
// terminal: a file sent again, a few hundred kilobytes on, costs next to
// nothing on a copy stream, and all of itself on any other.
func TestCopyStreamLooksFurtherBack(t *testing.T) {
	file := make([]byte, 200<<10)
	_, _ = rand.Read(file)

	sentBy := func(kind string) int {
		g, a, b, w := streams(t)
		client, server := proto.NewConn(a), proto.NewConn(b)

		go func() {
			if _, err := proto.Accept(server, proto.Version, "devbox"); err != nil {
				return
			}

			for {
				if _, _, err := server.Read(); err != nil {
					return
				}
			}
		}()

		_, err := proto.Open(client, proto.Hello{Proto: proto.Version, Kind: kind}, "server")
		g.E(err)

		for range 2 {
			for rest := file; len(rest) > 0; rest = rest[min(len(rest), 32<<10):] {
				g.E(client.Write(proto.MsgData, rest[:min(len(rest), 32<<10)]))
			}
		}

		g.E(a.Close())

		_, sent := w.seen()

		return len(sent)
	}

	g := got.T(t)
	g.Gt(sentBy(proto.KindAttach), 2*len(file))
	g.Lt(sentBy(proto.KindCopy), len(file)+len(file)/4)
}
