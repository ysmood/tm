package attach

import (
	"sync/atomic"

	"github.com/ysmood/tm/pkg/proto"
)

// acker tells the session's server how much output this terminal has shown
// (see proto.MsgAck), every proto.AckEvery bytes of it. The acknowledgements
// leave on a goroutine of their own: the stream they go out on is the one input
// goes out on, and output must go on being shown while that one is held up.
type acker struct {
	c     *proto.Conn
	total atomic.Uint64
	// sent is the total last acknowledged. Only shown touches it.
	sent uint64
	// wake holds at most one signal: an acknowledgement carries the latest
	// total, so the ones it overtook needn't be sent.
	wake chan struct{}
	done chan struct{}
}

func newAcker(c *proto.Conn) *acker {
	a := &acker{c: c, wake: make(chan struct{}, 1), done: make(chan struct{})}

	go a.run()

	return a
}

// shown notes n more bytes of output written to the terminal.
func (a *acker) shown(n int) {
	total := a.total.Add(uint64(n))
	if total-a.sent < proto.AckEvery {
		return
	}

	a.sent = total

	select {
	case a.wake <- struct{}{}:
	default:
	}
}

func (a *acker) run() {
	for {
		select {
		case <-a.wake:
			if a.c.Write(proto.MsgAck, proto.EncodeAck(a.total.Load())) != nil {
				return
			}
		case <-a.done:
			return
		}
	}
}

func (a *acker) stop() { close(a.done) }
