package app

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/ysmood/tm/pkg/attach"
	"github.com/ysmood/tm/pkg/client"
	"github.com/ysmood/tm/pkg/config"
	"github.com/ysmood/tm/pkg/launch"
	"github.com/ysmood/tm/pkg/proc"
	"github.com/ysmood/tm/pkg/proto"
	"github.com/ysmood/tm/pkg/store"
	"github.com/ysmood/tm/pkg/tui"
)

// Run is the entrypoint for tm with no arguments. Launched from a plain shell it
// owns the terminal and runs the menu loop (runMenu); launched from inside a
// session's shell it instead drives that session's existing relay (runInSession).
func Run() error {
	api, err := connect()
	if err != nil {
		return err
	}

	defer func() { _ = api.Close() }()

	// Inside a session this tm has no relay of its own: picking a session hands the
	// outer relay over via the worker — unless that relay can't reach it, when
	// this tm attaches it itself, nested (see runInSession).
	if host := os.Getenv(config.EnvSession); host != "" {
		return runInSession(api, host)
	}

	return runMenu(api)
}

// origin is where this tm was started: what a session it creates starts from.
func origin() tui.Origin {
	cwd, _ := os.Getwd()

	return tui.Origin{Cwd: cwd, Env: os.Environ(), Shell: proc.LoginShell()}
}

// pickTarget maps a menu result to the session the relay should (re)attach, or
// reports leave=true (return to the launching shell) or toMenu=true (drop to the
// top-level menu). curID is the session the menu was framed as running inside
// ("" at the top level). replay says whether the attach should redraw the target's
// last window of output.
//
// A picked session (attach or switch — in the relay-menu both just resolve to a
// target on this terminal) yields that target, with its window replayed on
// arrival. esc/Ctrl-C (ActionNone) leaves tm at the top level but resumes the
// current session when reopened from one, replaying nothing: that session's screen
// never went away, so redrawing it would print a second copy over it.
// /detach-session from within a session returns to the top-level menu (toMenu)
// with every session still running, first resetting the terminal so the menu
// redraws clean; at the top level, where there is no session to detach from, it
// leaves tm like esc.
func pickTarget(
	res tui.Result, curID string, curAlt bool,
) (targetID string, replay, leave, toMenu bool) {
	switch res.Action {
	case tui.ActionAttach, tui.ActionSwitch:
		return res.ID, true, false, false
	case tui.ActionNone:
		if curID == "" {
			return "", false, true, false
		}

		return curID, false, false, false
	case tui.ActionDetach:
		if curID != "" {
			// Detaching from a session returns to the top-level menu (the session
			// keeps running), not out of tm. Reset the terminal first — sending the
			// alt-screen exit only when the session was on the alt screen (curAlt), so
			// detaching at a plain shell prompt keeps the scrollback — so the top-level
			// menu redraws on a clean screen, the way a session switch does.
			_, _ = os.Stdout.Write(attach.RestoreFor(curAlt))

			return "", false, false, true
		}

		return "", false, true, false
	case tui.ActionExit:
		// /exit (Ctrl-D): leave tm from anywhere. When leaving from within a
		// session, reset the terminal for the launching shell first — the alt-screen
		// exit only when the session was on it (curAlt), so exiting at a plain shell
		// prompt keeps the scrollback intact.
		if curID != "" {
			_, _ = os.Stdout.Write(attach.RestoreFor(curAlt))
		}

		return "", false, true, false
	}

	return "", false, true, false
}

