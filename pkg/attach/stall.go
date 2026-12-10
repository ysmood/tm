package attach

import (
	"bytes"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/ysmood/tm/pkg/proto"
)

// stallTiming is when a stream counts as stalled. The zero value is the
// timing tm runs with; tests shorten it.
type stallTiming struct {
	// after is how long a probe may go unanswered before the terminal says so.
	after time.Duration
	// tick is how often the stream is looked at.
	tick time.Duration
	// quiet is how long the stream must have been silent for typing to probe
	// it: one that is carrying frames needs no asking.
	quiet time.Duration
}

func (t stallTiming) orDefault() stallTiming {
	if t == (stallTiming{}) {
		return stallTiming{after: 3 * time.Second, tick: 500 * time.Millisecond, quiet: time.Second}
	}

	return t
}

// tailKept is how much of the output's end is kept to tell whether it stopped
// inside an escape sequence (see midSequence).
const tailKept = 256

// stallWatch tells the user when the session has stopped answering, so a
// frozen screen reads as the network's doing rather than the program's. A
// stream with nothing to say is silent too, so silence alone means little:
// typing into a quiet stream sends a probe along (proto.MsgProbe), which the
// session's server sends straight back, and it is a probe left unanswered that
// marks a stall. A stream on which not even the worker's keepalive arrives is
// stalled without asking.
//
// The stall is shown as a label over the top right corner of the screen,
// counting the seconds. The relay keeps no copy of the screen to put back what
// the label covered, so once the stream is heard from again it blanks the
// label and asks the worker to paint the screen afresh (proto.MsgRepaint).
type stallWatch struct {
	c   *proto.Conn
	out io.Writer
	// mu is the relay's lock on the terminal: held for every write to it, so a
	// label never lands in the middle of the session's output.
	mu     *sync.Mutex
	timing stallTiming

	// probeAt is when the probe not yet known to be answered was sent, in
	// UnixNano; 0 before the first.
	probeAt atomic.Int64

	// The rest is guarded by mu. width is the label on screen's, 0 for none;
	// secs the count it shows; tail the end of the output written so far.
	width int
	secs  int
	tail  []byte

	stop, done chan struct{}
}

func newStallWatch(c *proto.Conn, out io.Writer, mu *sync.Mutex, timing stallTiming) *stallWatch {
	w := &stallWatch{
		c: c, out: out, mu: mu, timing: timing.orDefault(),
		stop: make(chan struct{}), done: make(chan struct{}),
	}

	go w.run()

	return w
}

func (w *stallWatch) run() {
	defer close(w.done)

	t := time.NewTicker(w.timing.tick)
	defer t.Stop()

	for {
		select {
		case <-w.stop:
			return
		case now := <-t.C:
			w.check(now)
		}
	}
}

// typed notes that input was just sent: a stream that has been quiet is asked
// whether it is still there, unless it was asked already and hasn't answered.
func (w *stallWatch) typed() {
	now, last := time.Now(), w.c.LastRead()

	if p := w.probeAt.Load(); p != 0 && last.UnixNano() < p {
		return
	}

	if now.Sub(last) < w.timing.quiet {
		return
	}

	w.probeAt.Store(now.UnixNano())

	_ = w.c.Write(proto.MsgProbe, nil)
}

// since reports whether the stream is stalled at time now, and since when.
func (w *stallWatch) since(now time.Time) (time.Time, bool) {
	last := w.c.LastRead()

	if p := w.probeAt.Load(); p != 0 && last.UnixNano() < p && now.Sub(time.Unix(0, p)) > w.timing.after {
		return time.Unix(0, p), true
	}

	// The worker sends a Ping when it has nothing else to send; one that is
	// half an interval late, and then some, isn't coming.
	if now.Sub(last) > proto.PingEvery*3/2+w.timing.after {
		return last, true
	}

	return time.Time{}, false
}

// check draws the label when the stream is stalled, or takes it down when it
// no longer is.
func (w *stallWatch) check(now time.Time) {
	since, stalled := w.since(now)

	w.mu.Lock()

	if !stalled {
		cleared := w.clear()
		w.mu.Unlock()

		if cleared {
			_ = w.c.Write(proto.MsgRepaint, nil)
		}

		return
	}

	defer w.mu.Unlock()

	secs := int(now.Sub(since) / time.Second)
	if (w.width > 0 && secs == w.secs) || midSequence(w.tail) {
		return
	}

	text := " tm: no response for " + strconv.Itoa(secs) + "s "

	w.blank() // a shorter count leaves none of the longer one behind
	_, _ = w.out.Write(stallLabel("\x1b[0;7m"+text, len(text)))
	w.width, w.secs = len(text), secs
}

// clear takes the label down, reporting whether there was one: the screen
// under it is then blank, and wants repainting. The caller holds mu.
func (w *stallWatch) clear() bool {
	if w.width == 0 {
		return false
	}

	w.blank()
	w.width = 0

	return true
}

// blank writes spaces over the label. The caller holds mu.
func (w *stallWatch) blank() {
	if w.width > 0 {
		_, _ = w.out.Write(stallLabel("\x1b[0m"+strings.Repeat(" ", w.width), w.width))
	}
}

// wrote notes output just written to the terminal. The caller holds mu.
func (w *stallWatch) wrote(p []byte) {
	if len(p) >= tailKept {
		w.tail = append(w.tail[:0], p[len(p)-tailKept:]...)

		return
	}

	w.tail = append(w.tail, p...)
	if n := len(w.tail) - tailKept; n > 0 {
		w.tail = append(w.tail[:0], w.tail[n:]...)
	}
}

// close stops the watch and takes its label down. Whatever the relay does
// next draws over the screen anyway, so nothing is asked to repaint it.
func (w *stallWatch) close() {
	close(w.stop)
	<-w.done

	w.mu.Lock()
	w.clear()
	w.mu.Unlock()
}

// stallLabel draws text, width columns wide, at the right end of the screen's
// top row, leaving the cursor and its style where they were.
func stallLabel(text string, width int) []byte {
	cols, _ := terminalSize()
	col := max(cols-width+1, 1)

	return []byte("\x1b7\x1b[1;" + strconv.Itoa(col) + "H" + text + "\x1b[0m\x1b8")
}

// midSequence reports whether output ending in tail stopped partway through
// an escape sequence or a character, where anything written next would become
// part of it. Output almost never stalls there — a program writes a sequence
// whole — but a label drawn into one would garble the terminal.
func midSequence(tail []byte) bool {
	// A character cut short: back up to its first byte and see whether it is all there.
	for i := len(tail) - 1; i >= 0 && i >= len(tail)-utf8.UTFMax; i-- {
		if utf8.RuneStart(tail[i]) {
			if !utf8.FullRune(tail[i:]) {
				return true
			}

			break
		}
	}

	_, after, ok := bytes.CutLast(tail, []byte{0x1b})
	if !ok {
		return false
	}

	seq := after
	if len(seq) == 0 {
		return true
	}

	switch seq[0] {
	case '[': // CSI: over at its final byte
		for _, b := range seq[1:] {
			if b >= 0x40 && b <= 0x7e {
				return false
			}
		}

		return true
	case ']', 'P', 'X', '^', '_': // a string: over at BEL, or at the ESC \ that would be the last ESC
		return !bytes.Contains(seq, []byte{0x07})
	}

	// Any other: intermediates, then a final byte.
	for _, b := range seq {
		if b >= 0x30 && b <= 0x7e {
			return false
		}
	}

	return true
}
