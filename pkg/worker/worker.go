// Package worker implements a per-session background process: it owns the
// session's shell in a pseudo-terminal, records scrollback, and serves the
// connections its server opens over the session socket — a long-lived control
// connection, attach streams, and one-shot requests. Any number of clients may
// be attached to a session at once.
package worker

import (
	"bytes"
	"errors"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ysmood/tm/pkg/config"
	"github.com/ysmood/tm/pkg/lock"
	"github.com/ysmood/tm/pkg/proc"
	"github.com/ysmood/tm/pkg/proto"
	"github.com/ysmood/tm/pkg/pty"
	"github.com/ysmood/tm/pkg/store"
	"github.com/ysmood/tm/pkg/upgrade"
)

const (
	defaultCols = 80
	defaultRows = 24
	readBufSize = 32 * 1024

	// attachSockBuf is the send buffer of an attached client's socket.
	attachSockBuf = 16 << 10
)

// softReset is sent before a replay so the terminal starts from known state
// whatever it was doing before — say, still in another session's full-screen
// app: a VT soft terminal reset (DECSTR), plus clearing the keyboard protocols
// DECSTR does not cover (kitty flags, xterm modifyOtherKeys) — a stale protocol
// left on the terminal would re-encode keys, taking the relay's Ctrl-\ menu key
// with it. The screen's paint that follows re-arms them when the session's
// program has them on (see termModes).
var softReset = []byte("\x1b[!p\x1b[=0;1u\x1b[>4m")

// clearedHint is replayed in place of history when a cleared session is
// attached with nothing recorded since the wipe: the shell prints its prompt
// only when asked, so the replay would otherwise be blank — no prompt, no
// cursor — as if the attach hung. The dim line (the grey of the tm notices)
// explains the emptiness and how to get a prompt. It is served at attach time,
// not written to the log, so it never becomes part of the recorded history.
var clearedHint = []byte(
	"\x1b[38;5;245m[tm history cleared here - might need to press enter for a prompt]\x1b[0m\r\n")

// Worker owns one session's PTY and serves attach connections.
type Worker struct {
	paths config.Paths
	sess  store.Session
	pty   *pty.PTY
	sb    *scrollback
	ln    net.Listener
	lock  *os.File // held for the worker's lifetime; see lock.Hold

	mu sync.Mutex
	// clients is every attached client (see clients.go). sizer is the most
	// recently active one, whose terminal size the session has, and lastInput
	// the one that typed last, which a switch request goes to.
	clients   map[*client]struct{}
	sizer     *client
	lastInput *client
	// control is the server's control connection, or nil (see control.go);
	// serverLost is what to do when it is lost, and shuttingDown stops a new one
	// from being taken while the session ends.
	control      *control
	serverLost   func()
	shuttingDown bool
	// cleared records that the session's history was wiped (MsgClear), so an
	// attach that finds nothing to replay can say why instead of showing a blank
	// screen (see clearedHint). Never reset: it only matters while the scrollback
	// is still empty — any later output makes the replay non-empty again.
	cleared bool
	// cols/rows mirror the PTY's current size, so an attach can tell whether its
	// resize actually changed anything: an unchanged size delivers no SIGWINCH,
	// which is what decides whether a full-screen app needs the repaint nudge
	// (see nudgeRepaint), and the nudge can tell whether a real resize landed
	// mid-nudge and should win.
	cols, rows int
	// keepMu orders saving the screen against clearing it (see keep).
	keepMu sync.Mutex

	done chan struct{}
	once sync.Once
}

