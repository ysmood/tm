package transport

import (
	"bytes"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/klauspost/compress/zstd"
)

const (
	// window is how far back the compressor looks for something to repeat. A
	// terminal repeats itself over the last screenful or so; a larger window
	// costs each stream megabytes and finds almost nothing more.
	window = 64 << 10
	// bulkWindow is the window of a stream that carries files (see
	// CompressWrites): what repeats in them — one file after another like it —
	// lies further back than a screenful.
	bulkWindow = 1 << 20
	// maxWindow is the largest window a peer's stream may ask a decoder for.
	maxWindow = 1 << 20

	// maxPending is how much may wait to be compressed before a write blocks: a
	// stream's writer must still feel a link that can't keep up, the way it does
	// on a plain connection, or nothing upstream would know to skip ahead.
	maxPending = 32 << 10
	// keepBuf is the largest buffer a stream keeps between batches; a larger one
	// — a replay, a history — is let go once it is sent.
	keepBuf = 64 << 10

	// drainTimeout bounds how long closing a stream waits for what was written
	// to it to be sent, so a peer that stopped reading can't hold up the close.
	drainTimeout = 2 * time.Second
)

// stream is a tunnel stream that can compress what it carries. It starts out
// plain, so the two ends can find out whether they speak the same protocol;
// CompressWrites and CompressReads turn it into two zstd streams, one each way,
// that last as long as the connection — each frame is compressed against what
// was sent before it, which is what makes a terminal's small, repetitive writes
// shrink.
//
// A compressed write returns once its bytes are queued. One goroutine
// compresses whatever is queued and sends it as a single block, so on an idle
// link a frame leaves at once, and on a busy one the frames that piled up
// behind a blocked send are compressed together, which shrinks them further.
// A send that fails is reported by the next write.
type stream struct {
	net.Conn

	// dec is set once the stream is compressed: reads then come through it.
	dec atomic.Pointer[zstd.Decoder]

	mu   sync.Mutex
	cond *sync.Cond
	// on is set once the stream is compressed: writes then go through pending.
	on bool
	// pending is what has been written and not yet taken to be sent.
	pending []byte
	// werr is the error that stopped the sender.
	werr   error
	closed bool
	// sent is closed once the sender has stopped: everything is sent, or it failed.
	sent chan struct{}
	// drain is drainTimeout, shortened by tests.
	drain time.Duration
}

func newStream(nc net.Conn) *stream {
	s := &stream{Conn: nc, sent: make(chan struct{}), drain: drainTimeout}
	s.cond = sync.NewCond(&s.mu)

	return s
}

// CompressReads decompresses what the stream receives from here on. The other
// end must start compressing at the same point in the stream, and no read may
// be under way. The codec works in the reader's goroutine and starts none of
// its own.
func (s *stream) CompressReads() error {
	dec, err := zstd.NewReader(s.Conn, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(maxWindow))
	if err != nil {
		return err
	}

	s.dec.CompareAndSwap(nil, dec)

	return nil
}

// CompressWrites compresses what is written to the stream from here on. The
// other end must start decompressing at the same point in the stream, and no
// write may be under way. bulk says the stream carries files rather than a
// terminal, and gets the window for them; the other end's decoder takes
// either, as the stream itself says which it is.
func (s *stream) CompressWrites(bulk bool) error {
	out := &bytes.Buffer{}

	size := window
	if bulk {
		size = bulkWindow
	}

	// No checksum: it would only be written when the stream ends, which this
	// one never does — it is cut off with its connection.
	enc, err := zstd.NewWriter(out,
		zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithWindowSize(size),
		zstd.WithEncoderConcurrency(1), zstd.WithEncoderCRC(false))
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.on || s.closed {
		return nil
	}

	s.on = true

	go s.send(enc, out)

	return nil
}

func (s *stream) Read(p []byte) (int, error) {
	dec := s.dec.Load()
	if dec == nil {
		return s.Conn.Read(p)
	}

	n, err := dec.Read(p)
	if errors.Is(err, io.ErrUnexpectedEOF) {
		// The zstd stream has no end of its own: the connection's is its end.
		err = io.EOF
	}

	return n, err
}

func (s *stream) Write(p []byte) (int, error) {
	s.mu.Lock()

	if !s.on {
		s.mu.Unlock()

		return s.Conn.Write(p)
	}

	defer s.mu.Unlock()

	for len(s.pending) >= maxPending && s.werr == nil && !s.closed {
		s.cond.Wait()
	}

	if s.werr != nil {
		return 0, s.werr
	}

	if s.closed {
		return 0, net.ErrClosed
	}

	s.pending = append(s.pending, p...)
	s.cond.Broadcast()

	return len(p), nil
}

// send compresses and sends what is written to the stream, a batch at a time,
// until the stream is closed and empty or a send fails.
func (s *stream) send(enc *zstd.Encoder, out *bytes.Buffer) {
	defer close(s.sent)

	var batch []byte

	for {
		s.mu.Lock()

		for len(s.pending) == 0 && !s.closed {
			s.cond.Wait()
		}

		if len(s.pending) == 0 {
			s.mu.Unlock()

			return
		}

		batch, s.pending = s.pending, batch[:0]
		s.cond.Broadcast() // there is room to write again
		s.mu.Unlock()

		out.Reset()

		_, err := enc.Write(batch)
		if err == nil {
			err = enc.Flush() // ends the block, so the other end can decode all of it
		}

		if err == nil {
			_, err = s.Conn.Write(out.Bytes())
		}

		if err != nil {
			s.mu.Lock()
			s.werr, s.pending = err, nil
			s.cond.Broadcast()
			s.mu.Unlock()

			return
		}

		if cap(batch) > keepBuf {
			batch = nil
		}

		if out.Cap() > keepBuf {
			*out = bytes.Buffer{}
		}
	}
}

// Close closes the stream once what was written to it has been sent, or
// drainTimeout has passed: a frame written just before a close — a Bye, an
// Exit — still reaches the other end.
func (s *stream) Close() error {
	s.mu.Lock()
	wait := s.on && !s.closed
	s.closed = true
	s.cond.Broadcast()
	s.mu.Unlock()

	if wait {
		t := time.NewTimer(s.drain)
		defer t.Stop()

		select {
		case <-s.sent:
		case <-t.C:
		}
	}

	return s.Conn.Close()
}