// runMenu owns the terminal for a tm launched from a plain shell, alternating
// between the interactive menu and the relay. Picking a session attaches the
// relay; pressing the menu key (Ctrl-\) inside the session returns here and
// reopens the menu — framed as in-session — so esc resumes that session, picking
// another switches to it, and /detach-session drops back to the top-level menu
// with the session still running (esc there leaves tm). Exiting the session's
// shell likewise ends the session and drops back to the top-level menu, so the
// user can pick or start another session. A failed attach reaps the unreachable
// session and reopens the menu with a note.
//
// The menu always acts only once it has fully torn down (the inline picker is
// erased before the relay's output or a history replay takes over), so the menu
// never runs the relay itself.
//
// Each menu reopens in the namespace the one before it ended in, so returning
// from a session — detaching, its shell exiting — keeps the namespace on
// screen. The first opens where startNamespace says.
//
// It does no terminal reset on the way out: the menu renders inline (never the
// alternate screen), so Bubble Tea's teardown leaves the terminal — and its
// scrollback — sane, and the relay resets the terminal itself whenever it hands
// it back.
func runMenu(api client.API) error {
	return menuLoop(api, menuState{}, "", "")
}

// menuLoop is runMenu, for a tm nested inside session host's shell too (see
// runNested): it attaches session firstNS/firstID before the first menu, when
// one is given, and leaves tm — back to host's shell — instead of attaching
// host, which would show the session inside itself.
func menuLoop(api client.API, host menuState, firstNS, firstID string) error {
	var cur menuState // the session the relay is (or just was) on; empty at the top level

	ns, status := startNamespace(api)

	if firstID != "" {
		next, done := relayTo(api, cur, firstNS, firstID, true, host)
		if done {
			return nil
		}

		cur = next
		status, cur.status = cur.status, ""
	}

	for {
		// Keep the inline picker from swallowing the shell's prompt (see promptGuard).
		guard := openMenuOverSession(cur.curID)

		menu, err := showMenu(api, status, ns, cur)
		if err != nil {
			return err
		}

		res := menu.Result()
		ns = menu.Namespace()

		guard.restorePrompt(menu.Notices())

		// /rename-session may have renamed the session this menu was framed as
		// running inside, so re-read its name before the notices below quote it.
		if cur.curID != "" {
			cur.curName = sessionName(api, cur.curNS, cur.curID)
		}

		next, leave := afterMenu(api, res, cur, host)
		if leave {
			return nil
		}

		cur = next
		status, cur.status = cur.status, ""
	}
}

// afterMenu carries out what the menu resolved to, res, from the framing cur it
// opened with, and returns the next menu's framing; leave reports that tm
// leaves — for the launching shell, or a nested tm for host's.
func afterMenu(api client.API, res tui.Result, cur, host menuState) (next menuState, leave bool) {
	if next, handled, leave := menuAction(api, res, cur); handled || leave {
		return next, leave
	}

	targetID, replay, leave, toMenu := pickTarget(res, cur.curID, cur.curAlt)

	if toMenu || leave {
		noteMenuExit(api, cur.curName, toMenu)

		return menuState{}, leave
	}

	targetNS := res.NS
	if targetID == cur.curID {
		targetNS = cur.curNS
	}

	if host.curID != "" && targetID == host.curID {
		backToHost(cur, host)

		return menuState{}, true
	}

	return relayTo(api, cur, targetNS, targetID, replay, host)
}

// menuAction carries out the menu results that are neither an attach nor a
// plain way out, returning the menu's next framing; handled=false leaves res to
// the caller, and leave=true means leave tm.
func menuAction(api client.API, res tui.Result, cur menuState) (next menuState, handled, leave bool) {
	switch res.Action {
	case tui.ActionKillCurrent:
		// /kill-session aimed at the session this menu sits over: neither an attach
		// nor a plain way out — the session (and whatever of it is on this screen)
		// is being ended deliberately.
		return killCurrentSession(api, cur), true, false
	case tui.ActionServerStopped:
		// The server was stopped while the menu was open: nothing restarts it
		// until tm runs again, so leave.
		if cur.curID != "" {
			_, _ = os.Stdout.Write(attach.RestoreFor(cur.curAlt))
		}

		_, _ = os.Stdout.Write(attach.ServerStoppedNotice())

		return cur, true, true
	case tui.ActionUpgraded:
		// /self-upgrade installed a release and restarted the server from it: start
		// tm again from the new binary, at the top-level menu.
		if cur.curID != "" {
			_, _ = os.Stdout.Write(attach.RestoreFor(cur.curAlt))
		}

		_, _ = os.Stdout.Write(attach.UpgradedNotice(res.Version))

		if err := startAgain(); err != nil {
			fmt.Fprintln(os.Stderr, "tm: run tm again to use the new version:", err)
		}

		return cur, true, true
	case tui.ActionHistory:
		// /history pages a session's log in less, then reopens the menu with the
		// same framing (the session this menu sits over is untouched).
		cur.status = viewSessionHistory(api, res.NS, res.ID)

		return cur, true, false
	case tui.ActionPage:
		// /help and /status page what they show in less the same way.
		if err := page(strings.NewReader(res.Page)); err != nil {
			cur.status = "failed to open the pager: " + err.Error()
		}

		return cur, true, false
	case tui.ActionCopy:
		// /copy copies with the menu out of the way, then reopens it with the
		// same framing; what came of it stays in the scrollback.
		copyItem(api, res.Copy, cur.curID)

		return cur, true, false
	}

	return cur, false, false
}