// Start opens the PTY running the session's shell and begins serving on the
// session socket. The PTY and accept loops run in background goroutines; use
// Wait to block until the shell exits.
func Start(p config.Paths, sess store.Session) (*Worker, error) {
	if err := p.EnsureDirs(); err != nil {
		return nil, err
	}

	// The session's log lives in the session's own directory, which normally
	// exists already (the store wrote the metadata there); create it anyway so a
	// worker started against a hand-made session still records its scrollback.
	if err := p.EnsureSessionDir(sess.ID); err != nil {
		return nil, err
	}

	// Taken before anything else, and before the caller records this process's
	// PID: a session with a recorded PID and a free lock is then known dead (see
	// lock.Probe), with no window where a live worker looks otherwise.
	lk, err := holdLock(p, sess.ID)
	if err != nil {
		return nil, err
	}

	sb, err := newScrollback(p.LogFile(sess.ID), defaultCols, defaultRows)
	if err != nil {
		_ = lk.Close()

		return nil, err
	}

	shell := sess.Shell
	if shell == "" {
		shell = proc.LoginShell()
	}

	tp, err := pty.Start(shell, nil, sessionEnv(sess), sess.Cwd, defaultCols, defaultRows)
	if err != nil {
		_ = sb.Close()
		_ = lk.Close()

		return nil, err
	}

	ln, err := proto.Listen(proto.SockAddr(p, sess.ID))
	if err != nil {
		_ = tp.Close()
		_ = sb.Close()
		_ = lk.Close()

		return nil, err
	}

	w := &Worker{
		paths:   p,
		sess:    sess,
		pty:     tp,
		sb:      sb,
		ln:      ln,
		lock:    lk,
		clients: map[*client]struct{}{},
		cols:    defaultCols,
		rows:    defaultRows,
		done:    make(chan struct{}),
	}
	go w.acceptLoop()
	go w.ptyLoop()
	go w.keep()

	return w, nil
}

// holdLock takes session id's worker lock, which this worker keeps until it
// exits.
func holdLock(p config.Paths, id string) (*os.File, error) {
	lk, err := lock.Hold(p.LockFile(id))
	if errors.Is(err, lock.ErrHeld) {
		return nil, errors.New("another worker already runs this session")
	}

	return lk, err
}

// ShellPID is the process id of the session's shell.
func (w *Worker) ShellPID() int { return w.pty.PID() }

// Wait blocks until the shell exits and cleanup has run.
func (w *Worker) Wait() error {
	<-w.done

	return nil
}

// Close forces the session to shut down, killing the shell outright. The kill
// (see killShell) is needed on top of shutdown's PTY close: closing the PTY
// only delivers SIGHUP to the foreground process group, which anything can trap
// or ignore — and since shutdown deletes the session's record, processes
// surviving it would live on as orphans nothing tracks. The natural-exit path
// (ptyLoop reaching shutdown) never signals, so background jobs meant to
// outlive their shell (nohup and the like) still can.
func (w *Worker) Close() error {
	killShell(w.pty)
	w.shutdown()

	return nil
}

// ptyLoop pumps PTY output to scrollback and every attached client until the
// shell exits. Each chunk reaches the screen and the clients' queues under one
// hold of w.mu, so an attach or a resync (which paint the screen under w.mu)
// sees every chunk either already on the screen it paints or still to come as
// live output — never both, which would apply a relative cursor move twice.
func (w *Worker) ptyLoop() {
	buf := make([]byte, readBufSize)

	for {
		n, err := w.pty.Read(buf)
		if n > 0 {
			chunk := buf[:n]

			w.mu.Lock()
			w.sb.Write(chunk)

			if len(w.clients) > 0 {
				// One copy, shared by every client's queue: buf is reused.
				out := append([]byte(nil), chunk...)
				now := time.Now()

				for cl := range w.clients {
					cl.output(out, now)
				}
			}
			w.mu.Unlock()
		}

		if err != nil {
			break
		}
	}

	_ = w.pty.Wait()
	w.shutdown()
}

func (w *Worker) acceptLoop() {
	for {
		conn, err := w.ln.Accept()
		if err != nil {
			return // listener closed during shutdown
		}

		go w.handleConn(conn)
	}
}

