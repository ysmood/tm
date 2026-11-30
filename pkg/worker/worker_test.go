//go:build unix

package worker_test

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/config"
	"github.com/ysmood/tm/pkg/worker"
	"github.com/ysmood/tm/pkg/proto"
	"github.com/ysmood/tm/pkg/store"
)

func setupWorker(t *testing.T) (got.G, *store.Store, config.Paths) {
	g := got.T(t)
	g.PanicAfter(15 * time.Second)
	// Sockets need a short path (sun_path limit), so keep Runtime under /tmp;
	// metadata/logs can live in the deeper test temp dir.
	rt, err := os.MkdirTemp("/tmp", "tmd")
	g.E(err)
	g.Cleanup(func() { _ = os.RemoveAll(rt) })

	p := config.Paths{Home: t.TempDir(), Runtime: rt}
	g.E(p.EnsureDirs())

	return g, store.New(p), p
}

// testNamespace is the namespace id the test sessions are filed under; which
// one does not matter to a worker.
const testNamespace = "default"

func makeSession(g got.G, st *store.Store, id string) store.Session {
	sess := store.Session{
		ID:        id,
		Name:      id,
		Namespace: testNamespace,
		Shell:     "/bin/sh",
		PID:       1,
		CreatedAt: time.Unix(1, 0),
	}
	g.E(st.SaveSession(sess))

	return sess
}

// dialAttach connects, sends an Attach, and returns the framed conn plus the raw
// net.Conn (for read deadlines).
func dialAttach(g got.G, addr string, att proto.Attach) (net.Conn, *proto.Conn) {
	nc, err := proto.Dial(addr)
	g.E(err)

	c := proto.NewConn(nc)
	g.E(c.Write(proto.MsgAttach, att.Encode()))

	return nc, c
}

// readTimeout bounds every wait for a worker's output. Generous, since the wait
// ends as soon as the bytes arrive.
const readTimeout = 10 * time.Second

// readUntil reports whether Output containing want arrives before an Exit/timeout.
func readUntil(nc net.Conn, c *proto.Conn, want string) bool {
	deadline := time.Now().Add(readTimeout)

	var acc strings.Builder

	for {
		_ = nc.SetReadDeadline(deadline)

		mt, payload, err := c.Read()
		if err != nil {
			return false
		}

		switch mt {
		case proto.MsgOutput:
			acc.Write(payload)

			if strings.Contains(acc.String(), want) {
				return true
			}
		case proto.MsgExit:
			return strings.Contains(acc.String(), want)
		}
	}
}

func TestAttachInputOutputAndExit(t *testing.T) {
	g, st, p := setupWorker(t)
	sess := makeSession(g, st, "echo1")

	d, err := worker.Start(p, sess)
	g.E(err)

	defer d.Close()

	nc, c := dialAttach(g, proto.SockAddr(p, sess.ID), proto.Attach{Cols: 80, Rows: 24})
	defer nc.Close()

	g.E(c.Write(proto.MsgInput, []byte("echo hello-tm\n")))
	found := readUntil(nc, c, "hello-tm")
	g.True(found)

	// Exiting the shell ends the session and removes its metadata.
	g.E(c.Write(proto.MsgInput, []byte("exit\n")))
	g.E(d.Wait())

	_, gerr := st.GetSession(sess.ID)
	g.Err(gerr)
}

// The worker exports the session id to its shell as config.EnvSession, so a tm
// launched inside the session can tell which session it is running in.
func TestSessionShellHasSessionEnv(t *testing.T) {
	g, st, p := setupWorker(t)
	sess := makeSession(g, st, "envid")

	d, err := worker.Start(p, sess)
	g.E(err)

	defer d.Close()

	nc, c := dialAttach(g, proto.SockAddr(p, sess.ID), proto.Attach{Cols: 80, Rows: 24})
	defer nc.Close()

	// The expanded value (ENVMARK-envid-END) appears only in the command's output,
	// not the terminal echo of the unexpanded command, so a match proves the shell
	// saw the variable set.
	g.E(c.Write(proto.MsgInput, []byte("echo ENVMARK-$"+config.EnvSession+"-END\n")))
	g.True(readUntil(nc, c, "ENVMARK-envid-END"))
}

