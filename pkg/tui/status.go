package tui

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ysmood/tm/pkg/client"
	"github.com/ysmood/tm/pkg/proto"
)

// stats is the snapshot the /status page shows, taken when it opens (see
// showStatus).
type stats struct {
	// total and namespaces count across every namespace, and disk is everything
	// under the tm home, so the overview describes tm as a whole however the menu
	// is filtered.
	total      int
	namespaces int
	disk       int64
	home       string
	sockets    string // the socket directory; empty where there is none (Windows)

	// ns is the namespace the menu is filtered to (its id), nsLabel how it is
	// shown, and rows its sessions — the same ones the menu lists, so the table
	// reads like the list it came from.
	ns      string
	nsLabel string
	rows    []statRow

	// serverPID and serverStarted describe the server; shared and remotes are
	// the namespaces it shares and the remote ones it has connected.
	serverPID     int
	serverStarted time.Time
	shared        []proto.StatusNamespace
	remotes       []proto.StatusNamespace
}

// statRow is one session in the /status table.
type statRow struct {
	name    string
	ns      string
	pid     int
	current bool
	created time.Time
	disk    int64
}

// showStatus snapshots the sessions (see stats) and pages them (see
// ActionPage). When the server can't say, the menu stays up with the reason in
// its header.
func (m Model) showStatus() (Model, tea.Cmd) {
	st, err := m.api.Status(m.ns)
	if err != nil {
		m.status = err.Error()

		return m, nil
	}

	s := stats{
		total:      st.Sessions,
		namespaces: st.Namespaces,
		disk:       st.Disk,
		home:       st.Home,
		sockets:    st.Sockets,
		ns:         m.ns,
		nsLabel:    m.nsLabel(m.ns),

		serverPID:     st.ServerPID,
		serverStarted: st.ServerStarted,
		shared:        st.Shared,
		remotes:       st.Remotes,
	}

	sessions := make([]proto.Session, 0, len(st.Rows))
	for _, r := range st.Rows {
		sessions = append(sessions, r.Session)
	}

	names := client.SessionNames(sessions)

	for _, r := range st.Rows {
		s.rows = append(s.rows, statRow{
			name:    names[r.ID],
			ns:      m.nsLabel(r.Namespace),
			pid:     r.PID,
			current: r.ID == m.curSessionID,
			created: r.CreatedAt,
			disk:    r.Disk,
		})
	}

	m.stats = s

	return m.page(m.viewStatus(time.Now()))
}

// viewStatus renders the /status page: an overview of tm as a whole, then a
// table of the sessions in the active namespace.
func (m Model) viewStatus(now time.Time) string {
	th := styles()
	s := m.stats

	var b strings.Builder

	running := strconv.Itoa(s.total) + " running"
	if s.ns != proto.AllNamespaces {
		running += " · " + strconv.Itoa(len(s.rows)) + " in " + s.nsLabel
	}

	overview := [][2]string{
		{"sessions", running},
		{"namespaces", strconv.Itoa(s.namespaces)},
		{"disk usage", humanBytes(s.disk)},
		{"home", s.home},
	}
	if s.sockets != "" {
		overview = append(overview, [2]string{"sockets", s.sockets})
	}

	if s.serverPID > 0 {
		server := "pid " + strconv.Itoa(s.serverPID) + " · up " + uptime(s.serverStarted, now)
		overview = append(overview, [2]string{"server", server})
	}

	m.writeSection(&b, "Overview", overview)
	m.writeNamespaces(&b)

	title := "Sessions in " + s.nsLabel
	if s.ns == proto.AllNamespaces {
		title = "Sessions in all namespaces"
	}

	b.WriteString(th.session.Render(title))
	b.WriteString("\n")

	if len(s.rows) == 0 {
		b.WriteString("  ")
		b.WriteString(th.dim.Render("none"))
	} else {
		b.WriteString(m.statusTable(now))
	}

	return m.box("tm — status", []string{b.String()})
}

// statusTable lays the session rows out in aligned columns under a dim header:
// name (and namespace, in the "*" view where names from different namespaces
// sit side by side), the worker's pid, how long the session has been up, and
// what its directory holds on disk. The session this menu is framed inside is
// marked "current", as in the session choosers.
func (m Model) statusTable(now time.Time) string {
	th := styles()
	s := m.stats
	allNS := s.ns == proto.AllNamespaces

	head := []string{"name"}
	if allNS {
		head = append(head, "namespace")
	}

	head = append(head, "pid", "up", "disk", "")

	cells := make([][]string, 0, 1+len(s.rows))
	cells = append(cells, head)

	for _, r := range s.rows {
		row := []string{r.name}
		if allNS {
			row = append(row, r.ns)
		}

		mark := ""
		if r.current {
			mark = currentHint
		}

		row = append(row, strconv.Itoa(r.pid), uptime(r.created, now), humanBytes(r.disk), mark)
		cells = append(cells, row)
	}

	// The numbers read best right-aligned, so their units line up.
	right := map[string]bool{"pid": true, "up": true, "disk": true}

	lines := columns(cells, func(col int) bool { return right[head[col]] })
	lines[0] = th.dim.Render(lines[0])

	return "  " + strings.Join(lines, "\n  ")
}

