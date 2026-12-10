package app

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"github.com/ysmood/tm/pkg/attach"
	"github.com/ysmood/tm/pkg/client"
	"github.com/ysmood/tm/pkg/proto"
	"github.com/ysmood/tm/pkg/transfer"
	"github.com/ysmood/tm/pkg/tui"
)

// copyItem carries out a /copy (see tui.ActionCopy): it copies plan's file or
// folder between this machine and the other one, showing on one line how far
// it is, and leaves what came of it — what was copied, or why not — on that
// line, in the scrollback. Ctrl-C stops the copy; what had arrived is removed.
//
// over is the session the menu was open over, if any. Its screen is still up,
// so the line is drawn below its prompt, as the menu was, and then moved above
// it, where the menu's own notices go (see promptGuard).
func copyItem(api client.API, plan tui.Copy, over string) {
	guard := openMenuOverSession(over)

	width, _, werr := term.GetSize(os.Stdout.Fd())
	if werr != nil || width <= 0 {
		width = 80
	}

	// Said at once: counting what a large folder holds, and reaching the
	// other machine, both come before the first byte.
	line := &copyLine{name: plan.Name, width: width}
	line.draw(attach.CopyingNotice(plan.Name, "..."))

	stat, err := runCopy(api, plan, line)

	notice := copyNotice(plan, stat, err)
	line.end(notice)

	if guard.active {
		guard.restorePrompt([]string{line.fit(notice)})
	} else {
		_, _ = os.Stdout.WriteString("\r\n")
	}
}

// errCopyStopped is a copy the user stopped with Ctrl-C.
var errCopyStopped = errors.New("stopped")

// runCopy copies plan's item, telling line how far it is.
func runCopy(api client.API, plan tui.Copy, line *copyLine) (proto.CopyStat, error) {
	// Ctrl-C stops the copy rather than tm: closing the stream ends it at
	// both ends, and the receiving one removes what had arrived.
	var (
		mu      sync.Mutex
		stream  *proto.Conn
		stopped atomic.Bool
	)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)

	done := make(chan struct{})

	defer func() {
		signal.Stop(sig)
		close(done)
	}()

	go func() {
		select {
		case <-sig:
			stopped.Store(true)

			mu.Lock()
			if stream != nil {
				_ = stream.Close()
			}
			mu.Unlock()
		case <-done:
		}
	}()

	open := func(req proto.CopyReq) (*proto.Conn, proto.CopyStat, error) {
		c, stat, err := api.Copy(req)
		if err != nil {
			return nil, stat, err
		}

		mu.Lock()
		stream = c
		mu.Unlock()

		if stopped.Load() {
			_ = c.Close()
		}

		return c, stat, nil
	}

	stat, err := copyOver(plan, open, line)
	if stopped.Load() {
		err = errCopyStopped
	}

	return stat, err
}

// copyOver copies plan's item over the stream open opens: sent from this
// machine, or received on it.
func copyOver(
	plan tui.Copy, open func(proto.CopyReq) (*proto.Conn, proto.CopyStat, error), line *copyLine,
) (proto.CopyStat, error) {
	if plan.Upload {
		total, err := transfer.Scan(plan.Src)
		if err != nil {
			return proto.CopyStat{}, err
		}

		c, _, err := open(proto.CopyReq{
			NS: plan.NS, Upload: true, Path: plan.Dir, Name: plan.Name, Overwrite: plan.Overwrite,
		})
		if err != nil {
			return proto.CopyStat{}, err
		}

		defer func() { _ = c.Close() }()

		return transfer.Send(c, plan.Src, line.progress(total.Bytes))
	}

	rcv, err := transfer.Prepare(plan.Dir, plan.Name, plan.Overwrite)
	if err != nil {
		return proto.CopyStat{}, err
	}

	c, total, err := open(proto.CopyReq{NS: plan.NS, Path: plan.Src})
	if err != nil {
		return proto.CopyStat{}, err
	}

	defer func() { _ = c.Close() }()

	return rcv.Run(c, line.progress(total.Bytes))
}

// copyNotice is what a copy leaves in the scrollback: what was copied, where
// to and how much of it, or why it wasn't.
func copyNotice(plan tui.Copy, stat proto.CopyStat, err error) string {
	if err != nil {
		reason := err.Error()

		switch {
		case errors.Is(err, errCopyStopped):
			reason = "stopped"
		case strings.Contains(reason, "unknown stream kind"):
			// The other machine's tm is from before /copy.
			reason = "the tm on " + plan.Host + " is too old to copy with: upgrade it"
		}

		return attach.CopyFailedNotice(plan.Name, reason)
	}

	// How much comes first: the line is cut to the terminal's width, and a
	// long path or machine name must not cost it.
	noun := " files, "
	if stat.Files == 1 {
		noun = " file, "
	}

	detail := "(" + strconv.Itoa(stat.Files) + noun + tui.HumanBytes(stat.Bytes) + ") "

	if plan.Upload {
		detail += "to " + plan.Host + ":" + plan.Dir
	} else {
		detail += "from " + plan.Host + " to " + plan.Dir
	}

	if len(stat.Skipped) > 0 {
		detail += ", left out: " + strings.Join(stat.Skipped, ", ")

		if stat.SkippedMore > 0 {
			detail += " and " + strconv.Itoa(stat.SkippedMore) + " more"
		}
	}

	return attach.CopiedNotice(plan.Name, detail)
}

// copyLine is the terminal line a copy draws itself on: how far it is while
// it runs, redrawn in place, and then what came of it.
type copyLine struct {
	name  string
	width int

	mu   sync.Mutex
	last time.Time
}

// progressEvery is how often a copy under way redraws its line.
const progressEvery = 100 * time.Millisecond

// progress is what a copy of total bytes calls with how many it has done.
func (l *copyLine) progress(total int64) func(done int64) {
	return func(done int64) {
		l.mu.Lock()
		defer l.mu.Unlock()

		if time.Since(l.last) < progressEvery {
			return
		}

		l.last = time.Now()

		text := tui.HumanBytes(done)
		if total > 0 {
			text += " of " + tui.HumanBytes(total) + fmt.Sprintf(" (%d%%)", min(100, done*100/total))
		}

		l.draw(attach.CopyingNotice(l.name, text))
	}
}

// fit cuts text to one row of the terminal: the line is redrawn in place, and
// moving it above a prompt counts rows, so it must never wrap.
func (l *copyLine) fit(text string) string {
	return ansi.Truncate(text, max(1, l.width-1), "...")
}

// draw redraws the line as text.
func (l *copyLine) draw(text string) {
	_, _ = os.Stdout.WriteString("\r\x1b[K" + l.fit(text))
}

// end leaves the line as notice, for good.
func (l *copyLine) end(notice string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.draw(notice)
}
