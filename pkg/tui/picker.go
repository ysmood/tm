package tui

import (
	"io"
	"slices"
	"strings"

	"charm.land/bubbles/v2/list"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// pickerItem is one selectable row. text overrides the fuzzy-match target (it
// defaults to label). isCmd marks a /command action (rather than a
// session or namespace name) so the delegate colors it apart. hint is an
// optional shortcut label (e.g. "Ctrl-T") the delegate renders dimmed at the
// row's right edge. desc is optional secondary text the delegate renders
// dimmed right after the label: a session's directory, or — with brief set —
// a brief description of what the row does. payload carries whatever the
// caller needs when the row is chosen.
type pickerItem struct {
	label string
	text  string
	isCmd bool
	hint  string
	desc  string
	// brief marks desc as a description rather than a path: it is drawn in the
	// faint dim style, and cut at its end when it doesn't fit, where a path
	// keeps its end.
	brief bool
	// labelWidth is the cells the label is padded to before its desc, so the
	// descs of rows that share it line up in a column; 0 doesn't pad.
	labelWidth int
	// hintFn, when set, recomputes hint from the current filter query on every
	// refilter, so a row's shortcut hint can react to what is typed (see the
	// /exit row in menuItems).
	hintFn func(query string) string
	// key names what the row stands for — a session, a namespace, a command,
	// an action — among the rows used recently (see recentKey); "" for one
	// never remembered. recent is how recently it was used: 1 for the most
	// recent, 0 for one not used lately (see rankItems). The picker sets it.
	key     string
	recent  int
	payload any
	// plain draws a command's label in a name's color rather than dimmed: the
	// main menu's commands once the query starts with "/" (see commandsOnly).
	plain bool
	// pinned keeps the row on top of the list while nothing is typed, ahead of
	// what was used recently: the directory picker's default.
	pinned bool
	// mark is set on a row about a namespace on another machine, whose mark
	// (see remoteMark) is drawn in a color of its own: the character of the
	// label at markAt, or — markAt negative — the one the hint starts with.
	mark   remoteMark
	markAt int
}

func (it pickerItem) matchText() string {
	if it.text != "" {
		return it.text
	}

	return it.label
}

// alignDescs pads every label of items to the widest of them, so their descs
// line up in one column (see pickerItem.labelWidth).
func alignDescs(items []pickerItem) {
	w := 0
	for _, it := range items {
		w = max(w, lipgloss.Width(it.label))
	}

	for i := range items {
		items[i].labelWidth = w
	}
}

// listAdapter adapts pickerItem to bubbles' list.Item. FilterValue is only here
// to satisfy the interface; the picker filters itself (see refilter) instead of
// using the list's built-in filtering.
type listAdapter struct{ pickerItem }

func (a listAdapter) FilterValue() string { return a.matchText() }

// cursorGlyph marks the highlighted row. It and the trailing space are one cell
// each, matching the two-space indent of unselected rows so labels stay aligned.
const cursorGlyph = ">"

// descGap separates a row's label from its desc, and minDesc is the fewest cells
// a page's values are wrapped to, however narrow the terminal.
const (
	descGap = "  "
	minDesc = 4
)

// ellipsis stands for what was cut from text too long for its place, and for
// something still under way: three dots, which any terminal's font has.
const ellipsis = "..."

// pickerDelegate is the list's row renderer in name only: the list keeps the
// rows, the cursor and the pages, and the picker draws the rows itself (see
// picker.listView), since a row that wraps takes more than the one line the
// list gives each.
type pickerDelegate struct{}

func (pickerDelegate) Height() int                                  { return 1 }
func (pickerDelegate) Spacing() int                                 { return 0 }
func (pickerDelegate) Update(tea.Msg, *list.Model) tea.Cmd          { return nil }
func (pickerDelegate) Render(io.Writer, list.Model, int, list.Item) {}

// minRowText is the fewest cells a row's label and desc are left beside its
// hint: in a box narrower than that the hint follows them instead.
const minRowText = 16

// rowView draws one row of the list in w cells, as many lines as it takes:
// the cursor glyph plus the label when selected, an indented label otherwise
// — /command rows in the command color and names (sessions, namespaces) in
// the plain name color, so the two read apart by color as well as by the
// leading "/" — then its desc, and its hint flush against the right edge of
// the first line. Nothing is cut: a label or a desc too long for the line
// goes on under itself, clear of the cursor's column and of the hint's.
func (it pickerItem) rowView(selected bool, w int) []string {
	th := styles()

	// The selected row gets the selection color; command rows are dimmed into
	// the command color — unless they are all the list shows (see
	// pickerItem.plain).
	style := th.item

	switch {
	case selected:
		style = th.sel
	case it.isCmd && !it.plain:
		style = th.cmd
	}

	// The cursor's column: the glyph, drawn with the label, or as much room.
	const lead = "  "

	// A shortcut hint has a column of its own. On the focused row it takes
	// the selection color too, so the whole row highlights together;
	// otherwise it stays an even dimmer grey (see theme.key), reading as
	// secondary to the label.
	textW := w - len(lead)
	hint := it.marked(it.hint, -it.markAt-1, th.key, selected)

	beside := it.hint != "" && textW-lipgloss.Width(it.hint)-1 >= minRowText
	if beside {
		textW -= lipgloss.Width(it.hint) + 1
	}

	spans := it.marked(it.label, it.markAt, style, selected)
	if selected {
		spans[0].text = cursorGlyph + " " + spans[0].text
	} else {
		spans = append([]span{{text: lead}}, spans...)
	}

	// The desc follows the label, dimmed like a secondary column on every row
	// (selected or not), so the label stays what the eye lands on: a path, or
	// a brief description, which is drawn fainter. Labels that share a
	// labelWidth are padded to it, so their descs line up — as far as half
	// the line, which a longer label is let run past.
	if it.desc != "" {
		descStyle := th.desc
		if it.brief {
			descStyle = th.dim
		}

		pad := max(0, min(it.labelWidth, textW/2)-lipgloss.Width(it.label))
		spans = append(spans, span{text: strings.Repeat(" ", pad) + descGap}, span{text: it.desc, style: descStyle})
	}

	if it.hint != "" && !beside {
		spans = append(append(spans, span{text: descGap}), hint...)
	}

	lines, _ := wrapSpans(spans, len(lead)+textW, len(lead), true)

	if beside {
		gap := w - lipgloss.Width(lines[0]) - lipgloss.Width(it.hint)
		lines[0] += strings.Repeat(" ", max(1, gap)) + renderSpans(hint)
	}

	return lines
}

// marked is text as spans in style, the character at — the row's mark, when
// it has one and at is within text — in the mark's own color. The focused row
// is not drawn with it: that one is highlighted whole, in the selection color.
func (it pickerItem) marked(text string, at int, style lipgloss.Style, selected bool) []span {
	if selected {
		return []span{{text: text, style: styles().sel}}
	}

	if it.mark == markNone || at < 0 || at >= len(text) {
		return []span{{text: text, style: style}}
	}

	return []span{
		{text: text[:at], style: style},
		{text: text[at : at+1], style: it.mark.style()},
		{text: text[at+1:], style: style},
	}
}

// pickerAction is what a key press resolved to.
type pickerAction int

const (
	pickNothing pickerAction = iota
	pickSelected
	pickCanceled
)

// picker is a type-to-filter menu: bubbles' list handles rendering, the cursor
// and pagination, while a textarea drives the query line and the ranking is
// driven here so the list narrows as you type (the list's own filtering is
// disabled). Every menu in the TUI uses it, so they share keys and behavior.
type picker struct {
	list  list.Model
	input textarea.Model
	all   []pickerItem
	width int
	// extra, when set, contributes query-dependent rows appended after the ranked
	// matches and recomputed on every keystroke, so they track the typed text. It
	// backs the /use-namespace picker's "create <query>" row.
	extra func(query string) []pickerItem
	// recent is the keys of the rows used lately, most recent first, which
	// lead every list (see pickerItem.key).
	recent []string
	// source, when set, may take the list over for a query: when it reports
	// true, the rows it returns — from all, the picker's rows, or its own — are
	// listed, as they are, instead of the ranked matches. It backs the
	// directory picker's matching and its browsing of a typed path.
	source func(query string, all []pickerItem) ([]pickerItem, bool)
	// narrow, when set, picks which rows a query ranks, and what it ranks them
	// by. It backs the main menu's "/", which lists only the commands.
	narrow func(query string, all []pickerItem) (string, []pickerItem)
}

func newPicker() picker {
	l := list.New(nil, pickerDelegate{}, 80, maxRows)
	l.SetFilteringEnabled(false)
	l.SetShowTitle(false)
	l.SetShowFilter(false)
	l.SetShowStatusBar(false)
	l.SetShowHelp(false)
	// No pagination chrome: the inline list is sized to its visible rows (see
	// applySize), so the page dots would only steal a row and split the items.
	// Navigation still pages internally when the list overflows maxRows.
	l.SetShowPagination(false)
	l.SetStatusBarItemName("match", "matches") // renders "No matches." when empty
	l.DisableQuitKeybindings()

	in := newInput("> ")
	_ = in.Focus()

	return picker{list: l, input: in, width: 80}
}

// setItems replaces the full item set, clears the query and drops any extra-row
// hook from a previous menu.
func (p *picker) setItems(items []pickerItem) {
	p.all = p.withRecency(items)
	p.extra = nil
	p.source = nil
	p.narrow = nil
	p.input.Prompt = "> "
	p.input.SetValue("")
	p.refilter()
}

// setSource installs a hook that may take the list over for a query (see
// picker.source). Call it after setItems.
func (p *picker) setSource(fn func(query string, all []pickerItem) ([]pickerItem, bool)) {
	p.source = fn
	p.refilter()
}

// setNarrow installs a hook that picks which rows a query ranks (see
// picker.narrow). Call it after setItems.
func (p *picker) setNarrow(fn func(query string, all []pickerItem) (string, []pickerItem)) {
	p.narrow = fn
	p.refilter()
}

// setQuery replaces the query, with the cursor at its end, and refilters.
func (p *picker) setQuery(q string) {
	p.input.SetValue(q)
	p.input.CursorEnd()
	p.refilter()
}

// refresh swaps in a fresh set of rows — the same list, refetched — keeping the
// query typed so far and, as far as it still exists, the cursor's row.
func (p *picker) refresh(items []pickerItem) {
	cur := p.list.Index()
	p.all = p.withRecency(items)
	p.refilter()

	if n := len(p.list.Items()); n > 0 {
		p.list.Select(min(cur, n-1))
	}
}

// withRecency is items with how recently each was used set.
func (p *picker) withRecency(items []pickerItem) []pickerItem {
	for i := range items {
		if items[i].key != "" {
			items[i].recent = slices.Index(p.recent, items[i].key) + 1
		}
	}

	return items
}

// setExtra installs a hook that contributes query-dependent rows after the
// ranked matches (see picker.extra). Call it after setItems.
func (p *picker) setExtra(fn func(query string) []pickerItem) {
	p.extra = fn
	p.refilter()
}

// setWidth sets the picker's width and re-applies its size. The height is not a
// parameter: the menu renders inline (not in the alternate screen), so the list
// is kept just tall enough for its rows — see applySize — instead of filling the
// terminal, which would scroll the user's existing screen out of view.
func (p *picker) setWidth(w int) {
	p.width = w
	p.input.SetWidth(w)
	p.applySize()
}

// applySize sizes the list to the visible row count, capped at maxRows, so the
// inline picker stays compact and the screen above it is preserved. A minimum of
// one row keeps the "No matches." empty state visible.
func (p *picker) applySize() {
	p.list.SetSize(p.width, max(1, min(len(p.list.Items()), maxRows)))
}

// refilter recomputes the visible rows from the current query.
func (p *picker) refilter() {
	query := p.input.Value()

	if p.source != nil {
		if rows, ok := p.source(query, p.all); ok {
			items := make([]list.Item, 0, len(rows))
			for _, it := range rows {
				items = append(items, listAdapter{it})
			}

			p.list.SetItems(items)
			p.list.Select(0)
			p.applySize()

			return
		}
	}

	all, rankBy := p.all, query
	if p.narrow != nil {
		rankBy, all = p.narrow(query, all)
	}

	order := rankItems(all, rankBy)
	items := make([]list.Item, 0, len(order)+1)

	for _, idx := range order {
		it := all[idx]
		if it.hintFn != nil {
			it.hint = it.hintFn(query)
		}

		items = append(items, listAdapter{it})
	}

	if p.extra != nil {
		for _, it := range p.extra(query) {
			items = append(items, listAdapter{it})
		}
	}

	p.list.SetItems(items)
	p.list.Select(0)
	p.applySize()
}

// update handles one key press and reports whether it selected or canceled.
// Navigation and select/cancel keys are handled here; everything else is text
// editing forwarded to the query textarea, so letters that double as list or
// textarea shortcuts (j/k/g) filter rather than act.
func (p *picker) update(msg tea.KeyPressMsg) (pickerAction, tea.Cmd) {
	switch msg.String() {
	case keyUp, keyCtrlK, keyCtrlP:
		p.list.CursorUp()

		return pickNothing, nil
	case keyDown, keyCtrlJ, keyCtrlN:
		p.list.CursorDown()

		return pickNothing, nil
	case keyPageTop, keyPageBottom, keyPgUp, keyPgDown:
		p.pageKey(msg.String())

		return pickNothing, nil
	case keyEnter:
		return pickSelected, nil
	case keyEsc:
		return pickCanceled, nil
	case keyCtrlD:
		// Ctrl-D is the terminal EOF (VEOF): on an empty filter it ends the menu
		// just like esc; with a query typed it does nothing, so it never inserts a
		// stray character.
		if p.input.Value() == "" {
			return pickCanceled, nil
		}

		return pickNothing, nil
	}

	before := p.input.Value()

	var cmd tea.Cmd

	// Word motion and word deletes are handled by wordKey, punctuation-aware,
	// instead of by the textarea's whitespace-only versions; everything else is
	// text editing forwarded to the query textarea. Either way, a changed value
	// (a word delete, typed text) narrows the list.
	if !wordKey(&p.input, msg) {
		p.input, cmd = p.input.Update(msg)
	}

	if p.input.Value() != before {
		p.refilter()
	}

	return pickNothing, cmd
}

// The keys that move the cursor a row: the arrows, and Ctrl-P/N and Ctrl-K/J
// as in Emacs and vim.
const (
	keyUp    = "up"
	keyDown  = "down"
	keyCtrlP = "ctrl+p"
	keyCtrlN = "ctrl+n"
	keyCtrlK = "ctrl+k"
	keyCtrlJ = "ctrl+j"
)

// Ctrl-H and Ctrl-L move the cursor to the top and the bottom of the page of
// rows shown, as vim's H and L do, and so do Page Up and Page Down (see
// pageKey).
const (
	keyPageTop    = "ctrl+h"
	keyPageBottom = "ctrl+l"
	keyPgUp       = "pgup"
	keyPgDown     = "pgdown"
)

// pageKey moves the cursor to the top (Ctrl-H, Page Up) or the bottom
// (Ctrl-L, Page Down) of the page of rows shown, or, when it is there
// already, to the top of the page before or the bottom of the page after:
// pressed on, it pages through the list with the cursor kept at that edge.
func (p *picker) pageKey(key string) {
	n := len(p.list.Items())
	if n == 0 {
		return
	}

	up := key == keyPageTop || key == keyPgUp
	per := p.list.Paginator.PerPage
	top := p.list.Paginator.Page * per
	bottom := min(top+per, n) - 1
	i := p.list.Index()

	switch {
	case up && i > top:
		p.list.Select(top)
	case up && top > 0:
		p.list.Select(top - per)
	case !up && i < bottom:
		p.list.Select(bottom)
	case !up && bottom < n-1:
		p.list.Select(min(bottom+per, n-1))
	}
}

// paste inserts text into the query at the cursor, narrowing the list as typing
// it would.
func (p *picker) paste(text string) {
	p.input.InsertString(text)
	p.refilter()
}

// selected returns the highlighted item, if any.
func (p picker) selected() (pickerItem, bool) {
	a, ok := p.list.SelectedItem().(listAdapter)
	if !ok {
		return pickerItem{}, false
	}

	return a.pickerItem, true
}

// listView renders the list below the query line, which the menu draws itself
// (see Model.inputView), so it can frame each in its own bordered section (the
// query box and the list box — see Model.box).
//
// It draws the rows of the list's current page (see pickerItem.rowView), each
// on as many lines as it takes, in at most maxRows lines: when rows wrap and
// the page takes more, the rows shown are those that end with the cursor's,
// and what fits of the ones after it. A row longer than that by itself — the
// one the cursor is on — shows its first lines.
func (p picker) listView() string {
	items := p.list.Items()
	if len(items) == 0 {
		return p.list.View() // the empty state: "No matches."
	}

	start, end := p.list.Paginator.GetSliceBounds(len(items))
	sel := min(max(start, p.list.Index()), end-1) - start

	views := make([][]string, end-start)
	for i := range views {
		if a, ok := items[start+i].(listAdapter); ok {
			views[i] = a.rowView(i == sel, p.width)
		}
	}

	// From the first row of the page that leaves room for the cursor's: the
	// page's first, unless rows wrapped.
	first, used := sel, len(views[sel])
	for first > 0 && used+len(views[first-1]) <= maxRows {
		first--
		used += len(views[first])
	}

	var lines []string
	for i := first; i < len(views) && len(lines)+len(views[i]) <= maxRows; i++ {
		lines = append(lines, views[i]...)
	}

	if len(lines) == 0 {
		lines = views[sel][:maxRows]
	}

	return strings.Join(lines, "\n")
}
