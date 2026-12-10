# Design

How tm works and why. For using it, see the [README](README.md).

## Goals

- A session works just like a normal shell, and keeps running after you close the terminal.
- No key-bindings to learn for scrolling, panes or windows: the terminal's own scrollback works,
  and tm stays out of the way of modern terminal applications.
- One command with no arguments for daily use. `tm` opens an
  [interactive menu](https://github.com/charmbracelet/bubbletea) listing the sessions and commands,
  filtered with VS Code-like [fuzzy search](https://github.com/sahilm/fuzzy) — typing the letters
  of a command in order finds it (`ds` finds `/detach-session`), and a leading `/` lists only the
  commands. Only `tm server`, `tm service`
  and `tm version` take arguments.
- Use a machine's shells from another machine as if they were local, with no SSH server, port
  forwarding or account to set up.

## Client, server and workers

Like tmux, tm is a client and a server: `tm` is the client, and a background server, one per
`TM_HOME`, keeps the session list and serves every `tm` you open. Unlike tmux, the shells don't
live in the server. Each session runs in its own background process, its *worker*, so neither a
server crash nor an upgrade kills your shells:

- `tm` starts the server when it isn't running, so there is nothing to set up.
- If the server crashes, every attached `tm` prints `[tm reconnecting...]`, starts a new one and
  redraws its session where it was; a session's worker restarts it too, when no `tm` is around.
  The new server takes the running sessions over.
- `tm server --stop` (or the menu's `/stop-server`) stops the server, and only the server: the
  sessions keep running, an attached `tm` prints `[tm server stopped]` and leaves, and the next
  `tm` starts a server again.
- `tm server --restart` restarts the server from the `tm` binary — after you upgraded it, say. It
  keeps its process, so a service manager running it carries on, and every attached `tm`
  reconnects to its session, as after a crash.
- `tm server` runs the server in the foreground, and `tm server --detach` starts it in the
  background, unless it is running, and returns once it answers.

A reboot ends every session's shell, but not the session: the server comes back with the next
`tm`, or at login with [a service](#starting-at-login), and [restarts](#restarting-sessions) them.

### Who starts the server

`tm` doesn't start the server as a process of its own: it asks the system's service manager to,
and the server starts the workers. Detaching a process (`setsid`, reparenting to init) only keeps
it from being hung up when its terminal closes. The process stays in the group the OS keeps for
the app it was started from — a *coalition* on macOS, a cgroup on Linux — and the OS can kill that
group whole:

- macOS kills an app's whole coalition when the app is force quit. A server started from VS Code's
  terminal, and every session's worker that server started, went down with VS Code. While such
  processes live, the Dock can keep showing the app as running after it quit, inviting just that.
- On Linux, systemd-oomd kills a whole cgroup under memory pressure: a terminal app's, with every
  session started from it.

So `tm` starts the server the way a service manager starts services, in a group of its own:

- On macOS, launchd starts it: the [agent](#starting-at-login) when it is installed, otherwise a
  job `tm` loads from `~/.tm/server.plist` (`io.github.ysmood.tm-server`, `tm-<hash>-server` for
  another home), kept loaded until you log out.
- On Linux, the user's systemd starts it: the [unit](#starting-at-login) when it is installed,
  otherwise a transient unit `tm-server-<random>.service`. systemd keeps a stopped one listed until
  the last session started under it ends.
- Where there is no service manager to ask — a Linux without a user systemd, as in most containers,
  Windows — or it refuses, `tm` starts the server itself, as a detached process, and says why in
  `~/.tm/server.log`. `TM_DIRECT_SERVER=1` has it always do so.

### Restarting sessions

A session ends when its shell exits or it is killed (`/kill-session`), and its worker then removes
it. A session whose worker died without ending it (a reboot, a crash, `kill -9`) is restarted as
soon as the server notices — when it starts, or when the worker's connection to it drops:

- A new shell starts in the directory the old one last worked in (or the program in its
  foreground, as the session lists show), else where the session started, else the home directory.
  It gets the server's environment, as a session created from another machine does: the one the
  session was created with isn't kept.
- Its history carries on in the same `std.log`, with what its screen last showed and a dim
  `[tm restarted this session]` line added. The worker saves the directory (`cwd`) and the screen
  (`screen.log`) in the session's directory every 2 seconds, when they changed, so what happened
  in the last moments before the machine went down can be lost. Programs that ran in the shell
  aren't brought back.
- A session whose worker dies again within a minute of a restart, or that fails to start, is
  removed instead, so one that can't stay up isn't restarted for ever.

tm knows a worker is dead because its `worker.lock` is no longer locked — the OS drops the lock
however the process ends — so this holds even when the old process id has since been reused by an
unrelated process.

### Sockets

The server and the workers listen on unix sockets under `/tmp/tm-<uid>` (`~/.tm/sock` on Android,
such as in Termux, where an app can't use `/tmp`), which must be a directory only you can open (tm
refuses to use it otherwise). The server's socket is named after its home, so two `TM_HOME`s get
a server each. Move the directory with `TM_RUNTIME` (say, onto a per-user runtime tmpfs); every
`tm` that talks to the same home must resolve it to the same path, so set it in a shared profile
rather than per command.

## Storage

All state is plain files under one directory (`~/.tm` by default, `TM_HOME` to override), one
directory per session:

```
~/.tm/server.lock                          # held by the running server
~/.tm/server.log                           # the server's own diagnostics
~/.tm/server.plist                         # macOS: the launchd job the server is started with
~/.tm/last-namespace                       # the namespace tm opens in, the one last switched to
~/.tm/recent                               # the menu rows used last, newest first
~/.tm/namespaces/<namespace_id>/meta.json  # the namespace's name
~/.tm/sessions/<session_id>/meta.json      # name, namespace id, shell, cwd, pids
~/.tm/sessions/<session_id>/std.log        # the session's history: every line that scrolled off its screen
~/.tm/sessions/<session_id>/worker.log     # the session's background process's own diagnostics
~/.tm/sessions/<session_id>/worker.lock    # locked while the background process runs
```

Everything a session owns lives in its own directory, so a session is one self-contained thing to
look at, copy, or delete. There is no database.

tm doesn't migrate this directory between versions: if a new version can't read it, remove `~/.tm`
and start fresh.

## Starting at login

`tm service install` (or the menu's `/service`) has the server start at login, and starts it;
`tm service` says whether it is installed and running; `tm service uninstall` stops that. It uses
what the system has:

| OS      | Service manager | What `tm service install` adds                                            |
| ------- | --------------- | ------------------------------------------------------------------------- |
| macOS   | launchd         | the agent `~/Library/LaunchAgents/io.github.ysmood.tm.plist`              |
| Linux   | systemd         | the user unit `~/.config/systemd/user/tm.service`                         |
| Windows | the registry    | the value `tm` under `HKCU\Software\Microsoft\Windows\CurrentVersion\Run` |

- The service runs the `tm` you installed it with, and keeps the `PATH`, shell and locale of the
  shell you installed it from: a session created from another machine starts with them. Run
  `tm service install` again after moving tm, or to pick up changes; `tm service` says when it is
  out of date.
- A service is per `TM_HOME`: another home's is named `tm-<hash>` instead of `tm`.
- On Linux, a user's systemd runs from login to logout. To start the server at boot, before you
  log in, and keep it after you log out, run `loginctl enable-linger`; `tm service` says when
  lingering is off.
- The service only starts the server; the server is the same as one `tm` started. On macOS and
  Linux, stopping the service (`systemctl --user stop tm`, uninstalling it) ends the server the way
  a crash does, so the sessions keep running and a new server takes over. `tm server --stop` stops
  it for good.
- On Windows the entry runs `tm server --detach`, so a console window flashes at login.
- If a server `tm` started is already running when you install the service, it keeps serving; the
  service starts the next one.

## The menu

- Inside a session, `Ctrl-\` opens the menu over it. `esc` resumes the session right where you
  left off; `Ctrl-\` again (`/detach-session`) detaches back to the top-level menu, the session
  still running. At the top level, `esc`, `Ctrl-D` or `Ctrl-\` leave tm (`/exit`).
- `tm` run inside a session opens its menu inline there, framed in that session. While it runs,
  `Ctrl-\` is its: the key goes to the innermost tm, so it closes that menu rather than opening the
  outer one.
- In every list, what you used last comes first, as in VS Code's quick picks: a session you
  attached or picked, a namespace you switched to or picked, a command or an action you picked from
  its list. The main menu keeps its sessions above its commands, so it opens on the session you
  used last and Enter goes back to it; Ctrl-G opens on the namespace you were in before. Typing
  keeps a recent row first when it matches from the start of a word (`s` lifts a recent
  `/share-namespace`, `h` does not); the rest follow by how well they match. A command's shortcut
  doesn't count as a use. Rows an Enter out of habit would regret are never remembered, so they
  never come first: `/exit`, `/detach-session`, `/stop-server`, rotating or no longer sharing an
  address, and uninstalling the service.
- Leaving tm prints how many sessions it left running, e.g. `[tm exited, 2 sessions still running]`,
  and apart, when the connected namespaces of other machines have some:
  `[tm exited, 1 local, 2 remote sessions still running]`. A remote namespace is counted only
  while connected; leaving tm doesn't connect one to count it.
- Every change a command makes is noted above the menu — `[tm renamed session <old> -> <new>]`,
  `[tm killed session <name>]`, ... — the same way tm notes attaching, switching and detaching, so
  it stays in your scrollback.
- The menu renders inline, not on the alternate screen. Output that grows with its content —
  `/help`, `/status`, `/history` — opens in `less` instead, so a long page scrolls rather than
  running off the top of a short terminal; quitting it (`q`) returns to the menu.
- Pasting works in the filter and in every prompt, with the line breaks a copy picked up dropped:
  your terminal's paste (`Cmd-V` on macOS, `Ctrl-Shift-V` on Linux, `Ctrl-V` in Windows Terminal),
  or `Ctrl-V` where the terminal leaves it to tm, which reads the clipboard of the machine tm runs
  on (on Linux through `wl-paste`, `xclip` or `xsel`).

## Sessions

- A new session is made in two steps. First, where it starts: a picker of directories with the one
  you are in on top — the directory of the session the menu is open over, as tmux's
  `new-window -c "#{pane_current_path}"`, else where tm was started — then the sessions'
  directories, those new sessions started in lately (kept in `recent`) and zoxide's, when it is
  installed. Typed letters fuzzy-match the listed directories' whole paths, so `crust` finds
  `~/repos/crustdata/carbon-infra`. Typing a path (`/` or `~` first) browses the file system
  instead, its last element fuzzy-matched against the names in the folder before it:
  `~/repos/crustdata/inf` finds `carbon-infra`. `Tab` completes as zsh does: it fills in the
  highlighted directory with a dim `/`, not confirmed yet, and pressed again confirms it, listing
  what is inside; so does typing `/`. `Down`/`Up` (or `Ctrl-N`/`Ctrl-P`, `Ctrl-J`/`Ctrl-K`) move through the rows filling each in.
  A session in a namespace on another machine starts there, and the picker works on that
  machine's directories the same way: its sessions' directories at once, then its home directory,
  those sessions were started in there lately and its zoxide's once it has said them, and a typed
  path browses its file system, `~` being its home directory. tm asks the other machine in the
  background and keeps each answer while the menu is open, so a directory is asked about once and
  typing never waits for the link. A machine that can't say — an older tm — is offered its
  sessions' directories, and a typed absolute path as it is.
- Then its name: the directory's last two path elements (`~/repos/ysmood/tm/pkg` is `tm/pkg`), or
  the current time, and selected whole: `Enter` takes it, typing replaces it, and the arrow keys
  keep it to edit. `Esc` goes back to the directory. Renaming only changes the label, the session keeps running.
- A session's row in the menu shows where it is working now, as tmux's pane path does: the
  directory of the program in its foreground (the shell at its prompt), read from the OS each time
  the list is drawn. Where that can't be read (Windows), it shows where the session started.
- Renaming refuses a name another session of the namespace holds. Should two still share one — a
  name typed for a new session, or the sessions a dropped namespace moved in — each is shown with
  the start of its id, e.g. `api (3f2a)`, in the menu, `/status` and the notices; typing that picks
  it.
- A session's shell starts with the environment of the tm that made it, with `TERM_PROGRAM=tm`
  and tm's `TERM_PROGRAM_VERSION`, as tmux's panes get `TERM_PROGRAM=tmux`: what runs in it talks
  to tm's screen, not the terminal tm was started in. That also keeps macOS's shells from loading
  Terminal.app's `/etc/zshrc_Apple_Terminal`, which would save and restore the tab's state from
  every session started in it, overwriting each other's. The `TMUX` of a tmux tm was started in is
  dropped, so tmux run in a session isn't nested in it.
- Exiting the shell (`exit`, `Ctrl-D`) ends the session for good and returns you to the menu rather
  than out of tm. `/detach-session` leaves it running.
- `/kill-session` terminates the shell and removes the session, scrollback and all. The session you
  are inside is offered too, marked `current` — handy when its shell is stuck; killing it drops you
  back to the top-level menu (a `tm` run from inside the session goes down with the shell, and the
  outer terminal falls back to the menu the same way).

## Attaching

- Attaching redraws the session's screen exactly as it stands — text, colors, links, cursor
  position — with a screenful of its history above it in your terminal's scrollback, so you land on
  the screen you left however long the session has run, and a program in the middle of redrawing
  itself carries on from the right place. The rest of the history stays in the log file, where tm
  never has to stream it to your terminal.
- If the session is inside a full-screen app (lazygit, vim, htop, ...), attaching hands the terminal
  back to it: the app's screen and modes are restored and the app is prompted to repaint, so you
  land back in its UI rather than on a mix of history and stale paint.
- Picking a session while inside one switches to it instead of nesting — unless the terminal can't
  reach it (see [Reaching further](#reaching-further)).
- Any number of terminals can attach to the same session at once — from other windows, or other
  machines. They all show the same shell, and whatever any of them types goes to it. The session
  takes the size of the terminal that was active last (typing, attaching or resizing), so a
  full-screen app redraws for it; the others see its layout until they type. A terminal that can't
  keep up with a chatty session — a slow link, say — skips ahead to a fresh paint of the screen
  once it is half a second behind, instead of slowing the others down or showing what is long
  past; what it skipped is still in the session's history.

## History

History is what your terminal's own scrollback would hold. tm keeps a copy of each session's
screen — a small terminal emulator, fed the same output your terminal gets — and a line is recorded
in `std.log` only when it scrolls off the top of that screen, or when the screen is cleared (`clear`
and `Ctrl-L` keep what was on screen, as tmux does). A program that redraws in place — a shell
prompt, a progress bar, an inline UI like Claude Code repainting itself — changes the screen but
adds nothing to the history, and a full-screen app (vim, htop, ...) never does. Like a reflowing
terminal, resizing re-wraps long lines to the new width, and a wrapped line is recorded as the one
line it is. Hyperlinks (OSC 8) are kept with their text.

- `/history` opens the log, then what the screen shows now, in `less -R`, the way `git show` pages
  its output: scrollable, searchable, colors kept. The session and your screen are not disturbed.
- A log is capped at 500 MiB, so a session that prints forever can't fill the disk: past that, its
  oldest lines are dropped, keeping the newest 250 MiB.
- `/clear-history` truncates the log, blanks tm's copy of the screen and deletes its saved copy, so
  nothing of the session's past is left on disk or in memory — for when a secret was echoed to the
  terminal. The session keeps running. Re-attaching before it has printed anything new shows a dim
  `[tm history cleared here - might need to press enter for a prompt]` line instead of a blank
  screen, since the shell prints its prompt only when asked.

## Namespaces

A namespace groups sessions; the menu shows only the current namespace's sessions.

- The default namespace is named after the machine (its hostname, e.g. `laptop`), and can't be
  dropped. The `*` namespace shows every session: this machine's, and those of the namespaces
  connected from other machines, marked `@`.
- tm stays in the namespace you switched to: coming back from a session keeps it, and the next `tm`
  opens there again (`last-namespace`). `TM_NAMESPACE` overrides that, and new sessions land in it.
  It takes a name or the first few characters of an id — `TM_NAMESPACE=work tm` starts in `work`,
  creating it if there is none; a value that matches more than one namespace is refused with the
  candidates listed.
- Each namespace has a name, which you can change, and a fixed id (a UUID) that its sessions refer
  to it by, so renaming never moves them. Names are unique among your namespaces; should two on
  screen ever share one (yours and a connected one, say), each is shown with the start of its id,
  e.g. `work (3f2a)`.
- Dropping a namespace moves its sessions, still running, to the default namespace. Dropping a
  shared namespace stops sharing it first; dropping one connected from another machine only forgets
  it here.

## Sharing

A shared namespace works in another machine's menu like one of its own: its sessions are listed,
and attaching, creating, renaming and killing them all work. A session created from another machine
starts in the directory picked there, and is named after it; one this machine doesn't have is
replaced by the directory of the namespace's newest session. That directory then leads the other
machine's picker, among those sessions were started in lately.

Connections go over [tailcat](https://github.com/tailscale/tailcat). They start through Tailscale's
public relays, which see when you connect but not what you send, and go direct when the network
allows. Set `TM_DERP_MAP_URL` to use a relay list of your own instead.

What crosses between machines is compressed with zstd, which a terminal's repetitive output takes
to a half or a quarter of its size, so a slow link falls behind less. Nothing is held back to
compress it better: output leaves as soon as the link is free, and only what piled up behind a
busy link is compressed together.

A slow link is otherwise made up for where it shows:

- A terminal says how much output it has shown, and is sent no more than 64 KiB ahead of that. What
  a slow link can't carry yet waits with the session, which skips it once it is stale (see
  Sessions), instead of in buffers along the way where nothing could: so the screen stays within
  about half a second of the session, and Ctrl-C isn't stuck behind a flood. The other side of it
  is that output crosses a distant link no faster than 64 KiB per round trip; a flood faster than
  that is skipped to its end rather than shown line by line.
- A session that has stopped answering says so: typing into one that stays silent for three
  seconds puts `tm: no response for 3s` over the top right corner of the screen, counting, until
  it answers again and the screen is painted afresh. (After 30 seconds of silence tm reconnects,
  as it does when its server is lost.)
- Attaching to a session on another machine takes one round trip before its screen starts to
  arrive: the connection is dialed ahead of need, and the request goes out with the greeting.
- `/history` on a session of another machine opens at once on the recent end of a long history,
  at its bottom, while the whole of it is fetched behind: `:n` in the pager moves to it.

### The address

`/share-namespace` shows the namespace's address; `/connect` on another machine takes it (line
breaks a copy picked up are ignored).

- Showing the address lets one machine in: the first to `/connect` with it in the next 3 minutes is
  let in for good, and the screen says once that window has closed. To let in another machine, show
  the address again. Any other machine is refused, and its tm doesn't keep trying, so a copy of the
  address that went astray can't wait for the next window.
- **Machines let in can use the namespace's shells, as you.** The address is all a machine needs
  during a window, so tm keeps it in files only you can read, and shows it only on a page of its
  own: the address alone on its line, to select and copy with nothing around it, gone from the
  terminal once you press a key. `/status` never shows it.
- Running `/share-namespace` again shows the address, rotates it — every machine let in is cut off
  and forgotten, and the next to connect with the new address is let in — or stops sharing.
- A namespace keeps its address across server restarts, unless the relay region it names leaves the
  relay list, when it gets a new one.
- If the relay can't be reached when the server starts — at boot, before the network is up — the
  namespace shows the error and tm keeps trying, so it comes back once the network does.

### The connecting side

A connected namespace is listed in `/use-namespace` with the machine it lives on, e.g.
`work  @ devbox`, and its address is kept, in a file only you can read, until you drop it. The `@`
is green while that machine is connected, and a dim `x` stands in its place while it can't be
reached; a namespace's name in the header, and in the `*` view, is marked the same way.

- The server keeps one connection to each such namespace for every `tm` you open, so the menu shows
  its sessions at once and updates as they change.
- While the other machine can't be reached the namespace shows `offline` and tm keeps trying; if its
  address was rotated or it stopped being shared, it stays offline until you `/connect` again with
  the new address. If the other machine didn't let this one in, `/connect` says so.
- The `*` namespace lists their sessions beside this machine's, bringing up the connections it
  needs; an offline namespace adds none.

### Copying files

`/copy` copies one file or folder between this machine and the machine of a connected namespace,
with no rsync or ssh on either. It is listed once a namespace of another machine is connected, and
asks, a step at a time: to or from which machine, what — the directory picker, on the machine it
is copied from, listing files beside the directories — and where to, a directory of the other.
The menu then gives way to one line that says how far the copy is, and comes back when it is done;
what was copied, or why it wasn't, stays in the scrollback. `Ctrl-C` stops a copy.

- A folder arrives as it was: its files with their modes and times, its empty folders, and its
  links as links, never followed. Who owns a file, and its extended attributes, are not kept, and
  what a copy can't carry — a device, a socket, a pipe — is left out and named.
- The copy is written under a temporary name beside where it goes, and moved into place once all
  of it has arrived: one that fails, is stopped or is cut off leaves nothing behind. A file that
  can't be read ends the copy. There is no resuming: a copy that failed starts over.
- Something of that name there already is kept unless you say to replace it, and a folder is then
  replaced whole, not merged into.
- Only the machine that connected starts a copy, either way; the sharing machine can't read or
  write the other's files. What arrives from another machine is not trusted to stay where it was
  told to go: every path in it is checked, nothing is written outside the destination, and nothing
  through a link.
- A copy is its own stream, so a terminal attached to the same machine stays live beside it, but
  they share the link: over a slow one, typing is slower while a large copy runs. What is copied
  is compressed like everything else between machines — looking further back than a terminal's
  stream does, since one file is often like the one before it.

### Reaching further

A machine let into a namespace gets real shells on the sharing machine, so it can reach whatever
that machine reaches, the way ssh does: run `tm` in one of the namespace's sessions, and its menu
is the sharing machine's, with all of its namespaces — the ones it connected from elsewhere too.

- Picking a session of the namespace you came in through switches to it, as anywhere. Picking one
  outside it starts a tm nested in the session you ran `tm` in, attached to the one you picked:
  your terminal shows that session through the one it is in. It chains: run `tm` in that session to
  go one machine further.
- `Ctrl-\` goes to the innermost tm, so it opens the nested tm's menu. Leaving that tm (`/exit`)
  takes you back to the session it runs in, and from there `Ctrl-\` is the outer tm's again.
  Picking that session in the nested tm's menu leaves it the same way.
- Each nested tm is one more terminal in between, so keystrokes take one more hop, and the session
  it runs in records the nested session's output in its own history too.

## Status

`/status` shows tm as a whole: how many sessions run (in total and in the current namespace), how
many namespaces there are, how much disk tm's home takes, where it keeps its files and sockets, and
the server's process id and uptime. It lists the namespaces you share, and the ones you connected,
with their round-trip time and whether the connection is direct or relayed. Below that, each session
in the current namespace (every session of this machine, in `*`) with its worker's process id, uptime and disk use —
mostly its history log, so this is where to look before reaching for `/clear-history`.

## Upgrading

`/self-upgrade` installs the latest release from the
[releases page](https://github.com/ysmood/tm/releases) in place of the `tm` you run — the file a
symlink to it names — once its download matches the release's checksums and the new binary runs.
Then it restarts the server from it and reopens the menu, now the new version's, which prints
`[tm upgraded to v...]`. The sessions keep running, and every attached `tm` reconnects to its
session — unless the new version changed how `tm` talks to its server, when it says so: run `tm`
again there.

A `tm` built from a checkout isn't a release, so it is left alone. Where you can't write to the
directory `tm` is in, install the new version the way you installed it, then run
`tm server --restart`.

## Environment variables

| Variable           | What it does                                                         |
| ------------------ | -------------------------------------------------------------------- |
| `TM_HOME`          | where tm keeps its state (default `~/.tm`); one server per home      |
| `TM_RUNTIME`       | where the sockets go (default `/tmp/tm-<uid>`)                       |
| `TM_NAMESPACE`     | the namespace tm opens in, instead of the last one switched to       |
| `TM_DERP_MAP_URL`  | a relay list of your own, instead of Tailscale's public relays       |
| `TM_DIRECT_SERVER` | start the server as tm's own process, not through launchd or systemd |
| `TM_INSTALL_DIR`   | `install.sh`: where to put `tm`                                      |
| `TM_VERSION`       | `install.sh`: the release to install, e.g. `v0.2.0`                  |