// relayTo runs the relay on session targetNS/targetID, moving to it from cur
// (the session the menu sat over, if any), and returns the menu's next framing;
// done reports that tm should leave: local input ended, or — for a tm nested
// in session host — a switch to host asked for it.
func relayTo(
	api client.API, cur menuState, targetNS, targetID string, replay bool, host menuState,
) (menuState, bool) {
	targetName := sessionName(api, targetNS, targetID)
	announceAttach(cur.curID, targetID, targetName)

	// curAlt seeds the relay's alt-screen tracking for a resume (no replay,
	// so nothing re-establishes it): the session may still be inside a
	// full-screen app that stays quiet until the next detach. A tm run inside
	// the session may switch the relay elsewhere; the menu then frames that one.
	outcome, alt, aerr := attach.Run(api, targetNS, targetID, attach.Options{
		Replay: replay, InAltScreen: cur.curAlt, Name: targetName, Host: host.curID,
		OnSwitch: func(ns, id string) { targetNS, targetID = ns, id },
	})

	if outcome == attach.OutcomeHost && aerr == nil {
		// The relay reset the terminal on its way out.
		_, _ = os.Stdout.Write(attach.SwitchedNotice(host.curName))

		return menuState{}, true
	}

	return afterRelay(api, targetNS, targetID, alt, outcome, aerr)
}

// backToHost leaves a tm nested in session host's shell for that shell, which
// is what picking host means there: the terminal is reset as a switch resets it
// — when the menu sat over a session, whose screen is still up — and the
// switch is noted.
func backToHost(cur, host menuState) {
	if cur.curID != "" {
		_, _ = os.Stdout.Write(attach.RestoreFor(cur.curAlt))
	}

	_, _ = os.Stdout.Write(attach.SwitchedNotice(host.curName))
}

// menuState is the framing the menu loop reopens with after a relay run: the
// session the menu sits over (empty at the top level) and a status note.
type menuState struct {
	curNS   string
	curID   string
	curName string
	curAlt  bool
	status  string
}

// afterRelay folds a relay run's outcome into the menu's next framing; done
// reports that local input ended (the terminal went away), so tm should leave.
//
// A relay error means the worker was unreachable (a dead session): reap it so
// it stops reappearing in the menu — otherwise re-selecting it bounces back
// forever — and note it on the reopened top-level menu. OutcomeMenu (Ctrl-\)
// reopens the menu framed as in-session, so esc resumes and a pick switches,
// remembering whether the session left the terminal on the alt screen so a
// following /detach-session resets it correctly. OutcomeSessionExited falls
// back to the top-level menu — the session is gone and its relay already reset
// the terminal — so the user can pick or start another session instead of
// leaving tm.
func afterRelay(
	api client.API, targetNS, targetID string, alt bool,
	outcome attach.Outcome, aerr error,
) (menuState, bool) {
	switch {
	case aerr != nil:
		return menuState{status: afterAttachError(api, aerr)}, false
	case outcome == attach.OutcomeMenu:
		return menuState{
			curNS: targetNS, curID: targetID, curName: sessionName(api, targetNS, targetID), curAlt: alt,
		}, false
	case outcome == attach.OutcomeSessionExited:
		return menuState{}, false
	case outcome == attach.OutcomeServerStopped:
		_, _ = os.Stdout.Write(attach.ServerStoppedNotice())

		return menuState{}, true
	default:
		return menuState{}, true
	}
}