// A MsgSwitch connection tells the worker to hand its attached client (the
// relay) to another session: the worker forwards it as MsgSwitchTo and does not
// displace the client.
func TestSwitchForwardedToClient(t *testing.T) {
	g, st, p := setupWorker(t)
	sess := makeSession(g, st, "swsrc")

	d, err := worker.Start(p, sess)
	g.E(err)

	defer d.Close()

	nc, c := dialAttach(g, proto.SockAddr(p, sess.ID), proto.Attach{Cols: 80, Rows: 24})
	defer nc.Close()

	// Make sure the client is fully registered and serving before switching, so
	// the forward has a client to target.
	g.E(c.Write(proto.MsgInput, []byte("echo ready-marker\n")))
	g.True(readUntil(nc, c, "ready-marker"))

	// A separate (non-attaching) connection requests the switch, then closes.
	ctl, derr := proto.Dial(proto.SockAddr(p, sess.ID))
	g.E(derr)

	cc := proto.NewConn(ctl)
	g.E(cc.Write(proto.MsgSwitch, proto.SwitchTarget{ID: "dest", Name: "dest name"}.Encode()))

	_ = ctl.Close()

	// The attached client receives the forwarded target (reading past any shell
	// startup output), proving it was not displaced.
	tgt := readSwitchTo(g, nc, c, 5*time.Second)
	g.Eq(tgt.ID, "dest")
	g.Eq(tgt.Name, "dest name")
}

// A MsgKill connection ends the session without attaching: the shell is
// terminated, the attached client is told the session is over (MsgExit), the
// session's metadata is removed, and the killer's connection closes only once
// teardown is done.
func TestKillSession(t *testing.T) {
	g, st, p := setupWorker(t)
	sess := makeSession(g, st, "kill1")

	d, err := worker.Start(p, sess)
	g.E(err)

	defer d.Close()

	nc, c := dialAttach(g, proto.SockAddr(p, sess.ID), proto.Attach{Cols: 80, Rows: 24})
	defer nc.Close()

	// Make sure the client is fully registered before the kill, so the MsgExit
	// notification has a client to reach.
	g.E(c.Write(proto.MsgInput, []byte("echo kill-ready\n")))
	g.True(readUntil(nc, c, "kill-ready"))

	// A separate (non-attaching) connection requests the kill, then blocks until
	// the worker closes it — the signal that teardown finished.
	ctl, derr := proto.Dial(proto.SockAddr(p, sess.ID))
	g.E(derr)

	defer ctl.Close()

	cc := proto.NewConn(ctl)
	g.E(cc.Write(proto.MsgKill, nil))

	_ = ctl.SetReadDeadline(time.Now().Add(readTimeout))
	_, _, rerr := cc.Read()
	g.Is(rerr, io.EOF) // not a timeout: the worker closed after tearing down

	g.E(d.Wait())

	// The attached client was told the session is over, not silently dropped.
	g.True(readExit(nc, c, 10*time.Second))

	// And the session's metadata is gone.
	_, gerr := st.GetSession(sess.ID)
	g.Err(gerr)
}

