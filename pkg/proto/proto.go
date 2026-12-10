// Package proto is the contract between tm's processes: length-prefixed, typed
// frames over any stream connection, the messages they carry, and the protocol
// numbers both ends check. The same framing carries every stream — a client's
// rpc, attach and history streams to its server, and the server's connections
// to its session workers.
package proto

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// MaxPayload caps a single frame's payload as a safety guard against corrupt
// or malicious length prefixes.
const MaxPayload = 1 << 20 // 1 MiB

// MsgType identifies a frame's kind.
type MsgType byte

const (
	// MsgAttach is the client's first frame: requested history + terminal size.
	MsgAttach MsgType = iota + 1
	// MsgInput carries raw keystrokes from client to worker.
	MsgInput
	// MsgResize carries a new terminal size from client to worker.
	MsgResize
	// MsgDetach asks the worker to drop this client (the session keeps running).
	MsgDetach
	// MsgOutput carries raw terminal output from worker to client.
	MsgOutput
	// MsgExit tells the attached client the session is over: its shell exited, so
	// the worker is tearing down. The client returns to tm's menu rather than
	// reporting anything about how the shell ended, so there is no payload.
	MsgExit
	// MsgSwitch asks the worker to hand its attached client (the relay) to another
	// session, so a tm running inside this session can move the terminal there
	// instead of nesting a new relay. The sender does not attach, so the current
	// client is not displaced. Payload is a SwitchTarget.
	MsgSwitch
	// MsgSwitchTo is the worker forwarding a switch request to its attached client:
	// re-attach to the carried SwitchTarget. Payload is a SwitchTarget.
	MsgSwitchTo
	// MsgKill asks the worker to end the session: terminate the shell, delete the
	// session's files, and exit. The sender does not attach; the worker closes the
	// connection once teardown is done, so the sender can block on a read to know
	// the session is gone. No payload.
	MsgKill
	// MsgClear asks the worker to wipe the session's recorded history: its log file
	// is truncated, so a later attach replays nothing of what came before (say, a
	// secret echoed to the terminal). The session keeps running. The sender does not
	// attach; the worker closes the connection once the wipe is done, so the sender
	// can block on a read to know it happened. No payload.
	MsgClear
	// MsgScreen asks the worker for what the session's main screen shows, rendered
	// as history text: the part of the session's history that has not scrolled
	// into its log yet. The sender does not attach; the worker replies with
	// Output frames and closes the connection, so the sender reads until EOF.
	MsgScreen
	// MsgHello opens every stream to a server, and the server's control
	// connection to a worker. Payload is a Hello.
	MsgHello
	// MsgWelcome is the reply to a Hello the other end accepts. Payload is a
	// Welcome.
	MsgWelcome
	// MsgError reports that a request on the stream failed; the sender closes
	// the stream after it. Payload is the message text.
	MsgError
	// MsgOK acknowledges that a stream's opening request (an attach, a history)
	// was accepted, so what follows is its content. No payload.
	MsgOK
	// MsgPing keeps an idle stream alive (see Conn.KeepAlive). No payload.
	MsgPing
	// MsgBye is sent just before a stream is closed on purpose. Payload is the
	// reason, one of the Bye* constants. A stream that ends without a Bye or an
	// Exit was lost: its peer crashed or the network dropped.
	MsgBye
	// MsgRequest is an rpc call. Payload is a JSON Request.
	MsgRequest
	// MsgReply answers an rpc call. Payload is a JSON Reply.
	MsgReply
	// MsgEvent is pushed on an rpc stream that subscribed. Payload is a JSON
	// Event.
	MsgEvent
	// MsgHistory opens a history stream: the session's log, then what its screen
	// shows, as Output frames, then the stream closes. Payload is a Ref.
	MsgHistory
	// MsgResync tells an attached client its output fell behind and was dropped:
	// it resets its terminal, and a paint of the session's screen follows. No
	// payload.
	MsgResync
	// MsgInnerTM tells an attached client whether a tm runs inside the
	// session's shell (payload 1) or has left it (0). While one does, the client
	// passes the menu key through to the session, so the menu that opens is the
	// innermost tm's. The server sends it.
	MsgInnerTM
)

// Attach is the payload of a MsgAttach frame: the session to attach to (its
// namespace and id) and the client's terminal size. Replay asks the worker to
// redraw the session's screen — a screenful of history above it, sized by Rows
// — before the live stream: what an attach or a switch wants, so the session's
// screen is there to look at. Resuming a session the terminal is still showing
// (esc out of the menu opened over it) clears it, since that screen never went
// away.
type Attach struct {
	NS     string
	ID     string
	Replay bool
	Cols   uint16
	Rows   uint16
}