// noteMenuExit writes the scrollback notice for the plain ways out of the menu
// loop. Detaching from a session (/detach-session inside one) drops to the
// top-level menu with the session still running rather than leaving tm —
// pickTarget already reset the terminal, and the note keeps the detached
// session's name in the scrollback above the reopened menu (whose fresh line
// the notice's trailing newline also provides). Otherwise tm is left for the
// launching shell (/exit / Ctrl-D, esc or top-level /detach-session), and the
// departure is noted — with how many sessions are left running behind it — so
// it stays in the scrollback.
func noteMenuExit(api client.API, curName string, toMenu bool) {
	if toMenu {
		_, _ = os.Stdout.Write(attach.DetachedSessionNotice(curName))

		return
	}

	_, _ = os.Stdout.Write(attach.ExitedNotice(liveSessions(api)))
}

// liveSessions counts the sessions still running once tm leaves: this
// machine's, namespace by namespace, and those of the connected namespaces of
// other machines, as the server last heard. Not through "*", which would bring
// up every remote namespace to list it.
func liveSessions(api client.API) (local, remote int) {
	list, _ := api.Namespaces()

	for _, ns := range list {
		if ns.IsRemote() {
			remote += ns.Sessions

			continue
		}

		sessions, _ := api.Sessions(ns.ID)
		local += len(sessions)
	}

	return local, remote
}

// killCurrentSession ends the session the menu was framed inside and returns
// the menu's next framing. On success the terminal is reset the way the
// session-exited path does (the relay left the session's screen up for the
// menu) and the kill is noted, so the top-level menu reopens on a clean screen
// with the notice in the scrollback above it. On failure the session may still
// be running, so the menu stays framed inside it with the reason in its header.
func killCurrentSession(api client.API, cur menuState) menuState {
	if err := api.KillSession(cur.curNS, cur.curID); err != nil {
		cur.status = "failed to kill session: " + err.Error()

		return cur
	}

	_, _ = os.Stdout.Write(attach.RestoreFor(cur.curAlt))
	_, _ = os.Stdout.Write(attach.KilledCurrentSessionNotice(cur.curName))

	return menuState{}
}

// viewSessionHistory pages a session's history (see viewHistory) and returns
// the status to reopen the menu with — empty on success, the failure otherwise,
// so a pager that could not start (say, less not on PATH) is reported rather
// than silently swallowed.
func viewSessionHistory(api client.API, ns, id string) string {
	if err := viewHistory(api, ns, id); err != nil {
		return "failed to view history: " + err.Error()
	}

	return ""
}

// viewHistory pages a session's history (see page). It is how /history shows a
// session's past output, the way `git show` opens its output in a pager:
// everything that scrolled off the session's screen, then what the screen shows
// now (see client.API.History).
func viewHistory(api client.API, ns, id string) error {
	if isRemote(api, ns) {
		return viewRemoteHistory(api, ns, id)
	}

	hist, err := api.History(ns, id)
	if err != nil {
		return err
	}

	defer func() { _ = hist.Close() }()

	return page(hist)
}

// isRemote reports whether namespace ns lives on another machine.
func isRemote(api client.API, ns string) bool {
	list, _ := api.Namespaces()

	for _, n := range list {
		if n.ID == ns {
			return n.IsRemote()
		}
	}

	return false
}

// recentHistory is how much of a remote session's history is fetched before
// the pager opens: a few thousand lines, which a slow link brings in a moment.
const recentHistory = 256 << 10

// historyPrompt is less's prompt over a remote session's history: on the
// recent part it says how to reach the rest (":n", the next file), on the
// whole it says so. In a less prompt "?x" asks whether there is a next file,
// and ":" and "." are its else and end, so the ":" meant as text is escaped.
const historyPrompt = `-Ps?xrecent history - \:n for all of it:all history.`