// A MsgClear connection wipes the session's recorded history without attaching
// or ending anything: the log file is truncated — so a later attach replays none
// of it (e.g. a secret echoed to the terminal) — while the shell keeps running.
// The requester's connection closes only once the wipe is done. While the wiped
// log is still empty, an attach that asked for a replay gets a dim hint instead
// of a blank screen (the shell prints its prompt only when asked, so there is no
// cursor or prompt to see); the hint retires as soon as new output is recorded,
// and a resume-style attach never shows it.
func TestClearHistory(t *testing.T) {
	g, st, p := setupWorker(t)
	sess := makeSession(g, st, "clear1")

	// Seed on-disk history from "before this worker" too, so the wipe is proven
	// against the whole log file, not just what this run appended.
	g.E(os.WriteFile(p.LogFile(sess.ID), []byte("SEEDED-SECRET\n"), 0o600))

	d, err := worker.Start(p, sess)
	g.E(err)

	defer d.Close()

	nc, c := dialAttach(g, proto.SockAddr(p, sess.ID), proto.Attach{Cols: 80, Rows: 24})
	defer nc.Close()

	// Produce live output; once it is read back it has been recorded (the worker
	// writes scrollback before forwarding to the client). Then let the session go
	// quiet, so the wipe below lands after everything it printed is in the log.
	g.E(c.Write(proto.MsgInput, []byte("echo LIVE-SECRET\n")))
	g.True(readUntil(nc, c, "LIVE-SECRET"))
	settle(nc, c)

	// A separate (non-attaching) connection requests the clear, then blocks until
	// the worker closes it — the signal that the wipe finished.
	ctl, derr := proto.Dial(proto.SockAddr(p, sess.ID))
	g.E(derr)

	defer ctl.Close()

	cc := proto.NewConn(ctl)
	g.E(cc.Write(proto.MsgClear, nil))

	_ = ctl.SetReadDeadline(time.Now().Add(readTimeout))
	_, _, rerr := cc.Read()
	g.Is(rerr, io.EOF) // not a timeout: the worker closed after clearing

	// The log file on disk holds neither the seeded nor the live secret.
	data, ferr := os.ReadFile(p.LogFile(sess.ID))
	g.E(ferr)
	g.True(!strings.Contains(string(data), "SEEDED-SECRET"))
	g.True(!strings.Contains(string(data), "LIVE-SECRET"))

	// A resume-style attach asked for no replay, so it gets no hint either: its
	// replay is empty.
	ncn, cn := dialAttach(g, proto.SockAddr(p, sess.ID), proto.Attach{Cols: 80, Rows: 24})
	defer ncn.Close()

	g.Eq(readReplay(g, ncn, cn), "")

	// A fresh full-history attach replays nothing of the past — only the dim
	// hint explaining the blank history...
	nc2, c2 := dialAttach(g, proto.SockAddr(p, sess.ID), proto.Attach{Replay: true, Cols: 80, Rows: 24})
	defer nc2.Close()

	hist := readReplay(g, nc2, c2)
	g.True(!strings.Contains(hist, "SEEDED-SECRET"))
	g.True(!strings.Contains(hist, "LIVE-SECRET"))
	g.Has(hist, "history cleared here")

	// ...and the session survived the wipe: the shell still answers.
	g.E(c2.Write(proto.MsgInput, []byte("echo still-alive\n")))
	g.True(readUntil(nc2, c2, "still-alive"))
	settle(nc2, c2)

	// With output recorded after the wipe there is real history to replay again,
	// so the hint retires.
	nc3, c3 := dialAttach(g, proto.SockAddr(p, sess.ID), proto.Attach{Replay: true, Cols: 80, Rows: 24})
	defer nc3.Close()

	hist = readReplay(g, nc3, c3)
	g.Has(hist, "still-alive")
	g.True(!strings.Contains(hist, "history cleared here"))
}

// replayQuiet is how long readReplay waits for another frame before calling the
// replay finished. The worker sends the window as one frame right after the
// attach and nothing marks its end, so the end of the replay is simply the point
// where the stream goes quiet — a session sitting at a prompt sends nothing on
// its own.
const (
	replayQuiet = 500 * time.Millisecond
	// replayWait bounds a whole readReplay, so a worker that never stops sending
	// fails the test instead of hanging it.
	replayWait = readTimeout
)

