package attach

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/proto"
)

// quickStall is a stall's timing shortened for tests: any typing probes, and a
// probe unanswered for a moment is a stall.
var quickStall = stallTiming{after: 30 * time.Millisecond, tick: 5 * time.Millisecond, quiet: time.Nanosecond}

// stallServer is a session's server for one relay: it answers probes while
// answering is set, and records what the relay sends.
type stallServer struct {
	mu        sync.Mutex
	answering bool
	repaints  int
	conn      *proto.Conn
	ready     chan struct{}
}

func serveStall(g got.G) (*stallServer, string) {
	rt, err := os.MkdirTemp("/tmp", "tmst")
	g.E(err)
	g.Cleanup(func() { _ = os.RemoveAll(rt) })

	addr := filepath.Join(rt, "s.sock")

	ln, err := proto.Listen(addr)
	g.E(err)
	g.Cleanup(func() { _ = ln.Close() })

	s := &stallServer{answering: true, ready: make(chan struct{})}

	go func() {
		nc, err := ln.Accept()
		if err != nil {
			return
		}

		c := proto.NewConn(nc)
		if mt, _, err := c.Read(); err != nil || mt != proto.MsgAttach {
			return
		}

		s.mu.Lock()
		s.conn = c
		s.mu.Unlock()

		close(s.ready)

		for {
			mt, payload, err := c.Read()
			if err != nil {
				return
			}

			s.mu.Lock()

			switch mt {
			case proto.MsgProbe:
				if s.answering {
					_ = c.Write(proto.MsgProbe, payload)
				}
			case proto.MsgRepaint:
				s.repaints++
			}

			s.mu.Unlock()
		}
	}()

	return s, addr
}

func (s *stallServer) answer(on bool) {
	s.mu.Lock()
	s.answering = on
	s.mu.Unlock()
}

func (s *stallServer) repainted() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.repaints
}

func (s *stallServer) print(text string) {
	<-s.ready

	_ = s.conn.Write(proto.MsgOutput, []byte(text))
}

// stalledRelay runs a relay against a stall server and returns the server,
// what the relay drew, and where to type.
func stalledRelay(t *testing.T) (got.G, *stallServer, *safeBuf, io.Writer) {
	g := got.T(t)
	g.PanicAfter(20 * time.Second)

	srv, addr := serveStall(g)

	inR, inW := io.Pipe()
	out := &safeBuf{}

	done := make(chan struct{})

	go func() {
		defer close(done)

		_, _, _ = runRelay(Options{stall: quickStall}, inR, out, 0, false,
			sockDialer(func(string) string { return addr }), "", "x")
	}()

	g.Cleanup(func() {
		_ = inW.Close()

		<-done
	})

	return g, srv, out, inW
}

const stallText = "tm: no response for"

// Typing into a session that has stopped answering says so, over the corner of
// the screen; once the session is heard from again the label is blanked and
// the screen it covered asked for.
func TestStallIsShownAndCleared(t *testing.T) {
	g, srv, out, in := stalledRelay(t)

	srv.print("prompt$ ")
	g.True(waitFor(func() bool { return strings.Contains(out.String(), "prompt$ ") }, 5*time.Second))

	srv.answer(false)

	_, err := in.Write([]byte("l"))
	g.E(err)
	g.True(waitFor(func() bool { return strings.Contains(out.String(), stallText) }, 5*time.Second))
	g.Eq(srv.repainted(), 0)

	// The label is drawn from a saved cursor, which it puts back.
	drawn := out.String()

	_, label, found := strings.Cut(drawn, "\x1b7")
	g.True(found)
	g.Has(label, "\x1b[1;")
	g.True(strings.HasSuffix(label, "\x1b[0m\x1b8"))

	srv.print("ls")
	g.True(waitFor(func() bool { return srv.repainted() == 1 }, 5*time.Second))

	// The blank went out before the output that followed the stall.
	after := out.String()[len(drawn):]
	g.Has(after, strings.Repeat(" ", len(" "+stallText)))
	g.True(strings.HasSuffix(after, "ls"))
	g.Lt(strings.Index(after, "   "), strings.Index(after, "ls"))
}

// A session that answers is never called stalled, however long it has nothing
// to print.
func TestAnsweredProbeIsNoStall(t *testing.T) {
	g, srv, out, in := stalledRelay(t)

	srv.print("prompt$ ")
	g.True(waitFor(func() bool { return strings.Contains(out.String(), "prompt$ ") }, 5*time.Second))

	for range 5 {
		_, err := in.Write([]byte("x"))
		g.E(err)

		time.Sleep(2 * quickStall.after)
	}

	g.False(strings.Contains(out.String(), stallText))
	g.Eq(srv.repainted(), 0)
}

// Output that stopped inside an escape sequence or a character is left alone:
// a label there would be read as part of it.
func TestMidSequence(t *testing.T) {
	g := got.T(t)

	for _, whole := range []string{
		"", "plain text", "done\r\n", "\x1b[0m", "color \x1b[38;5;245mgrey", "\x1b]0;title\x07",
		"\x1b]8;;http://x\x1b\\link", "\x1b7", "\x1b(B", "wide \xe7\x95\x8c",
	} {
		g.Desc("%q", whole).False(midSequence([]byte(whole)))
	}

	for _, cut := range []string{
		"\x1b", "\x1b[", "\x1b[38;5", "\x1b]0;tit", "\x1b]8;;http://x", "\x1b(", "wide \xe7\x95",
	} {
		g.Desc("%q", cut).True(midSequence([]byte(cut)))
	}
}