func (w *Worker) handleConn(nc net.Conn) {
	c := proto.NewConn(nc)
	defer func() { _ = c.Close() }()

	mt, payload, err := c.Read()
	if err != nil {
		return
	}

	// A MsgHello connection is the server's control connection (see control.go),
	// kept open for as long as both run.
	if mt == proto.MsgHello {
		w.serveControl(c, payload)

		return
	}

	if mt != proto.MsgAttach {
		w.serveRequest(c, mt, payload)

		return
	}

	att, err := proto.DecodeAttach(payload)
	if err != nil {
		return
	}

	// The relay at the other end may be a network away, past one or two servers
	// that only copy frames: the two ends keep the stream alive between them, so
	// each notices when the other is gone.
	c.KeepAlive(proto.PingEvery, proto.PingTimeout)

	// What a slow client can't take yet should wait in its queue, where it is
	// timed and can be skipped (see client.output), not in the socket on the way
	// to the server, which on Linux holds a couple of hundred kilobytes.
	if b, ok := nc.(interface{ SetWriteBuffer(n int) error }); ok {
		_ = b.SetWriteBuffer(attachSockBuf)
	}

	cl := w.register(c, att)

	w.serveInput(cl)

	w.mu.Lock()
	if _, ok := w.clients[cl]; ok {
		w.dropClient(cl)
	}
	w.mu.Unlock()
}

// serveRequest serves a one-shot request, whose first frame (mt, payload) the
// caller has read. The caller closes c afterwards, which is how the requester
// learns the request was carried out.
func (w *Worker) serveRequest(c *proto.Conn, mt proto.MsgType, payload []byte) {
	switch mt {
	case proto.MsgSwitch:
		// A control request from a tm running inside this session: forward it to
		// the attached relay, without attaching (so the current client is not
		// displaced).
		w.forwardSwitch(payload)
	case proto.MsgKill:
		// End the session without attaching: shutdown terminates the shell, tells
		// any attached client the session is over, and removes the session's
		// files. It runs synchronously here, so the close of this connection tells
		// the killer that teardown is done.
		_ = w.Close()
	case proto.MsgScreen:
		// What the session's main screen shows, as history text, so /history can
		// page it after the log (which holds only what has scrolled off).
		w.mu.Lock()
		snap := w.sb.Snapshot()
		w.mu.Unlock()

		sendFrames(c, snap)
	case proto.MsgClear:
		// Wipe the session's recorded history — its log file — without attaching,
		// so a later attach replays none of it. The session and any attached client
		// run on undisturbed.
		w.clearHistory()

		w.mu.Lock()
		w.cleared = true
		w.mu.Unlock()
	}
}

// forwardSwitch relays a switch request to the attached client whose user asked
// for it (see switchTarget), telling it to re-attach to another session. The
// others stay. It is best-effort: with no client attached there is nothing to
// hand over.
func (w *Worker) forwardSwitch(payload []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if cl := w.switchTarget(); cl != nil {
		cl.send(proto.MsgSwitchTo, payload)
	}
}

// register adds c as a client and queues the replay of the session's screen
// for it under the lock, so live output can't land ahead of it — including the
// repaint a resize provokes from a running full-screen app, which is why the
// resize also happens under the lock. Attaching makes the client the most
// recently active one, so the session takes its size; the clients already
// attached stay.
func (w *Worker) register(c *proto.Conn, att proto.Attach) *client {
	w.mu.Lock()
	defer w.mu.Unlock()

	cl := w.addClient(c, int(att.Cols), int(att.Rows))
	resized := w.activate(cl)

	// Resuming a session whose screen is still up replays nothing; the menu may
	// just have closed over it, though, so the repaint decision below applies
	// either way.
	if att.Replay {
		cl.sendOutput(w.replayStream(int(att.Rows)))
	}

	// The session is inside a full-screen app. The replay painted its screen as
	// the shadow terminal last saw it, but only the app itself can rebuild it
	// faithfully — and a closing menu may have left a hole in it. A size change
	// above already made it repaint; an attach at the same size delivered no
	// SIGWINCH, so nudge one out of it. The queue order guarantees the repaint
	// reaches the client after the replay.
	if w.sb.Alt() && !resized {
		go w.nudgeRepaint(w.cols, w.rows)
	}

	return cl
}

// resizeTo applies an attach's terminal size to the session when it is valid and
// actually different, reporting whether a resize happened. The caller holds
// w.mu.
func (w *Worker) resizeTo(cols, rows int) bool {
	if cols <= 0 || rows <= 0 || (cols == w.cols && rows == w.rows) {
		return false
	}

	w.applySize(cols, rows)

	return true
}