// readReplay accumulates an attach's replay: the Output frames that arrive
// before the stream goes quiet (see replayQuiet), bounded by replayWait overall.
// Call settle on the previous attachment first, or a session still printing will
// have its live output counted as replay.
func readReplay(g got.G, nc net.Conn, c *proto.Conn) string {
	g.Helper()

	deadline := time.Now().Add(replayWait)

	var hist strings.Builder

	for {
		next := time.Now().Add(replayQuiet)
		if next.After(deadline) {
			next = deadline
		}

		_ = nc.SetReadDeadline(next)

		mt, payload, err := c.Read()
		if err != nil {
			return hist.String() // quiet (or closed): the replay is over
		}

		if mt == proto.MsgOutput {
			hist.Write(payload)
		}
	}
}

// settle drains the attachment until the session stops producing output, so
// everything it printed is recorded before the test looks at the log or attaches
// again. readUntil returns on the first frame carrying its marker, which for a
// typed command is the tty's echo of the input — the shell's own output and the
// next prompt are still on their way, and would otherwise land on (and be
// mistaken for the replay of) whatever attaches next.
func settle(nc net.Conn, c *proto.Conn) {
	for {
		_ = nc.SetReadDeadline(time.Now().Add(replayQuiet))

		if _, _, err := c.Read(); err != nil {
			return
		}
	}
}

// An attach replays the session's last window of output; a resume-style attach
// (Replay off) replays nothing at all, since the screen it left is still up.
func TestAttachReplaysWindow(t *testing.T) {
	g, st, p := setupWorker(t)
	sess := makeSession(g, st, "window1")

	// Seed recorded history so the replay is non-empty.
	g.E(os.WriteFile(p.LogFile(sess.ID), []byte("SEEDED-HISTORY\n"), 0o600))

	d, err := worker.Start(p, sess)
	g.E(err)

	defer d.Close()

	nc, c := dialAttach(g, proto.SockAddr(p, sess.ID), proto.Attach{Replay: true, Cols: 80, Rows: 24})
	defer nc.Close()

	g.Has(readReplay(g, nc, c), "SEEDED-HISTORY")

	// The session is live after the replay: input echoes as ordinary output.
	g.E(c.Write(proto.MsgInput, []byte("echo live-after-replay\n")))
	g.True(readUntil(nc, c, "live-after-replay"))
	settle(nc, c)

	// A resume-style attach gets no replay: its screen never went away, so
	// redrawing the window would print a second copy of it.
	nc2, c2 := dialAttach(g, proto.SockAddr(p, sess.ID), proto.Attach{Cols: 80, Rows: 24})
	defer nc2.Close()

	g.Eq(readReplay(g, nc2, c2), "")
}

// A kill must end even a shell that traps SIGHUP and SIGTERM: closing the PTY
// only delivers SIGHUP to the foreground process group, and shutdown deletes
// the session's record — anything surviving the kill would live on as an orphan
// nothing tracks. The worker therefore SIGKILLs the shell's process group,
// which also sweeps up children that inherited the ignored SIGHUP (here a
// background sleep sharing the shell's group).
func TestKillSessionStubbornShell(t *testing.T) {
	g, st, p := setupWorker(t)

	// A "shell" that ignores the catchable termination signals, starts a child
	// that inherits those dispositions, and reports both pids.
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	script := filepath.Join(dir, "stubborn.sh")
	g.E(os.WriteFile(script, []byte(
		"#!/bin/sh\ntrap '' HUP TERM\nsleep 120 &\necho \"$$ $!\" > "+pidFile+"\nwait\n"), 0o700))

	sess := makeSession(g, st, "stub1")
	sess.Shell = script
	g.E(st.SaveSession(sess))

	d, err := worker.Start(p, sess)
	g.E(err)

	defer d.Close()

	pids := awaitPIDs(g, pidFile)
	g.Len(pids, 2) // the shell and its sleep

	ctl, derr := proto.Dial(proto.SockAddr(p, sess.ID))
	g.E(derr)

	defer ctl.Close()

	cc := proto.NewConn(ctl)
	g.E(cc.Write(proto.MsgKill, nil))

	_ = ctl.SetReadDeadline(time.Now().Add(readTimeout))
	_, _, rerr := cc.Read()
	g.Is(rerr, io.EOF) // teardown done

	g.E(d.Wait())

	// Both must be dead — polled, since the worker reaps the shell asynchronously.
	for _, pid := range pids {
		g.Desc("HUP/TERM-immune process %d must not outlive the kill", pid).
			True(awaitGone(pid, 10*time.Second))
	}
}