// viewRemoteHistory pages the history of a session on another machine, whose
// whole log may take a slow link a long while. It fetches the recent end
// first and opens the pager at its bottom — where the session is now, and what
// one usually came to read — while the whole history is fetched behind it, as
// the pager's next file. A history short enough to arrive whole is paged as a
// local one is.
func viewRemoteHistory(api client.API, ns, id string) error {
	recent, partial, err := api.HistoryTail(ns, id, recentHistory)
	if err != nil {
		return err
	}

	defer func() { _ = recent.Close() }()

	if !partial {
		return page(recent)
	}

	// The pager needs files to move between. They hold what the session
	// printed, so they are the user's alone and gone once the pager is.
	dir, err := os.MkdirTemp("", "tm-history-")
	if err != nil {
		return err
	}

	defer func() { _ = os.RemoveAll(dir) }()

	recentPath, allPath := filepath.Join(dir, "recent"), filepath.Join(dir, "all")

	if err := saveTo(recentPath, recent); err != nil {
		return err
	}

	all, err := api.History(ns, id)
	if err != nil {
		return pageFiles("+G", recentPath)
	}

	fetched := make(chan struct{})

	go func() {
		defer close(fetched)

		_ = saveTo(allPath, all)
	}()

	// Closing the stream stops the fetch, if the pager is left before it ends.
	defer func() {
		_ = all.Close()

		<-fetched
	}()

	return pageFiles("+G", historyPrompt, recentPath, allPath)
}

// saveTo writes r to a new file at path, readable by the user alone.
func saveTo(path string, r io.Reader) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}

	_, err = io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}

	return err
}

// page shows r in less, connected to the terminal, and returns once the user
// quits the pager. It backs /history, /help and /status, whose text can run
// longer than the terminal is tall. The text is clean text and color; the -R
// flag passes the color escapes through so it renders in color rather than as
// literal escape sequences.
//
// It can only run once the menu (or relay) has released the terminal: less
// takes it over wholesale, reading keys from the terminal itself since its input
// is r.
func page(r io.Reader) error {
	cmd := launch.Command("less", []string{"-R"}, nil)
	cmd.Stdin = r
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	return cmd.Run()
}

// pageFiles is page for files, with the options and files in args: less reads
// them itself, and moves between them.
func pageFiles(args ...string) error {
	cmd := launch.Command("less", append([]string{"-R"}, args...), nil)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	return cmd.Run()
}

// announceAttach writes the terminal reset and status notice for moving the relay
// onto targetName. Switching to a different session (curID set and != target): the
// relay left this session's screen up so the menu could open inline over it, so
// reset the terminal (leave the alternate screen, mouse modes, scroll region, …)
// and return to column 0 before the target's window replays, so the replay lands
// from a known column. Entering a session from the top-level menu (curID == "") is
// a fresh attach with nothing to undo. Resuming the same session (curID ==
// targetID) keeps the screen as-is — the point of the inline menu — so it says
// nothing.
func announceAttach(curID, targetID, targetName string) {
	switch {
	case curID != "" && targetID != curID:
		_, _ = os.Stdout.Write(attach.SwitchReset)
		_, _ = os.Stdout.Write(attach.SwitchedNotice(targetName))
	case curID == "":
		_, _ = os.Stdout.Write(attach.EnteredNotice(targetName))
	}
}

// promptGuard keeps the inline menu from swallowing the shell's prompt when it
// opens over a live session (Ctrl-\). Bubble Tea's inline picker takes over the
// line the cursor is on — the prompt line — and erases that whole block when it
// tears down, so without this the prompt vanishes on esc. The zero value is an
// inactive guard (used at the top level), whose methods are no-ops so the menu
// opens exactly as before.
type promptGuard struct {
	active bool
}

