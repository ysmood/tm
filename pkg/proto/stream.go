package proto

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// Protocol numbers. Each end of a connection checks the other's exactly, and a
// mismatch is refused with a message saying so: different tm versions don't talk
// to each other.
const (
	// Version is the protocol a client and a server speak. 2 compresses the
	// streams between machines once they are open (see compressor); 3 has an
	// attached client acknowledge the output it shows (see MsgAck).
	Version = 3
	// WorkerVersion is the protocol a server and its session workers speak. It is
	// separate so an upgrade that changes only the client↔server protocol can
	// still take over the workers an older server started, shells and all.
	WorkerVersion = 1
)

// Stream kinds, named in the Hello that opens a stream.
const (
	// KindRPC is a long-lived stream of requests, replies and pushed events.
	KindRPC = "rpc"
	// KindAttach carries one attached terminal: an Attach frame, then the
	// session's input and output.
	KindAttach = "attach"
	// KindHistory carries one session's recorded history, then closes.
	KindHistory = "history"
	// KindControl is a server's long-lived connection to one of its workers.
	KindControl = "control"
	// KindCopy carries one file or folder to or from another machine (see
	// copy.go).
	KindCopy = "copy"
)

// Reasons a Bye gives for closing a stream on purpose.
const (
	// ByeStopping: the server is stopping (`tm server --stop`).
	ByeStopping = "stopping"
	// ByeRestarting: the server is restarting (`tm server --restart`, an
	// upgrade) and is back in a moment: the stream is lost rather than closed,
	// so a client reconnects the way it does after a crash.
	ByeRestarting = "restarting"
	// ByeRotated: the shared namespace's address was rotated.
	ByeRotated = "rotated"
	// ByeUnshared: the namespace stopped being shared.
	ByeUnshared = "unshared"
	// ByeNotLetIn: the machine opening a stream to a shared namespace wasn't let
	// in — it didn't connect while the namespace was letting one in.
	ByeNotLetIn = "not let in"
	// ByeRemoteStopped: the server of the remote namespace a stream was relayed
	// to stopped. A local server passes it on in place of that server's own
	// ByeStopping, which would otherwise read as its own.
	ByeRemoteStopped = "remote server stopped"
)

// Hello opens a stream: the protocol the opener speaks and the kind of stream.
type Hello struct {
	Proto int
	Kind  string
}

// Encode serializes the Hello payload: the protocol number, then the kind.
func (h Hello) Encode() []byte {
	return append(binary.BigEndian.AppendUint16(nil, uint16(h.Proto)), h.Kind...)
}

// DecodeHello parses a Hello payload.
func DecodeHello(p []byte) (Hello, error) {
	if len(p) < 2 {
		return Hello{}, fmt.Errorf("proto: short hello payload: %d", len(p))
	}

	return Hello{Proto: int(binary.BigEndian.Uint16(p)), Kind: string(p[2:])}, nil
}

// Welcome accepts a Hello: the protocol the acceptor speaks and the name of the
// machine it runs on.
type Welcome struct {
	Proto int
	Host  string
}

// Encode serializes the Welcome payload: the protocol number, then the host.
func (w Welcome) Encode() []byte {
	return append(binary.BigEndian.AppendUint16(nil, uint16(w.Proto)), w.Host...)
}

// DecodeWelcome parses a Welcome payload.
func DecodeWelcome(p []byte) (Welcome, error) {
	h, err := DecodeHello(p)

	return Welcome{Proto: h.Proto, Host: h.Kind}, err
}

// Ref names a session: its namespace and its id.
type Ref struct {
	NS string
	ID string
}

// Encode serializes the Ref payload: the namespace and the id, each
// length-prefixed.
func (r Ref) Encode() []byte { return r.append(nil) }

func (r Ref) append(b []byte) []byte {
	b = binary.BigEndian.AppendUint16(b, uint16(len(r.NS)))
	b = append(b, r.NS...)
	b = binary.BigEndian.AppendUint16(b, uint16(len(r.ID)))

	return append(b, r.ID...)
}