// awaitPIDs polls for the pid file the stubborn shell writes at startup and
// parses the space-separated pids in it.
func awaitPIDs(g got.G, path string) []int {
	deadline := time.Now().Add(readTimeout)

	for {
		if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
			pids := make([]int, 0, 2) // the file holds "$$ $!"

			for f := range strings.FieldsSeq(string(b)) {
				pid, perr := strconv.Atoi(f)
				g.E(perr)

				pids = append(pids, pid)
			}

			return pids
		}

		if time.Now().After(deadline) {
			g.Fatal("the shell never wrote its pids")
		}

		time.Sleep(20 * time.Millisecond)
	}
}

// awaitGone reports whether pid stops existing before the timeout. Signal 0
// probes existence; the pid lingers as a zombie until the worker reaps it, so
// existence is polled rather than checked once.
func awaitGone(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)

	for {
		if err := syscall.Kill(pid, 0); err != nil {
			return true
		}

		if time.Now().After(deadline) {
			return false
		}

		time.Sleep(20 * time.Millisecond)
	}
}

// readExit reads frames until a MsgExit arrives, reporting whether it did.
func readExit(nc net.Conn, c *proto.Conn, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)

	for {
		_ = nc.SetReadDeadline(deadline)

		mt, _, err := c.Read()
		if err != nil {
			return false
		}

		if mt == proto.MsgExit {
			return true
		}
	}
}

// readSwitchTo reads frames until a MsgSwitchTo arrives, skipping output frames.
func readSwitchTo(g got.G, nc net.Conn, c *proto.Conn, timeout time.Duration) proto.SwitchTarget {
	deadline := time.Now().Add(timeout)

	for {
		_ = nc.SetReadDeadline(deadline)

		mt, payload, err := c.Read()
		g.E(err)

		if mt == proto.MsgSwitchTo {
			tgt, derr := proto.DecodeSwitchTarget(payload)
			g.E(derr)

			return tgt
		}
	}
}

// A session with a huge log replays only its last window, so the replay stays a
// single frame well under proto.MaxPayload however long the session has run: the
// old output is on disk, not on the wire. An oversized frame would be rejected as
// "payload too large", drop the connection, and bounce the attach back to the
// menu — making a busy session impossible to enter.
func TestAttachHugeLogReplaysOnlyTheWindow(t *testing.T) {
	g, st, p := setupWorker(t)
	sess := makeSession(g, st, "bighist")

	// Seed a log far larger than a single frame: many lines of old output, then the
	// window the attach should actually see.
	const (
		oldMarker  = "OLD-BEYOND-THE-WINDOW"
		tailMarker = "TAIL-IN-THE-WINDOW"
	)

	seed := []byte(oldMarker + "\n" + strings.Repeat("filler\n", 2*proto.MaxPayload/7) + tailMarker + "\n")
	g.E(os.WriteFile(p.LogFile(sess.ID), seed, 0o600))

	d, err := worker.Start(p, sess)
	g.E(err)

	defer d.Close()

	nc, c := dialAttach(g, proto.SockAddr(p, sess.ID), proto.Attach{Replay: true, Cols: 80, Rows: 24})
	defer nc.Close()

	hist := readReplay(g, nc, c)
	g.Has(hist, tailMarker)
	g.True(!strings.Contains(hist, oldMarker)) // scrolled out of the window
	g.Lte(len(hist), proto.MaxPayload)
}

