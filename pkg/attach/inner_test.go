//go:build unix

package attach

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/proto"
)

// innerServer accepts one connection, consumes the Attach, says a tm runs
// inside the session, then echoes each Input back as Output — until an Input
// of "release", which says that tm has left.
func innerServer(g got.G, addr string) {
	ln, err := proto.Listen(addr)
	g.E(err)
	g.Cleanup(func() { _ = ln.Close() })

	go func() {
		conn, aerr := ln.Accept()
		if aerr != nil {
			return
		}

		c := proto.NewConn(conn)
		if mt, _, rerr := c.Read(); rerr != nil || mt != proto.MsgAttach {
			return
		}

		_ = c.Write(proto.MsgInnerTM, []byte{1})

		for {
			mt, payload, rerr := c.Read()
			if rerr != nil || mt == proto.MsgDetach {
				return
			}

			if mt != proto.MsgInput {
				continue
			}

			if string(payload) == "release" {
				_ = c.Write(proto.MsgInnerTM, []byte{0})
				_ = c.Write(proto.MsgOutput, []byte("released"))

				continue
			}

			_ = c.Write(proto.MsgOutput, payload)
		}
	}()
}

// While a tm runs inside the session, the menu key is that tm's: the relay
// passes it through as input instead of stopping for its own menu. Once the
// tm leaves, the key opens the relay's menu again.
func TestRelayPassesMenuKeyToInnerTM(t *testing.T) {
	g := got.T(t)
	g.PanicAfter(10 * time.Second)

	rt, err := os.MkdirTemp("/tmp", "tmin")
	g.E(err)
	g.Cleanup(func() { _ = os.RemoveAll(rt) })

	addr := filepath.Join(rt, "s.sock")
	innerServer(g, addr)

	inR, inW := io.Pipe()
	out := &safeBuf{}

	done := make(chan relayExit, 1)

	go func() {
		oc, _, rerr := runRelay(Options{}, inR, out, 0, false,
			sockDialer(func(string) string { return addr }), "", "x")
		done <- relayExit{outcome: oc, err: rerr}
	}()

	// The echo of a plain key means the inner-tm notice, sent before it, is in.
	_, err = inW.Write([]byte("a"))
	g.E(err)
	g.True(waitFor(func() bool { return strings.Contains(out.String(), "a") }, 5*time.Second))

	_, err = inW.Write([]byte{menuKey})
	g.E(err)
	g.True(waitFor(func() bool { return strings.ContainsRune(out.String(), menuKey) }, 5*time.Second))

	select {
	case <-done:
		g.Logf("the relay stopped for a menu key the inner tm owns")
		g.FailNow()
	default:
	}

	_, err = inW.Write([]byte("release"))
	g.E(err)
	g.True(waitFor(func() bool { return strings.Contains(out.String(), "released") }, 5*time.Second))

	_, err = inW.Write([]byte{menuKey})
	g.E(err)

	select {
	case res := <-done:
		g.E(res.err)
		g.Eq(res.outcome, OutcomeMenu)
	case <-time.After(5 * time.Second):
		g.Logf("relay did not return after the inner tm left")
		g.FailNow()
	}
}

// A relay nested in a session's shell never attaches that session: a switch to
// it ends the relay with OutcomeHost, for the caller to leave tm — which puts
// the terminal back in that session's shell.
func TestRelaySwitchToHostEnds(t *testing.T) {
	g := got.T(t)
	g.PanicAfter(10 * time.Second)

	rt, err := os.MkdirTemp("/tmp", "tmho")
	g.E(err)
	g.Cleanup(func() { _ = os.RemoveAll(rt) })

	addr := filepath.Join(rt, "s.sock")
	switchServer(g, addr, "host")

	inR, _ := io.Pipe()
	out := &safeBuf{}

	oc, _, err := runRelay(Options{Host: "host"}, inR, out, 0, false,
		sockDialer(func(string) string { return addr }), "", "x")
	g.E(err)
	g.Eq(oc, OutcomeHost)
}