// Encode serializes the Attach payload: the flags and size first, at fixed
// offsets, then the namespace and id, each length-prefixed.
func (a Attach) Encode() []byte {
	b := make([]byte, 5, 9+len(a.NS)+len(a.ID))
	if a.Replay {
		b[0] = 1
	}

	binary.BigEndian.PutUint16(b[1:], a.Cols)
	binary.BigEndian.PutUint16(b[3:], a.Rows)

	return Ref{NS: a.NS, ID: a.ID}.append(b)
}

// DecodeAttach parses an Attach payload. The namespace and id may be left off,
// for an attach sent straight to a worker, which serves only its own session.
func DecodeAttach(p []byte) (Attach, error) {
	if len(p) < 5 {
		return Attach{}, fmt.Errorf("proto: short attach payload: %d", len(p))
	}

	a := Attach{
		Replay: p[0] != 0,
		Cols:   binary.BigEndian.Uint16(p[1:]),
		Rows:   binary.BigEndian.Uint16(p[3:]),
	}

	if len(p) > 5 {
		ref, err := DecodeRef(p[5:])
		if err != nil {
			return Attach{}, err
		}

		a.NS, a.ID = ref.NS, ref.ID
	}

	return a, nil
}

// Resize is the payload of a MsgResize frame.
type Resize struct {
	Cols uint16
	Rows uint16
}

// Encode serializes the Resize payload.
func (r Resize) Encode() []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint16(b[0:], r.Cols)
	binary.BigEndian.PutUint16(b[2:], r.Rows)

	return b
}

// DecodeResize parses a Resize payload.
func DecodeResize(p []byte) (Resize, error) {
	if len(p) < 4 {
		return Resize{}, fmt.Errorf("proto: short resize payload: %d", len(p))
	}

	return Resize{
		Cols: binary.BigEndian.Uint16(p[0:]),
		Rows: binary.BigEndian.Uint16(p[2:]),
	}, nil
}