// Re-attaching into a session that is inside a full-screen app must hand the
// terminal back to the app, not leave it on the main screen where the app's
// incremental updates would paint garbage over the replayed history. The
// replay must land the main-screen history first, then re-enter the alt
// screen with the app's modes (hidden cursor, mouse reporting), and the
// worker must then make the app itself repaint — its screen content is
// deliberately not recorded — by delivering real size-change signals even
// though the attach size is unchanged (the repaint nudge).
func TestReattachRestoresFullScreenApp(t *testing.T) {
	g, st, p := setupWorker(t)
	sess := makeSession(g, st, "altapp")

	d, err := worker.Start(p, sess)
	g.E(err)

	defer d.Close()

	nc1, c1 := dialAttach(g, proto.SockAddr(p, sess.ID), proto.Attach{Cols: 80, Rows: 24})

	// Leave a marker in the main-screen history first.
	g.E(c1.Write(proto.MsgInput, []byte("echo HISTORY-MARK\n")))
	g.True(readUntil(nc1, c1, "HISTORY-MARK"))

	// A fake full-screen app: it enters the alt screen, hides the cursor, turns
	// on mouse reporting, and "repaints" whenever the window size changes. It
	// must run as its own foreground job (a script, not shell-prompt commands):
	// SIGWINCH goes to the PTY's foreground process group, which is where a real
	// TUI lives — a trap set in the interactive shell itself would never see it.
	// The repaint marker is emitted in two halves so no tty echo of the script's
	// text can ever match it.
	dir := t.TempDir()
	app := filepath.Join(dir, "fakeapp.sh")
	g.E(os.WriteFile(app, []byte("#!/bin/sh\n"+
		"printf '\\033[?1049h\\033[?25l\\033[?1002h\\033[?1006h'\n"+
		"trap 'printf RE; printf PAINTED' WINCH\n"+
		"while :; do sleep 1; done\n"), 0o700))

	g.E(c1.Write(proto.MsgInput, []byte(app+"\n")))
	g.True(readUntil(nc1, c1, "\x1b[?1049h")) // the app is up (raw toggle, not its echo)
	settle(nc1, c1)

	g.E(c1.Write(proto.MsgDetach, nil))
	nc1.Close()

	// Re-attach at the same size, so no natural SIGWINCH fires and only the
	// nudge can make the app repaint.
	nc2, c2 := dialAttach(g, proto.SockAddr(p, sess.ID), proto.Attach{Replay: true, Cols: 80, Rows: 24})
	defer nc2.Close()

	stream := readStreamUntil(nc2, c2, "REPAINTED")

	// History, then the alt-screen re-entry, then the app's nudged repaint.
	hist := strings.LastIndex(stream, "HISTORY-MARK")
	alt := strings.Index(stream, "\x1b[?1049h")
	paint := strings.Index(stream, "REPAINTED")
	g.Desc("replay: %q", stream).True(hist >= 0 && alt > hist && paint > alt)

	// The app's modes came back with the screen.
	g.Has(stream, "\x1b[?25l")
	g.Has(stream, "\x1b[?1002h")
	g.Has(stream, "\x1b[?1006h")

	settle(nc2, c2)

	// A resume-style attach (no replay — the screen is still up, e.g. the menu
	// just closed over it) must still nudge the app to repaint: the menu drew
	// over the app's screen and its teardown left a hole the app knows nothing
	// about. The resume itself stays replay-free.
	nc3, c3 := dialAttach(g, proto.SockAddr(p, sess.ID), proto.Attach{Cols: 80, Rows: 24})
	defer nc3.Close()

	stream = readStreamUntil(nc3, c3, "REPAINTED")
	g.Has(stream, "REPAINTED")
	g.True(!strings.Contains(stream, "\x1b[!p")) // no replay on a resume
}