// applySize resizes the shadow screen, then the PTY. In that order, the screen
// is already at the new size when the program's redraw for it arrives. The
// caller holds w.mu.
func (w *Worker) applySize(cols, rows int) {
	w.sb.Resize(cols, rows)
	_ = w.pty.Resize(cols, rows)
	w.cols, w.rows = cols, rows
}

// replayStream assembles what a replaying attach sends: a soft reset, the log's
// last screenful of lines — so the client's own scrollback has the history just
// above — then the screen itself (see screen.paint), which leaves the client
// showing exactly what the session's terminal would, cursor and modes included.
// The log holds clean text and color, so the history carries no probes to answer
// and no clears to re-run; it only needs its bare newlines turned back into CRLF
// for a terminal in raw mode. When a wipe left nothing to show, the replay
// explains the blank screen instead (see clearedHint). The caller holds w.mu.
func (w *Worker) replayStream(rows int) []byte {
	if rows <= 0 {
		rows = w.rows
	}

	hist := w.sb.History(rows)

	b := append([]byte{}, softReset...)

	if len(hist) == 0 && w.cleared && w.sb.Blank() && !w.sb.Alt() {
		return append(b, clearedHint...)
	}

	b = append(b, crlf(hist)...)
	if len(hist) > 0 && hist[len(hist)-1] != '\n' {
		b = append(b, "\r\n"...) // the log ends mid-line: its rest is the screen's first row
	}

	return append(b, w.sb.Paint()...)
}

// sendFrames writes p to c as Output frames, split so each fits a frame's
// payload limit, reporting whether every write succeeded. The caller holds w.mu,
// so no live output can land between the frames.
func sendFrames(c *proto.Conn, p []byte) bool {
	for len(p) > 0 {
		n := min(len(p), proto.MaxPayload)
		if c.Write(proto.MsgOutput, p[:n]) != nil {
			return false
		}

		p = p[n:]
	}

	return true
}

// repaintDelay separates the repaint nudge's two resizes. Back-to-back they
// could collapse into one event for a busy app — signals coalesce, so it would
// wake once, read the (already restored) size, see nothing changed, and skip
// the repaint. The gap gives it time to observe the shrunken size first.
const repaintDelay = 50 * time.Millisecond

// nudgeRepaint makes the full-screen app the session is inside repaint its
// screen, by shrinking the PTY one row and restoring it: two genuine size
// changes, each delivering a real resize event (SIGWINCH on Unix, a console
// resize on ConPTY), which every full-screen app answers with a full redraw.
// The app cannot be told to repaint any other way — there is no standard
// "repaint" signal, and apps checking that the size actually changed ignore
// same-size events. Each step yields to any real resize that lands mid-nudge
// (see setSize), so a client resizing during the nudge wins.
func (w *Worker) nudgeRepaint(cols, rows int) {
	nudgeCols, nudgeRows := cols, rows-1
	if rows <= 1 {
		nudgeCols, nudgeRows = cols+1, rows
	}

	if !w.setSize(nudgeCols, nudgeRows, cols, rows) {
		return
	}

	time.Sleep(repaintDelay)

	w.setSize(cols, rows, nudgeCols, nudgeRows)
}

// setSize resizes the PTY to cols×rows provided its size is still
// fromCols×fromRows, reporting whether it did. The guard keeps a stale nudge
// step from stomping a real resize that landed in between. It is the nudge's
// resize, so it leaves the shadow screen alone: the client's terminal never
// changed size, and the app's final repaint is for the size it is restored to.
func (w *Worker) setSize(cols, rows, fromCols, fromRows int) bool {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.cols != fromCols || w.rows != fromRows {
		return false
	}

	_ = w.pty.Resize(cols, rows)
	w.cols, w.rows = cols, rows

	return true
}

// crlf turns the log's bare newlines back into CRLF, so a replay lands each line
// at column 0 on a terminal in raw mode (where a lone LF only moves down). The
// log has no carriage returns of its own, so this can't double up an existing
// one.
func crlf(p []byte) []byte {
	return bytes.ReplaceAll(p, []byte("\n"), []byte("\r\n"))
}

