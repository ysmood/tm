//go:build unix

package worker_test

import (
	"net"
	"strings"
	"testing"
	"time"

	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/proto"
	"github.com/ysmood/tm/pkg/worker"
)

// startWorker runs a worker for a fresh session and returns it with the
// address clients attach on.
func startWorker(t *testing.T, id string) (got.G, *worker.Worker, string) {
	g, st, p := setupWorker(t)

	w, err := worker.Start(p, makeSession(g, st, id))
	g.E(err)
	g.Cleanup(func() { _ = w.Close() })

	return g, w, proto.SockAddr(p, id)
}

// attached is one test client attached to a worker.
type attached struct {
	nc net.Conn
	c  *proto.Conn
}

func attachClient(g got.G, addr string, cols, rows uint16) attached {
	nc, c := dialAttach(g, addr, proto.Attach{Cols: cols, Rows: rows})
	g.Cleanup(func() { _ = nc.Close() })

	return attached{nc: nc, c: c}
}

func (a attached) run(g got.G, cmd, want string) {
	g.Helper()
	g.E(a.c.Write(proto.MsgInput, []byte(cmd+"\n")))
	g.Desc("never saw %q", want).True(readUntil(a.nc, a.c, want))
}

// Several clients share one session: each sees all the output, and input from
// either reaches the same shell. Attaching doesn't displace anyone.
func TestClientsShareSession(t *testing.T) {
	g, _, addr := startWorker(t, "share")

	a := attachClient(g, addr, 80, 24)
	a.run(g, "echo A-$((1+1))", "A-2")

	b := attachClient(g, addr, 80, 24)
	b.run(g, "echo B-$((2+2))", "B-4")
	g.True(readUntil(a.nc, a.c, "B-4")) // a, still attached, sees b's command too

	a.run(g, "echo C-$((3+3))", "C-6")
	g.True(readUntil(b.nc, b.c, "C-6"))
}

// The most recently active client decides the session's size: attaching, then
// typing, takes it.
func TestSizeFollowsLatestClient(t *testing.T) {
	g, _, addr := startWorker(t, "size")

	a := attachClient(g, addr, 80, 24)
	a.run(g, "echo a-$((1+1))", "a-2") // a is attached before b is

	b := attachClient(g, addr, 100, 30)
	b.run(g, "echo $(stty size)-END", "30 100-END")
	a.run(g, "echo $(stty size)-END", "24 80-END")
}

// A switch request goes only to the client that typed last — its user ran the
// tm that asked — and the other client stays attached.
func TestSwitchGoesToLastInputClient(t *testing.T) {
	g, _, addr := startWorker(t, "sw")

	a := attachClient(g, addr, 80, 24)
	b := attachClient(g, addr, 80, 24)

	a.run(g, "echo first", "first")
	b.run(g, "echo second-$((1+1))", "second-2")

	ctl, err := proto.Dial(addr)
	g.E(err)

	g.E(proto.NewConn(ctl).Write(proto.MsgSwitch, proto.SwitchTarget{ID: "dest"}.Encode()))
	_ = ctl.Close()

	g.Eq(readSwitchTo(g, b.nc, b.c, 5*time.Second).ID, "dest")

	// a gets no switch: it keeps working in the session.
	a.run(g, "echo still-$((2+2))", "still-4")
}

// Detaching drops only that client; leaving the shell ends it for all.
func TestDetachAndExitWithTwoClients(t *testing.T) {
	g, w, addr := startWorker(t, "dx")

	a := attachClient(g, addr, 80, 24)
	b := attachClient(g, addr, 80, 24)

	a.run(g, "echo up", "up")
	g.E(a.c.Write(proto.MsgDetach, nil))

	b.run(g, "echo alone-$((1+1))", "alone-2")

	c := attachClient(g, addr, 80, 24)
	c.run(g, "exit", "exit")
	g.E(w.Wait())

	g.True(readExit(b.nc, b.c, readTimeout))
	g.True(readExit(c.nc, c.c, readTimeout))
}

// A client that stops reading while the session prints a lot falls behind
// without holding up the shell or the other client, and once it reads again it
// catches up with one Resync and a paint of the screen.
func TestSlowClientResyncs(t *testing.T) {
	g, _, addr := startWorker(t, "slow")

	fast := attachClient(g, addr, 80, 24)
	slow := attachClient(g, addr, 80, 24)

	// slow reads nothing until the flood is over; fast sees it all.
	fast.run(g, "yes flood-line | head -n 400000; echo DONE-$((6*7))", "DONE-42")

	resyncs := 0
	deadline := time.Now().Add(readTimeout)

	var acc strings.Builder

	for !strings.Contains(acc.String(), "DONE-42") {
		_ = slow.nc.SetReadDeadline(deadline)

		mt, payload, err := slow.c.Read()
		g.E(err)

		switch mt {
		case proto.MsgResync:
			resyncs++

			acc.Reset() // what came before the resync was cut short
		case proto.MsgOutput:
			acc.Write(payload)
		}
	}

	g.Eq(resyncs, 1)
}

// A client that drew over its screen asks for it again, and gets what one that
// fell behind gets: a Resync, then a paint of the screen as it is.
func TestClientAsksForRepaint(t *testing.T) {
	g, _, addr := startWorker(t, "repaint")

	a := attachClient(g, addr, 80, 24)
	a.run(g, "echo SHOWN-$((6*7))", "SHOWN-42")

	g.E(a.c.Write(proto.MsgRepaint, nil))

	resynced := false
	deadline := time.Now().Add(readTimeout)

	var acc strings.Builder

	for !resynced || !strings.Contains(acc.String(), "SHOWN-42") {
		_ = a.nc.SetReadDeadline(deadline)

		mt, payload, err := a.c.Read()
		g.E(err)

		switch mt {
		case proto.MsgResync:
			resynced = true

			acc.Reset()
		case proto.MsgOutput:
			acc.Write(payload)
		}
	}
}
