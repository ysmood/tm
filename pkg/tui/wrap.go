package tui

import (
	"regexp"
	"strings"

	"charm.land/bubbles/v2/textarea"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// Text too long for where it goes wraps to the rows below rather than being
// cut: a path or a file's name is of no use with a part of it missing. That
// holds for all the menu draws — its input line, the rows of its list, its
// header, any line of a box — and for the notices it leaves in the scrollback.
//
// The menu draws its input line — a prompt and what is typed after it —
// itself rather than through the textarea, which shows a single row of a long
// value and can't wrap a prompt at all. A long path, or a prompt that names a
// long file, runs on to the next rows instead, as it does at a shell's
// prompt.

// maxInputRows caps the rows an input line wraps to, and maxStatusRows those
// of a status too long for the box's top border: the menu renders inline,
// where a frame taller than the terminal loses its top rows, so what it draws
// stays bounded. A longer input line shows the rows around its cursor.
const (
	maxInputRows  = 4
	maxStatusRows = 4
)

// sgr matches an escape sequence that sets how the text after it is drawn.
var sgr = regexp.MustCompile("\x1b\\[[0-9;:]*m")

// WrapLine breaks line, which may carry colors, into rows of at most width
// cells. Each row is drawn the same on its own as it was in the line: it
// starts with the styles that were on where it begins, and ends them, so rows
// can be written one by one with other text between them.
func WrapLine(line string, width int) []string {
	rows := strings.Split(ansi.Hardwrap(line, max(1, width), true), "\n")

	var on []string // the sequences in effect

	for i, row := range rows {
		lead := strings.Join(on, "")

		for _, seq := range sgr.FindAllString(row, -1) {
			switch params := seq[2 : len(seq)-1]; {
			case params == "" || params == "0":
				on = nil
			case strings.HasPrefix(params, "0;"):
				on = append(on[:0], seq)
			default:
				on = append(on, seq)
			}
		}

		if row = lead + row; len(on) > 0 {
			row += ansi.ResetStyle
		}

		rows[i] = row
	}

	return rows
}

// cursorStyle draws the cell the cursor is on, and a name that is selected
// whole.
var cursorStyle = lipgloss.NewStyle().Reverse(true)

// span is a stretch of an input line drawn in one style. cursor marks the one
// the cursor is on.
type span struct {
	text   string
	style  lipgloss.Style
	cursor bool
}

// footer is the dim line under a box, wrapped to the terminal's width.
func (m Model) footer(text string) string {
	return styles().dim.Render(ansi.Wrap(text, m.width, ""))
}

// renderSpans draws spans on one line.
func renderSpans(spans []span) string {
	var b strings.Builder
	for _, s := range spans {
		b.WriteString(s.style.Render(s.text))
	}

	return b.String()
}

// inputView draws in's prompt and value, with the cursor where it is.
func (m Model) inputView(in textarea.Model) string {
	st := in.Styles().Focused
	val := []rune(in.Value())
	col := min(max(0, in.Column()), len(val))
	spans := []span{{text: in.Prompt, style: st.Prompt}, {text: string(val[:col]), style: st.Text}}

	// The cursor is on a character, or on the cell after the last one.
	if col < len(val) {
		spans = append(spans,
			span{text: string(val[col]), style: cursorStyle, cursor: true},
			span{text: string(val[col+1:]), style: st.Text})
	} else {
		spans = append(spans, span{text: " ", style: cursorStyle, cursor: true})
	}

	return m.wrapInput(spans)
}

// wrapInput lays an input line out in the box's width: as many rows as it
// takes, up to maxInputRows — those that end with the cursor's when there are
// more.
func (m Model) wrapInput(spans []span) string {
	rows, cur := wrapSpans(spans, m.width-boxChrome, 0, false)

	if over := len(rows) - maxInputRows; over > 0 {
		start := min(max(0, cur-maxInputRows+1), over)
		rows = rows[start : start+maxInputRows]
	}

	return strings.Join(rows, "\n")
}

// wrapSpans breaks spans into rows of at most w cells, each span's text in
// its style on whichever rows it lands on, and reports the row the cursor's
// span starts on. The rows after the first start hang cells in, with that
// much less text; words is cutRows'. Rows are styled one by one: the box
// draws its border between them, so a style can't run from one row into the
// next.
func wrapSpans(spans []span, w, hang int, words bool) (rows []string, cur int) {
	var plain strings.Builder
	for _, s := range spans {
		plain.WriteString(s.text)
	}

	walk := spanWalk{spans: spans}

	for i, c := range cutRows(plain.String(), w, hang, words) {
		var b strings.Builder

		if i > 0 {
			b.WriteString(strings.Repeat(" ", hang))
		}

		if walk.take(c.n, &b) {
			cur = i
		}

		walk.take(c.skip, nil)

		rows = append(rows, b.String())
	}

	return rows, cur
}

// rowCut is where a row of wrapped text ends: after n bytes of it, with the
// skip bytes that follow — the spaces between two words — on no row.
type rowCut struct{ n, skip int }

// cutRows is where text breaks into rows of at most w cells, those after the
// first hang cells shorter. With words set a row ends between two words when
// it has a space in its second half to end at, as prose reads best; a path,
// which has none, is broken where the row is full, and so is everything
// without words set, as a terminal breaks what is typed.
func cutRows(text string, w, hang int, words bool) []rowCut {
	var cuts []rowCut

	for room := w; ; room = w - hang {
		// Whole characters, however wide: what fits in a row is a prefix.
		row := ansi.Truncate(text, max(1, room), "")
		if row == "" || !strings.HasPrefix(text, row) {
			row = text
		}

		if words && len(row) < len(text) && text[len(row)] != ' ' {
			if i := strings.LastIndexByte(row, ' '); i >= len(row)/2 {
				row = row[:i]
			}
		}

		c := rowCut{n: len(row)}
		text = text[len(row):]

		if gap := len(text) - len(strings.TrimLeft(text, " ")); words && gap < len(text) {
			c.skip = gap
			text = text[gap:]
		}

		cuts = append(cuts, c)

		if text == "" {
			return cuts
		}
	}
}

// spanWalk goes through spans' text in order: at is the span it is in, and
// used how many bytes of that one it is past.
type spanWalk struct {
	spans    []span
	at, used int
}

// take moves n bytes on, drawing them into b when there is one, and reports
// whether the cursor's span starts among them.
func (w *spanWalk) take(n int, b *strings.Builder) (cursor bool) {
	for w.at < len(w.spans) && (n > 0 || w.spans[w.at].text == "") {
		s := w.spans[w.at]
		k := min(n, len(s.text)-w.used)

		if s.cursor && w.used == 0 {
			cursor = true
		}

		if b != nil {
			b.WriteString(s.style.Render(s.text[w.used : w.used+k]))
		}

		n -= k

		if w.used += k; w.used == len(s.text) {
			w.at, w.used = w.at+1, 0
		}
	}

	return cursor
}