// readStreamUntil accumulates Output frames until want appears (or the read
// times out), returning everything accumulated so far.
func readStreamUntil(nc net.Conn, c *proto.Conn, want string) string {
	deadline := time.Now().Add(readTimeout)

	var acc strings.Builder

	for {
		_ = nc.SetReadDeadline(deadline)

		mt, payload, err := c.Read()
		if err != nil {
			return acc.String()
		}

		if mt == proto.MsgOutput {
			acc.Write(payload)

			if strings.Contains(acc.String(), want) {
				return acc.String()
			}
		}
	}
}

func TestDetachThenReattach(t *testing.T) {
	g, st, p := setupWorker(t)
	sess := makeSession(g, st, "persist1")

	d, err := worker.Start(p, sess)
	g.E(err)

	defer d.Close()

	// First attach: produce a marker, then detach.
	nc1, c1 := dialAttach(g, proto.SockAddr(p, sess.ID), proto.Attach{Cols: 80, Rows: 24})
	g.E(c1.Write(proto.MsgInput, []byte("echo first-attach\n")))
	found := readUntil(nc1, c1, "first-attach")
	g.True(found)
	g.E(c1.Write(proto.MsgDetach, nil))
	nc1.Close()

	// Session still alive: reattach with full history and see the earlier marker.
	nc2, c2 := dialAttach(g, proto.SockAddr(p, sess.ID), proto.Attach{Replay: true, Cols: 80, Rows: 24})
	defer nc2.Close()

	found = readUntil(nc2, c2, "first-attach")
	g.True(found)
}

// A program redrawing a block in place — an inline TUI erasing its lines and
// moving the cursor up, frame after frame — leaves nothing in the log: the
// shadow screen sees the block repainted where it was, and nothing scrolled
// off. The screen itself, which /history pages after the log (MsgScreen),
// shows only the final frame.
func TestRedrawingProgramRecordsNothing(t *testing.T) {
	g, st, p := setupWorker(t)
	sess := makeSession(g, st, "redraw")

	d, err := worker.Start(p, sess)
	g.E(err)

	defer d.Close()

	nc, c := dialAttach(g, proto.SockAddr(p, sess.ID), proto.Attach{Cols: 80, Rows: 24})
	defer nc.Close()

	// The marker is printed in two halves so the tty's echo of the script's
	// path can't match it.
	app := filepath.Join(t.TempDir(), "inline.sh")
	g.E(os.WriteFile(app, []byte("#!/bin/sh\n"+
		"printf 'a\\nb\\nc'\n"+
		"i=0; while [ $i -lt 300 ]; do\n"+
		"  printf '\\033[2K\\033[1A\\033[2K\\033[1A\\033[2K\\033[Gframe %d\\nstatus\\nprompt' $i\n"+
		"  i=$((i+1))\n"+
		"done\n"+
		"printf '\\nDONE-%s\\n' MARK\n"), 0o700))

	g.E(c.Write(proto.MsgInput, []byte(app+"\n")))
	g.True(readUntil(nc, c, "DONE-MARK"))
	settle(nc, c)

	log, err := os.ReadFile(p.LogFile(sess.ID))
	g.E(err)
	g.Desc("log: %q", log).Len(log, 0)

	ctl, err := proto.Dial(proto.SockAddr(p, sess.ID))
	g.E(err)

	defer ctl.Close()

	cc := proto.NewConn(ctl)
	g.E(cc.Write(proto.MsgScreen, nil))

	screen := readReplay(g, ctl, cc) // reads until the worker closes the connection
	g.Has(screen, "frame 299\nstatus\nprompt\nDONE-MARK\n")
	g.False(strings.Contains(screen, "frame 298"))
}