// openMenuOverSession arms a guard for a menu about to be drawn over the live
// session curID: it saves the cursor (DECSC) and pushes the picker onto a fresh
// line below the prompt, so the picker erases only its own lines. The inline
// picker never enters the alternate screen, so Bubble Tea leaves the saved cursor
// alone (it only saves/restores the cursor when toggling the alt screen). Inactive
// at the top level (curID == ""), where there is no prompt to protect.
func openMenuOverSession(curID string) promptGuard {
	if curID == "" {
		return promptGuard{}
	}

	_, _ = os.Stdout.Write([]byte("\x1b7\n")) // DECSC, then a spacer line for the picker

	return promptGuard{active: true}
}

// restorePrompt returns the cursor to where the prompt left it (DECRC) once the
// picker has torn down. The picker drew (and erased) below the saved position, so
// the prompt itself is intact and resuming the session leaves the screen exactly
// as it was, the way fzf does on esc. A switch or detach reuses the same restore;
// the target's replay (or the launching shell) then takes the screen from there.
//
// Notices the menu printed (renames, kills, cleared histories) need more work:
// Bubble Tea inserts them
// directly above its picker, and the guard put the picker below the prompt — so
// they land between the prompt and the picker, where the resumed session's very
// next output would overwrite them, with the cursor sitting confusingly one line
// above them. So they are moved: the notice rows below the prompt are deleted,
// blank rows are inserted above the prompt (pushing it down), the notices are
// rewritten there, and the cursor ends back on the prompt — leaving the notices
// in the scrollback above it, the same trail the attach/detach notices leave.
// Everything is cursor-relative: only the terminal's DECSC register knows where
// the prompt is.
func (g promptGuard) restorePrompt(notices []string) {
	if !g.active {
		return
	}

	if len(notices) == 0 {
		_, _ = os.Stdout.Write([]byte("\x1b8")) // DECRC

		return
	}

	k := strconv.Itoa(len(notices))

	var b strings.Builder

	// The final cursor target — the prompt's row once the notices are inserted
	// above it, at the prompt's original column — is re-saved (DECSC) before any
	// line surgery: inserting and deleting lines moves the cursor to the first
	// column on VT/xterm-family terminals, so the column only survives the
	// surgery inside the terminal's save register.
	b.WriteString("\x1b8") // DECRC: onto the prompt row
	b.WriteString("\x1b[")
	b.WriteString(k)
	b.WriteString("B")     // down to where the prompt is about to land
	b.WriteString("\x1b7") // DECSC: re-save — the session resumes here
	b.WriteString("\x1b[")
	b.WriteString(k)
	b.WriteString("A")      // back up onto the prompt row
	b.WriteString("\x1b[B") // down onto the first notice row
	b.WriteString("\x1b[")
	b.WriteString(k)
	b.WriteString("M")      // delete the notice rows below the prompt
	b.WriteString("\x1b[A") // up onto the prompt row
	b.WriteString("\x1b[")
	b.WriteString(k)
	b.WriteString("L")  // insert blanks above it, pushing the prompt down
	b.WriteString("\r") // column 0 for the rewrite (IL may already have)

	for i, n := range notices {
		if i > 0 {
			b.WriteString("\r\n")
		}

		b.WriteString(n)
	}

	b.WriteString("\x1b8") // DECRC: cursor right after the prompt

	_, _ = os.Stdout.Write([]byte(b.String()))
}