// DecodeRef parses a Ref payload.
func DecodeRef(p []byte) (Ref, error) {
	ns, rest, err := cutString(p)
	if err != nil {
		return Ref{}, err
	}

	id, _, err := cutString(rest)
	if err != nil {
		return Ref{}, err
	}

	return Ref{NS: ns, ID: id}, nil
}

// HistoryReq is the payload of a MsgHistory frame: the session whose history
// is wanted, and how much of it. With Tail set, only the last Tail bytes of
// the log are sent, from the start of a line, before what the screen shows:
// the recent end of a long history, for a link too slow to wait for all of it.
// The MsgOK that answers then carries HistoryPartial when the log is longer.
type HistoryReq struct {
	Ref

	Tail uint32
}

// HistoryPartial is the payload of the MsgOK answering a HistoryReq whose Tail
// left older history out.
const HistoryPartial = 1

// Encode serializes the HistoryReq payload: the Ref, then the tail when there
// is one.
func (h HistoryReq) Encode() []byte {
	b := h.Ref.Encode()
	if h.Tail > 0 {
		b = binary.BigEndian.AppendUint32(b, h.Tail)
	}

	return b
}

// DecodeHistoryReq parses a HistoryReq payload.
func DecodeHistoryReq(p []byte) (HistoryReq, error) {
	ns, rest, err := cutString(p)
	if err != nil {
		return HistoryReq{}, err
	}

	id, rest, err := cutString(rest)
	if err != nil {
		return HistoryReq{}, err
	}

	h := HistoryReq{NS: ns, ID: id}
	if len(rest) >= 4 {
		h.Tail = binary.BigEndian.Uint32(rest)
	}

	return h, nil
}

// MismatchError is a Hello refused for speaking another protocol.
type MismatchError struct {
	// Ours and Theirs are the two protocol numbers; Peer names the other end.
	Ours, Theirs int
	Peer         string
}

func (e *MismatchError) Error() string {
	return "the " + e.Peer + " speaks protocol " + strconv.Itoa(e.Theirs) +
		" and this tm speaks " + strconv.Itoa(e.Ours) +
		": they are different tm versions (run `tm server --stop`, then tm again)"
}

// RemoteError is a request the other end refused with a MsgError.
type RemoteError struct{ Msg string }

func (e *RemoteError) Error() string { return e.Msg }

// OutOfReach is what a switch is refused with when the terminal it would move
// came in through a shared namespace and the target lies outside it. The tm
// that asked then attaches the target itself, nested in its session, the way
// ssh runs a shell inside another.
const OutOfReach = "the terminal can't reach that session"

// IsOutOfReach reports whether err is a switch refused with OutOfReach.
func IsOutOfReach(err error) bool {
	var re *RemoteError

	return errors.As(err, &re) && re.Msg == OutOfReach
}

// ByeError is a stream the other end closed on purpose, with a Bye.
type ByeError struct{ Reason string }

func (e *ByeError) Error() string { return "closed by the server: " + e.Reason }

// HelloTimeout bounds the wait for a Welcome, so an end that accepts a
// connection but never answers can't hang the opener.
const HelloTimeout = 10 * time.Second

// Open sends a Hello on c and waits for the Welcome, returning it. A refusal
// comes back as a RemoteError, a protocol mismatch as a MismatchError, and a
// Bye as a ByeError. peer names the other end in errors ("server", "worker").
func Open(c *Conn, h Hello, peer string) (Welcome, error) {
	return open(c, h, peer, nil)
}

// OpenWith is Open with the stream's opening request — a frame of type t
// carrying payload — sent right behind the Hello, before the Welcome is back:
// one round trip to open a stream and ask for what it is for, where Open and a
// Write take two. An end that refuses the Hello never reads the request. The
// request waits in the connection while the Welcome comes back, so it must be
// one a socket's buffer holds: an attach, a history request.
func OpenWith(c *Conn, h Hello, peer string, t MsgType, payload []byte) (Welcome, error) {
	return open(c, h, peer, func() error { return c.Write(t, payload) })
}