// columns pads a table's cells into aligned lines, two spaces between columns;
// alignRight picks the columns padded on the left. Trailing space is trimmed,
// so a row's empty last cell leaves nothing behind.
func columns(cells [][]string, alignRight func(col int) bool) []string {
	var widths []int

	for _, row := range cells {
		for i, c := range row {
			if i == len(widths) {
				widths = append(widths, 0)
			}

			widths[i] = max(widths[i], lipgloss.Width(c))
		}
	}

	lines := make([]string, len(cells))

	for i, row := range cells {
		var b strings.Builder

		for j, c := range row {
			if j > 0 {
				b.WriteString("  ")
			}

			pad := strings.Repeat(" ", widths[j]-lipgloss.Width(c))
			if alignRight(j) {
				b.WriteString(pad)
				b.WriteString(c)
			} else {
				b.WriteString(c)
				b.WriteString(pad)
			}
		}

		lines[i] = strings.TrimRight(b.String(), " ")
	}

	return lines
}

// sectionKey is the cells a section's labels take, the values lined up after.
const sectionKey = 18

// writeSection writes a titled block of label/value rows, the layout the /help
// and /status pages share, followed by a blank line. A value too long for the
// page's width wraps, its lines lined up under its first, rather than being
// cut at the box's edge.
func (m Model) writeSection(b *strings.Builder, title string, rows [][2]string) {
	th := styles()
	key := th.cmd.Width(sectionKey)
	indent := strings.Repeat(" ", 2+sectionKey)
	width := max(minDesc, m.width-boxChrome-len(indent))

	b.WriteString(th.session.Render(title))
	b.WriteString("\n")

	for _, r := range rows {
		b.WriteString("  ")
		b.WriteString(key.Render(r[0]))

		for i, line := range strings.Split(ansi.Wrap(r[1], width, ""), "\n") {
			if i > 0 {
				b.WriteString("\n" + indent)
			}

			b.WriteString(strings.TrimRight(line, " "))
		}

		b.WriteString("\n")
	}

	b.WriteString("\n")
}

// HumanBytes renders a byte count the way the README talks about sizes, in
// binary units: "512 B", "4.0 KiB", "1.2 MiB".
func HumanBytes(n int64) string { return humanBytes(n) }

func humanBytes(n int64) string {
	const unit = 1024

	if n < unit {
		return strconv.FormatInt(n, 10) + " B"
	}

	div, exp := int64(unit), 0
	for q := n / unit; q >= unit && exp < len("KMGTPE")-1; q /= unit {
		div *= unit
		exp++
	}

	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// uptime renders how long ago created was, to the two largest units: "42s",
// "5m", "2h 3m", "4d 1h". A session with no recorded creation time (one written
// by an older tm) reads "-".
func uptime(created, now time.Time) string {
	if created.IsZero() {
		return "-"
	}

	d := max(0, now.Sub(created))

	const day = 24 * time.Hour

	switch {
	case d < time.Minute:
		return strconv.Itoa(int(d/time.Second)) + "s"
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + "m"
	case d < day:
		return fmt.Sprintf("%dh %dm", d/time.Hour, d%time.Hour/time.Minute)
	default:
		return fmt.Sprintf("%dd %dh", d/day, d%day/time.Hour)
	}
}

// writeNamespaces writes the /status sections for the namespaces this machine
// shares and the remote ones it has connected, when there are any. Addresses
// never show here; only /share-namespace shows one.
func (m Model) writeNamespaces(b *strings.Builder) {
	s := m.stats

	if len(s.shared) > 0 {
		rows := make([][2]string, 0, len(s.shared))

		for _, n := range s.shared {
			state := cmp.Or(n.State, "shared")

			rows = append(rows, [2]string{m.nsLabel(n.ID), state})
		}

		m.writeSection(b, "Shared namespaces", rows)
	}

	if len(s.remotes) > 0 {
		rows := make([][2]string, 0, len(s.remotes))

		for _, n := range s.remotes {
			rows = append(rows, [2]string{m.nsLabel(n.ID), remoteSummary(n)})
		}

		m.writeSection(b, "Remote namespaces", rows)
	}
}

// remoteSummary is a remote namespace's /status line: where it lives, and how
// it is reached or why it can't be.
func remoteSummary(n proto.StatusNamespace) string {
	parts := []string{"on " + n.Host}

	switch {
	case n.State != "":
		parts = append(parts, n.State)
	case n.RTT > 0:
		parts = append(parts, n.RTT.Round(100*time.Microsecond).String()+" round trip")
	}

	if n.Path != "" {
		parts = append(parts, n.Path)
	}

	return strings.Join(parts, " · ")
}