// runInSession handles tm launched from inside session host's shell. The menu
// here drives the outer relay: picking another session asks the current
// session's worker to hand that relay over (a switch), while esc or
// /detach-session just leaves this inner tm, dropping back into the session.
//
// A relay that came in through a shared namespace can't reach a session outside
// it, so the server refuses such a switch, and this tm attaches the session
// itself, nested in host's shell, the way ssh runs a shell inside another (see
// runNested). Either way, while it runs it holds the menu key: the terminals
// attached to host pass Ctrl-\ through to it, so the menu that opens is the
// innermost tm's.
func runInSession(api *client.Client, host string) error {
	// An older server doesn't know the request; the outer relay keeps the key.
	_ = api.Hold(host)

	defer func() { _ = api.Release() }()

	cur := currentSession(api)

	// The worker sets TM_NAMESPACE to the session's namespace, which the menu
	// is framed in anyway; it matters only when the session is gone.
	ns, status := startNamespace(api)

	menu, err := showMenu(api, status, ns, cur)
	if err != nil {
		return err
	}

	res := menu.Result()

	if res.Action == tui.ActionSwitch {
		// Hand the relay to the target. Non-fatal — if the current session's worker
		// can't be reached the user just stays put.
		tgt := proto.SwitchTarget{NS: res.NS, ID: res.ID, Name: sessionName(api, res.NS, res.ID)}

		serr := api.SwitchSession(cur.curID, tgt)
		if proto.IsOutOfReach(serr) {
			return runNested(api, cur, res.NS, res.ID)
		}

		if serr != nil {
			fmt.Fprintln(os.Stderr, "tm: switch session:", serr)
		}
	}

	if res.Action == tui.ActionKillCurrent {
		// Killing the session this tm runs inside takes its shell — and with it
		// this very process — down; the outer relay sees the session end and falls
		// back to its menu. Error reporting is best-effort: on success this process
		// is usually gone before KillSession even returns.
		if kerr := api.KillSession(res.NS, res.ID); kerr != nil {
			fmt.Fprintln(os.Stderr, "tm: kill session:", kerr)
		}
	}

	if res.Action == tui.ActionUpgraded {
		// This inner tm runs once and returns: the next one is the new version.
		_, _ = os.Stdout.Write(attach.UpgradedNotice(res.Version))
	}

	if res.Action == tui.ActionHistory {
		// Page the chosen session's log in less, then drop back to the shell this
		// inner tm was launched from (this menu runs once and returns).
		if herr := viewHistory(api, res.NS, res.ID); herr != nil {
			fmt.Fprintln(os.Stderr, "tm: view history:", herr)
		}
	}

	if res.Action == tui.ActionPage {
		if perr := page(strings.NewReader(res.Page)); perr != nil {
			fmt.Fprintln(os.Stderr, "tm: open the pager:", perr)
		}
	}

	if res.Action == tui.ActionCopy {
		// This inner tm is a command run in the session's shell: the copy's
		// line is one of its output, as at the top level.
		copyItem(api, res.Copy, "")
	}

	return nil
}

// runNested runs tm nested inside the shell of session host, on its terminal,
// starting attached to session ns/id: the terminal outside reached host through
// a shared namespace and can't reach ns/id itself. It is a whole tm, menu and
// relay, like one run from a plain shell; leaving it — or picking host — returns
// to host's shell.
func runNested(api client.API, host menuState, ns, id string) error {
	host.curID = os.Getenv(config.EnvSession) // even when host's record is gone

	return menuLoop(api, host, ns, id)
}

// currentSession is the session this tm runs inside, from the marker the worker
// sets in every session shell's environment (config.EnvSession). Its name and
// namespace come from the session itself; if it is gone, only the id is known.
func currentSession(api client.API) menuState {
	cur := menuState{curID: os.Getenv(config.EnvSession)}

	if s, err := api.Session(os.Getenv(config.EnvNamespace), cur.curID); err == nil {
		cur.curNS, cur.curName = s.Namespace, sessionName(api, s.Namespace, s.ID)
	}

	return cur
}

// showMenu prunes dead sessions, runs the interactive menu once in namespace ns
// ("" for the default), and returns the menu as it ended: what the user chose,
// the namespace it ended in, and the notices it printed above its picker
// (renames, kills, cleared histories), which runMenu repositions when the menu
// sat over a session (see promptGuard). A non-empty curID frames the menu as
// running inside that session — and in its namespace — even though this process
// has no $TM_SESSION: runMenu uses it to reopen the menu as in-session after
// Ctrl-\.
func showMenu(api client.API, status, ns string, cur menuState) (tui.Model, error) {
	_, _ = api.Reap()

	m := tui.New(api).WithOrigin(origin()).WithUpgrader(newUpgrader()).WithSaveNamespace(saveNamespace).
		WithRecent(recentUses(), useRecent)
	if svc, err := newService(); err == nil {
		m = m.WithService(svc)
	}

	if ns != "" {
		m = m.WithNamespace(ns)
	}

	if cur.curID != "" {
		m = m.WithCurrentSession(cur.curNS, cur.curID, cur.curName)
	}

	if status != "" {
		m = m.WithStatus(status)
	}

	final, err := tea.NewProgram(m).Run()

	m.Close()

	if err != nil {
		return tui.Model{}, err
	}

	model, _ := final.(tui.Model)

	return model, nil
}