// SwitchTarget is the payload of MsgSwitch/MsgSwitchTo: the session to re-attach
// to — its namespace and id — and its display name (for the relay's status
// notice). The relay always replays the target's last window, so there is
// nothing to say about history.
type SwitchTarget struct {
	NS   string `json:"ns"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Encode serializes the SwitchTarget payload: the namespace and the id, each
// length-prefixed (as a Ref), then the name bytes, which take whatever is left
// (so the name may be empty).
func (s SwitchTarget) Encode() []byte {
	return append(Ref{NS: s.NS, ID: s.ID}.Encode(), s.Name...)
}

// DecodeSwitchTarget parses a SwitchTarget payload.
func DecodeSwitchTarget(p []byte) (SwitchTarget, error) {
	ns, rest, err := cutString(p)
	if err != nil {
		return SwitchTarget{}, err
	}

	id, rest, err := cutString(rest)
	if err != nil {
		return SwitchTarget{}, err
	}

	return SwitchTarget{NS: ns, ID: id, Name: string(rest)}, nil
}

// cutString reads one length-prefixed string off the front of p, returning it
// and what follows.
func cutString(p []byte) (string, []byte, error) {
	if len(p) < 2 {
		return "", nil, fmt.Errorf("proto: short payload: %d", len(p))
	}

	n := int(binary.BigEndian.Uint16(p))
	if len(p) < 2+n {
		return "", nil, fmt.Errorf("proto: short payload: %d", len(p))
	}

	return string(p[2 : 2+n]), p[2+n:], nil
}

// writeFrame writes one length-prefixed frame to w.
func writeFrame(w io.Writer, t MsgType, payload []byte) error {
	if len(payload) > MaxPayload {
		return fmt.Errorf("proto: payload too large: %d", len(payload))
	}

	var hdr [5]byte

	hdr[0] = byte(t)
	binary.BigEndian.PutUint32(hdr[1:], uint32(len(payload)))

	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}

	if len(payload) > 0 {
		if _, err := w.Write(payload); err != nil {
			return err
		}
	}

	return nil
}

// readFrame reads one length-prefixed frame from r.
func readFrame(r io.Reader) (MsgType, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}

	n := binary.BigEndian.Uint32(hdr[1:])
	if n > MaxPayload {
		return 0, nil, fmt.Errorf("proto: payload too large: %d", n)
	}

	if n == 0 {
		return MsgType(hdr[0]), nil, nil
	}

	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}

	return MsgType(hdr[0]), payload, nil
}

// maxOneWrite is the largest payload whose frame goes out as a single write,
// header and all, which is one system call on a socket and one flush on a
// compressed stream instead of two. It covers a worker's largest read of
// terminal output; a larger frame — a replay — is written in two.
const maxOneWrite = 32 << 10

// appendFrame appends one length-prefixed frame to b.
func appendFrame(b []byte, t MsgType, payload []byte) []byte {
	b = append(b, byte(t))
	b = binary.BigEndian.AppendUint32(b, uint32(len(payload)))

	return append(b, payload...)
}

// Conn is a framed connection. Writes are serialized so multiple goroutines may
// send frames concurrently; Read is expected to be driven by a single goroutine.
type Conn struct {
	rw io.ReadWriteCloser
	mu sync.Mutex
	// wbuf is where a small frame is put together to be written at once.
	wbuf []byte

	// lastRead and lastWrite are when a frame last arrived and was sent, in
	// UnixNano, for KeepAlive.
	lastRead  atomic.Int64
	lastWrite atomic.Int64
	// keepalive is set once KeepAlive runs: Read then swallows Ping frames.
	keepalive atomic.Bool
	// pinging is set while a Ping write is in flight.
	pinging atomic.Bool

	closeOnce sync.Once
	closed    chan struct{}
}

// NewConn wraps a stream connection.
func NewConn(rw io.ReadWriteCloser) *Conn {
	c := &Conn{rw: rw, closed: make(chan struct{})}
	now := time.Now().UnixNano()
	c.lastRead.Store(now)
	c.lastWrite.Store(now)

	return c
}

// Write sends one frame.
func (c *Conn) Write(t MsgType, payload []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	var err error

	if len(payload) <= maxOneWrite {
		c.wbuf = appendFrame(c.wbuf[:0], t, payload)
		_, err = c.rw.Write(c.wbuf)
	} else {
		err = writeFrame(c.rw, t, payload)
	}

	if err == nil {
		c.lastWrite.Store(time.Now().UnixNano())
	}

	return err
}

// WriteString sends one frame whose payload is s.
func (c *Conn) WriteString(t MsgType, s string) error { return c.Write(t, []byte(s)) }

// Read receives one frame. Once KeepAlive runs, Ping frames are consumed here
// rather than returned.
func (c *Conn) Read() (MsgType, []byte, error) {
	for {
		t, p, err := readFrame(c.rw)
		if err != nil {
			return t, p, err
		}

		c.lastRead.Store(time.Now().UnixNano())

		if t == MsgPing && c.keepalive.Load() {
			continue
		}

		return t, p, nil
	}
}

// compress compresses the stream from here on, when its connection can (a
// stream between machines: see transport). Open and Accept call it once both
// ends have agreed on the protocol, so the Hello and its answer stay plain and
// a tm of another version can still be told so.
func (c *Conn) compress() error {
	z, ok := c.rw.(interface{ Compress() error })
	if !ok {
		return nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	return z.Compress()
}

// Close closes the underlying connection. It is safe to call more than once.
func (c *Conn) Close() error {
	err := net.ErrClosed

	c.closeOnce.Do(func() {
		close(c.closed)
		err = c.rw.Close()
	})

	return err
}

// Closed is closed once Close has been called.
func (c *Conn) Closed() <-chan struct{} { return c.closed }

// SetReadDeadline sets the underlying connection's read deadline, when it has
// one, reporting whether it did.
func (c *Conn) SetReadDeadline(t time.Time) bool {
	d, ok := c.rw.(interface{ SetReadDeadline(t time.Time) error })
	if !ok {
		return false
	}

	return d.SetReadDeadline(t) == nil
}

// Keepalive timing for streams that cross a network (see Conn.KeepAlive).
const (
	// PingEvery is how long an end may go without sending before it sends a Ping.
	PingEvery = 10 * time.Second
	// PingTimeout is how long an end waits without receiving anything before it
	// takes its peer for dead and closes the stream.
	PingTimeout = 30 * time.Second
)

// KeepAlive keeps the stream alive from this end and notices when the peer is
// gone: it sends a Ping whenever nothing has been sent for every, and closes the
// connection once nothing has arrived for timeout. A peer that crashed or was cut
// off leaves the stream stalled rather than closed, and nothing else would tell.
// Ping frames from the peer are consumed by Read from then on. It runs until
// the connection is closed.
func (c *Conn) KeepAlive(every, timeout time.Duration) {
	if !c.keepalive.CompareAndSwap(false, true) {
		return
	}

	tick := min(every, timeout) / 4

	go func() {
		t := time.NewTicker(tick)
		defer t.Stop()

		for {
			select {
			case <-c.closed:
				return
			case now := <-t.C:
				if now.Sub(time.Unix(0, c.lastRead.Load())) > timeout {
					_ = c.Close()

					return
				}

				// The ping goes out on its own goroutine: a peer that stopped reading
				// leaves the write blocked once the buffers fill, and the watchdog must
				// still be here to time the stream out (which unblocks the write).
				if now.Sub(time.Unix(0, c.lastWrite.Load())) >= every && c.pinging.CompareAndSwap(false, true) {
					go func() {
						_ = c.Write(MsgPing, nil)
						c.pinging.Store(false)
					}()
				}
			}
		}
	}()
}
