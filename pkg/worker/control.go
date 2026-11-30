package worker

import (
	"github.com/ysmood/tm/pkg/proto"
)

// control is the server's long-lived connection to this worker, opened with a
// Hello of kind proto.KindControl. It is how each side learns the other is gone:
// the worker sends Exit on it when its shell ends, and the server sends Bye
// before stopping on purpose — so a control connection that closes without a
// Bye means the server died, and the worker restarts it (see OnServerLost).
type control struct {
	conn *proto.Conn
	// bye records that the server said Bye before closing.
	bye bool
}

// OnServerLost sets what the worker does when its server goes away without
// saying Bye: the caller restarts the server, so a machine reached only through
// a shared namespace, with no local client to do it, gets its server back.
func (w *Worker) OnServerLost(fn func()) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.serverLost = fn
}

// serveControl takes over c, whose Hello (payload) the caller has read, as the
// server's control connection, replacing any earlier one — a restarted server
// opens a new one. It answers the Hello, then waits for the connection to end.
func (w *Worker) serveControl(c *proto.Conn, payload []byte) {
	h, err := proto.DecodeHello(payload)
	if err != nil {
		return
	}

	// The Welcome carries this worker's protocol whatever the server's, so a
	// server of another version reports the session incompatible.
	if c.Write(proto.MsgWelcome, proto.Welcome{Proto: proto.WorkerVersion}.Encode()) != nil ||
		h.Proto != proto.WorkerVersion || h.Kind != proto.KindControl {
		return
	}

	ctl := &control{conn: c}

	w.mu.Lock()
	if w.shuttingDown {
		w.mu.Unlock()

		return
	}

	if w.control != nil {
		_ = w.control.conn.Close()
	}

	w.control = ctl
	w.mu.Unlock()

	for {
		mt, _, err := c.Read()
		if err != nil {
			break
		}

		if mt == proto.MsgBye {
			w.mu.Lock()
			ctl.bye = true
			w.mu.Unlock()
		}
	}

	w.mu.Lock()

	lost := w.control == ctl && !ctl.bye && !w.shuttingDown
	if w.control == ctl {
		w.control = nil
	}

	fn := w.serverLost
	w.mu.Unlock()

	if lost && fn != nil {
		go fn()
	}
}

// exitControl tells the server, over the control connection, that the session
// is over. The caller holds w.mu.
func (w *Worker) exitControl() {
	if w.control == nil {
		return
	}

	_ = w.control.conn.Write(proto.MsgExit, nil)
	_ = w.control.conn.Close()
	w.control = nil
}