// startNamespace is the namespace tm opens in: the one TM_NAMESPACE names when
// it is set (see resolveNamespace), else the one the menu was last switched to,
// else "" for the default. A TM_NAMESPACE that names none opens the default
// namespace, with why as the menu's status.
func startNamespace(api client.API) (ns, status string) {
	if val := os.Getenv(config.EnvNamespace); strings.TrimSpace(val) != "" {
		ns, err := resolveNamespace(api, val)
		if err != nil {
			return "", err.Error()
		}

		return ns, ""
	}

	return lastNamespace(), ""
}

// lastNamespace is the namespace the menu was last switched to (see
// saveNamespace), or "" when it never was.
func lastNamespace() string {
	p, err := config.New()
	if err != nil {
		return ""
	}

	return store.New(p).LastNamespace()
}

// saveNamespace remembers ns as the namespace the menu was last switched to,
// so the next tm opens in it. Best effort: failing, the next tm opens in the
// default namespace.
func saveNamespace(ns string) {
	if p, err := config.New(); err == nil {
		_ = store.New(p).SaveLastNamespace(ns)
	}
}

// recentUses is what the menu's rows were last used for, most recent first
// (see store.Store.Recent).
func recentUses() []string {
	p, err := config.New()
	if err != nil {
		return nil
	}

	return store.New(p).Recent()
}

// useRecent remembers that the menu's row for key was used now, so the next
// menu lists it first. Best effort: failing, the order is just older.
func useRecent(key string) {
	if p, err := config.New(); err == nil {
		_ = store.New(p).UseRecent(key)
	}
}

// resolveNamespace turns the value of config.EnvNamespace into the id of the
// namespace tm opens in, or "" for the default one. The value is a namespace's
// name or a prefix of its id ("*" for every session); a name no namespace has
// yet makes that namespace, so `TM_NAMESPACE=work tm` starts in work whether or
// not it exists, and a value matching several namespaces is an error naming them.
func resolveNamespace(api client.API, val string) (string, error) {
	val = strings.TrimSpace(val)
	if val == "" {
		return "", nil
	}

	if val == proto.AllNamespaces {
		return val, nil
	}

	list, err := api.Namespaces()
	if err != nil {
		return "", err
	}

	ns, found, err := client.ResolveNamespace(list, val)
	if err != nil {
		return "", err
	}

	if !found {
		if ns, err = api.CreateNamespace(val); err != nil {
			return "", err
		}
	}

	return ns.ID, nil
}

// sessionName resolves a session to the label it is shown with in the
// in-session header and the notices — its name, with the start of its id when
// another session of its namespace shares the name (see client.SessionLabel) —
// or "" if the session is gone.
func sessionName(api client.API, ns, id string) string {
	l, _ := client.SessionLabel(api, ns, id)

	return l
}

// afterAttachError reaps the session whose relay just failed to connect and
// returns the status to show on the reopened menu.
func afterAttachError(api client.API, relayErr error) string {
	if n, _ := api.Reap(); n > 0 {
		return "removed " + reapNoun(n)
	}

	return "session ended: " + relayErr.Error()
}

// reapNoun renders a count of removed-because-unreachable sessions for the status
// line, e.g. "1 unreachable session" or "3 unreachable sessions".
func reapNoun(n int) string {
	if n == 1 {
		return "1 unreachable session"
	}

	return strconv.Itoa(n) + " unreachable sessions"
}