// open is Open; request, when set, sends the stream's opening request behind
// the Hello. The opener's writes are compressed from the Hello on — the other
// end reads that far and then expects it — and its reads once the Welcome says
// the other end went along.
func open(c *Conn, h Hello, peer string, request func() error) (Welcome, error) {
	if err := c.Write(MsgHello, h.Encode()); err != nil {
		return Welcome{}, err
	}

	if request != nil {
		if err := c.compressWrites(h.Kind); err != nil {
			return Welcome{}, err
		}

		if err := request(); err != nil {
			return Welcome{}, err
		}
	}

	if c.SetReadDeadline(time.Now().Add(HelloTimeout)) {
		defer c.SetReadDeadline(time.Time{})
	}

	t, p, err := c.Read()
	if err != nil {
		return Welcome{}, err
	}

	switch t {
	case MsgWelcome:
		w, err := DecodeWelcome(p)
		if err != nil {
			return Welcome{}, err
		}

		if w.Proto != h.Proto {
			return Welcome{}, &MismatchError{Ours: h.Proto, Theirs: w.Proto, Peer: peer}
		}

		if request == nil {
			if err := c.compressWrites(h.Kind); err != nil {
				return Welcome{}, err
			}
		}

		return w, c.compressReads()
	case MsgError:
		return Welcome{}, &RemoteError{Msg: string(p)}
	case MsgBye:
		return Welcome{}, &ByeError{Reason: string(p)}
	}

	return Welcome{}, errors.New("proto: unexpected reply to hello: " + strconv.Itoa(int(t)))
}

// Accept reads the Hello that opens a stream on c and answers it: a Welcome
// naming host when it speaks version, otherwise an error, which is also
// returned.
func Accept(c *Conn, version int, host string) (Hello, error) {
	t, p, err := c.Read()
	if err != nil {
		return Hello{}, err
	}

	if t != MsgHello {
		return Hello{}, errors.New("proto: stream did not open with a hello")
	}

	h, err := DecodeHello(p)
	if err != nil {
		return Hello{}, err
	}

	// The Welcome goes out whatever the protocol, so the opener reports the
	// mismatch with both numbers; its own Open check refuses it.
	if err := c.Write(MsgWelcome, Welcome{Proto: version, Host: host}.Encode()); err != nil {
		return Hello{}, err
	}

	if h.Proto != version {
		return Hello{}, &MismatchError{Ours: version, Theirs: h.Proto, Peer: "client"}
	}

	if err := c.compressWrites(h.Kind); err != nil {
		return Hello{}, err
	}

	return h, c.compressReads()
}

// Refuse reads the Hello that opens a stream on c and answers it with a Bye
// giving reason, which the opener's Open returns as a ByeError.
func Refuse(c *Conn, reason string) error {
	if c.SetReadDeadline(time.Now().Add(HelloTimeout)) {
		defer c.SetReadDeadline(time.Time{})
	}

	t, _, err := c.Read()
	if err != nil {
		return err
	}

	if t != MsgHello {
		return errors.New("proto: stream did not open with a hello")
	}

	return c.WriteString(MsgBye, reason)
}

// ReadOK waits for the reply to a stream's opening request: MsgOK, or the
// MsgError (as a RemoteError) or Bye (as a ByeError) that refused it.
func ReadOK(c *Conn) error {
	_, err := ReadReply(c)

	return err
}

// ReadReply is ReadOK, returning what the MsgOK carried.
func ReadReply(c *Conn) ([]byte, error) {
	t, p, err := c.Read()
	if err != nil {
		return nil, err
	}

	switch t {
	case MsgOK:
		return p, nil
	case MsgError:
		return nil, &RemoteError{Msg: string(p)}
	case MsgBye:
		return nil, &ByeError{Reason: string(p)}
	}

	return nil, errors.New("proto: unexpected reply: " + strconv.Itoa(int(t)))
}
