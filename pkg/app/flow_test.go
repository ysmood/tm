//go:build unix

package app_test

import (
	"strings"
	"testing"
	"time"

	"github.com/ysmood/tm/pkg/client"
	"github.com/ysmood/tm/pkg/proto"
)

// A terminal that doesn't show what it is sent — a slow link — is sent a
// window of a flood and no more, while one that keeps up goes on being sent it.
// The rest waits with the worker, which skips it: once the slow terminal
// catches up it gets the session's screen as it is now, not the megabytes that
// went by.
func TestTerminalBehindSkipsAFlood(t *testing.T) {
	e := setupTM(t)
	e.spawn("flood")

	floodSkipped(e, e.client(), e.ns, "flood")
}

// The same holds for a session on another machine: the acknowledgements cross
// the tunnel, and it is that machine's server that holds the flood back.
func TestRemoteTerminalBehindSkipsAFlood(t *testing.T) {
	a, b, addr := sharedPair(t)
	connect(a, b, addr)

	floodSkipped(b, b.client(), a.ns, "aaa")
}

// floodSkipped attaches two terminals to session id of namespace ns through c
// and floods the session: the one that shows what it is sent sees the flood,
// the one that doesn't is held at a window and then resynced.
func floodSkipped(e *tmEnv, c *client.Client, ns, id string) {
	e.Helper()

	slow, err := c.Attach(ns, id, proto.Attach{Cols: 80, Rows: 24})
	e.E(err)

	defer func() { _ = slow.Close() }()

	fast, err := c.Attach(ns, id, proto.Attach{Cols: 80, Rows: 24})
	e.E(err)

	defer func() { _ = fast.Close() }()

	// fast shows all it is sent, as it comes.
	shownAll := make(chan int, 1)

	go func() {
		var seen strings.Builder

		shown := 0

		for !strings.Contains(seen.String(), "DONE-42") {
			mt, p, err := fast.Read()
			if err != nil {
				break
			}

			if mt == proto.MsgOutput {
				shown += len(p)
				seen.Write(p[max(0, len(p)-64):])

				_ = fast.Write(proto.MsgAck, proto.EncodeAck(uint64(shown)))
			}
		}

		shownAll <- shown
	}()

	// About 2 MiB of output.
	e.E(fast.Write(proto.MsgInput, []byte("yes flood-line-$((6*7)) | head -n 150000; echo DONE-$((6*7))\n")))

	// slow shows nothing it reads, so what reaches it stops at about a window.
	behind := 0

	for {
		slow.SetReadDeadline(time.Now().Add(time.Second))

		mt, p, err := slow.Read()
		if err != nil {
			break
		}

		if mt == proto.MsgOutput {
			behind += len(p)
		}
	}

	slow.SetReadDeadline(time.Time{})

	e.Gt(behind, 0)
	e.Lt(behind, 3*proto.Window)
	e.Gt(<-shownAll, behind)

	// slow catches up: it is resynced, and lands on the screen the flood left.
	resynced := false

	var seen strings.Builder

	for !resynced || !strings.Contains(seen.String(), "DONE-42") {
		e.E(slow.Write(proto.MsgAck, proto.EncodeAck(uint64(behind))))

		mt, p, err := slow.Read()
		e.E(err)

		switch mt {
		case proto.MsgResync:
			resynced = true

			seen.Reset()
		case proto.MsgOutput:
			behind += len(p)
			seen.Write(p)
		}
	}

	e.Lt(behind, 6*proto.Window)
}
