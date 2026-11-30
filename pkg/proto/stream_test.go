package proto_test

import (
	"errors"
	"net"
	"testing"
	"time"

	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/proto"
)

func pipe(g got.G) (*proto.Conn, *proto.Conn) {
	a, b := net.Pipe()
	ca, cb := proto.NewConn(a), proto.NewConn(b)

	g.Cleanup(func() { _ = ca.Close(); _ = cb.Close() })

	return ca, cb
}

func TestAttachCarriesSession(t *testing.T) {
	g := got.T(t)

	in := proto.Attach{NS: "ns-1", ID: "abc", Replay: true, Cols: 120, Rows: 40}
	out, err := proto.DecodeAttach(in.Encode())
	g.E(err)
	g.Eq(out, in)

	// An attach sent straight to a worker may leave the session off.
	short, err := proto.DecodeAttach(in.Encode()[:5])
	g.E(err)
	g.Eq(short, proto.Attach{Replay: true, Cols: 120, Rows: 40})

	_, err = proto.DecodeAttach(append(in.Encode()[:5], 0))
	g.Err(err)
}

func TestHelloRoundTrip(t *testing.T) {
	g := got.T(t)

	h, err := proto.DecodeHello(proto.Hello{Proto: 7, Kind: proto.KindAttach}.Encode())
	g.E(err)
	g.Eq(h, proto.Hello{Proto: 7, Kind: proto.KindAttach})

	w, err := proto.DecodeWelcome(proto.Welcome{Proto: 3, Host: "devbox"}.Encode())
	g.E(err)
	g.Eq(w, proto.Welcome{Proto: 3, Host: "devbox"})

	r, err := proto.DecodeRef(proto.Ref{NS: "n", ID: "i"}.Encode())
	g.E(err)
	g.Eq(r, proto.Ref{NS: "n", ID: "i"})

	_, err = proto.DecodeHello([]byte{1})
	g.Err(err)
}

// A matching Hello is welcomed with the acceptor's host.
func TestOpenAccept(t *testing.T) {
	g := got.T(t)
	client, server := pipe(g)

	done := make(chan proto.Hello, 1)

	go func() {
		h, err := proto.Accept(server, proto.Version, "devbox")
		g.E(err)

		done <- h
	}()

	w, err := proto.Open(client, proto.Hello{Proto: proto.Version, Kind: proto.KindRPC}, "server")
	g.E(err)
	g.Eq(w.Host, "devbox")
	g.Eq((<-done).Kind, proto.KindRPC)
}

// Different tm versions don't talk to each other: both ends refuse the
// mismatch, and the opener's error names both protocol numbers.
func TestOpenRefusesMismatch(t *testing.T) {
	g := got.T(t)
	client, server := pipe(g)

	acceptErr := make(chan error, 1)

	go func() {
		_, err := proto.Accept(server, proto.Version, "devbox")
		acceptErr <- err
	}()

	_, err := proto.Open(client, proto.Hello{Proto: proto.Version + 1, Kind: proto.KindRPC}, "server")

	var mismatch *proto.MismatchError
	g.True(errors.As(err, &mismatch))
	g.Has(err.Error(), "tm server --stop")
	g.Eq(mismatch.Theirs, proto.Version)

	g.True(errors.As(<-acceptErr, &mismatch))
}

// A peer that goes silent — crashed, or cut off with the stream left stalled —
// is noticed: the stream is closed once nothing has arrived for the timeout.
func TestKeepAliveClosesSilentStream(t *testing.T) {
	g := got.T(t)
	a, b := pipe(g)

	// b never reads, so a's pings stall; nothing ever arrives at a.
	_ = b

	a.KeepAlive(20*time.Millisecond, 100*time.Millisecond)

	select {
	case <-a.Closed():
	case <-time.After(5 * time.Second):
		g.Fail()
	}

	_, _, err := a.Read()
	g.Err(err)
}

// Two ends that both keep the stream alive keep it open while idle, and the
// pings never surface from Read.
func TestKeepAlivePingsKeepStreamOpen(t *testing.T) {
	g := got.T(t)
	a, b := pipe(g)

	a.KeepAlive(10*time.Millisecond, 80*time.Millisecond)
	b.KeepAlive(10*time.Millisecond, 80*time.Millisecond)

	got := make(chan proto.MsgType, 1)

	go func() {
		mt, _, err := b.Read()
		if err == nil {
			got <- mt
		}
	}()

	go func() {
		for {
			if _, _, err := a.Read(); err != nil {
				return
			}
		}
	}()

	time.Sleep(300 * time.Millisecond) // several timeouts' worth of idling

	select {
	case <-a.Closed():
		g.Fail()
	case <-b.Closed():
		g.Fail()
	default:
	}

	g.E(a.Write(proto.MsgOutput, []byte("x")))
	g.Eq(<-got, proto.MsgOutput) // the first frame Read returns is real output
}