// serveInput processes a client's frames until it detaches, its stream fails,
// or EOF. Typing or resizing makes it the most recently active client, whose
// size the session takes.
func (w *Worker) serveInput(cl *client) {
	for {
		mt, payload, err := cl.conn.Read()
		if err != nil {
			return
		}

		switch mt {
		case proto.MsgInput:
			w.mu.Lock()
			w.lastInput = cl

			if w.sizer != cl {
				w.activate(cl)
			}
			w.mu.Unlock()

			_, _ = w.pty.Write(payload)
		case proto.MsgResize:
			if r, derr := proto.DecodeResize(payload); derr == nil {
				w.mu.Lock()
				cl.cols, cl.rows = int(r.Cols), int(r.Rows)
				w.activate(cl)
				w.mu.Unlock()
			}
		case proto.MsgRepaint:
			// The client drew over its screen (see proto.MsgRepaint): paint it
			// again, the way a client that fell behind is caught up.
			w.mu.Lock()
			cl.resync = true
			cl.wake.Signal()
			w.mu.Unlock()
		case proto.MsgDetach:
			return
		}
	}
}

// shutdown runs exactly once: tells the attached clients the session is over,
// closes resources, removes the session's files, and unblocks Wait.
func (w *Worker) shutdown() {
	w.once.Do(func() {
		w.mu.Lock()
		w.shuttingDown = true
		w.mu.Unlock()

		w.exitClients()

		_ = w.ln.Close()
		_ = w.pty.Close()
		_ = w.sb.Close()
		_ = store.New(w.paths).DeleteSession(w.sess.ID)

		// After the delete, so a server refetching on the Exit no longer lists
		// the session.
		w.mu.Lock()
		w.exitControl()
		w.mu.Unlock()

		_ = w.lock.Close() // after the delete, so the session never looks dead while listed
		close(w.done)
	})
}

// replacedEnv names the variables sessionEnv sets itself, so what the worker
// inherited doesn't come along: tm's own (see config.EnvSession), the terminal
// program, and the tmux tm may have been started in.
//
// Like tmux, which sets TERM_PROGRAM=tmux in its panes, a session reports
// TERM_PROGRAM=tm: what runs in it talks to tm's screen, not to the terminal
// tm was started in. That is also what keeps macOS's /etc/zshrc and
// /etc/bashrc from loading Terminal.app's script (/etc/zshrc_$TERM_PROGRAM),
// which would save and restore that tab's state from every session started
// in it, overwriting each other's. Unlike tmux, tm has no TMUX of its own to
// put in place of an outer one's, so that is dropped: tmux run in a session
// is not nested in it.
var replacedEnv = []string{
	config.EnvSession, config.EnvNamespace,
	"TERM_PROGRAM", "TERM_PROGRAM_VERSION",
	"TMUX", "TMUX_PANE",
}

// termProgramVersion is TERM_PROGRAM_VERSION in a session: tm's version
// without the "v", as tmux puts its own.
var termProgramVersion = strings.TrimPrefix(upgrade.Describe(), "v")

// sessionEnv returns the environment for the session's shell: the worker's
// environment with TERM ensured, TERM_PROGRAM set to tm (see replacedEnv),
// config.EnvSession set to the session id and config.EnvNamespace set to the
// session's namespace, so a tm launched inside the session knows which session
// and namespace it is in. Any of those inherited from an outer session is
// dropped and replaced, so a nested session reports its own identity and
// namespace rather than a stale inherited one.
func sessionEnv(sess store.Session) []string {
	out := make([]string, 0, len(os.Environ())+5)
	hasTerm := false

	for _, e := range os.Environ() {
		if name, _, _ := strings.Cut(e, "="); slices.Contains(replacedEnv, name) {
			continue // replaced below, so nesting reports the innermost session
		}

		if strings.HasPrefix(e, "TERM=") {
			hasTerm = true
		}

		out = append(out, e)
	}

	if !hasTerm {
		out = append(out, "TERM=xterm-256color")
	}

	out = append(out, "TERM_PROGRAM=tm", "TERM_PROGRAM_VERSION="+termProgramVersion)

	out = append(out, config.EnvSession+"="+sess.ID)
	if sess.Namespace != "" {
		out = append(out, config.EnvNamespace+"="+sess.Namespace)
	}

	return out
}
