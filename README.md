# Overview

A terminal session manager whose shells you can also use from your other machines. Each session
works just like a normal shell, and keeps running after you close the terminal. Unlike tmux or
screen, there are no complex key-bindings to learn for scrolling or for panes and windows. It's
designed to be simple and easy to use with modern terminal applications.

Share a namespace — a group of sessions — and use its shells from another machine as if they were
local: list, attach to, create and kill them from that machine's `tm`. Connections go over
[tailcat](https://github.com/tailscale/tailcat) — direct when the network allows, through a relay
otherwise — with no SSH server, port forwarding or account to set up: paste the address the sharing
machine shows, and it lets your machine in.

<img width="600" alt="Image" src="https://github.com/user-attachments/assets/d5caa2e7-8698-4a6b-a64f-3452067e2b5c" />

## Installation

Download a prebuilt binary for your machine (Linux or macOS, amd64 or arm64, or Android arm64 in
[Termux](https://termux.dev)):

```bash
curl -fsSL https://raw.githubusercontent.com/ysmood/tm/main/install.sh | sh
```

It installs `tm` into `/usr/local/bin` when that is writable (in Termux, `$PREFIX/bin`), else
`~/.local/bin`; set `TM_INSTALL_DIR` to put it elsewhere, or `TM_VERSION` (e.g. `v0.2.0`) to pin a
release. The download is checked against the release's checksums. Windows builds, and every other release, are on
the [releases page](https://github.com/ysmood/tm/releases).

Or build it from source:

```bash
go install github.com/ysmood/tm@latest
```

To upgrade, run `/self-upgrade` in the menu (see [Upgrade tm](#upgrade-tm)); `tm version` says
which version you have.

## Usage

Its cli is by design without any arguments for daily use (only `tm server`, `tm service` and `tm version`, below, take some), so you can just type `tm` and hit enter.

```bash
tm
```

It will enter [cli interactive mode](https://github.com/charmbracelet/bubbletea), it will list all the sessions and commands you can use.
tm will use vscode like [fuzzy search](https://github.com/sahilm/fuzzy) to help you filter through them.

Pasting works in the filter and in every prompt, with the line breaks a copy picked up dropped:
your terminal's paste (`Cmd-V` on macOS, `Ctrl-Shift-V` on Linux, `Ctrl-V` in Windows Terminal),
or `Ctrl-V` where the terminal leaves it to tm, which reads the clipboard of the machine tm runs
on (on Linux through `wl-paste`, `xclip` or `xsel`).

### Create a new session

The command is `/new-session`. You just type words like, `new` `ns`, `/n`, `/ns`, etc. and hit enter.
`Ctrl-T` runs it straight from the menu, without filtering to it first.

This command will create a new shell session. It will auto generate a default name for the session, you can change it before entering the session.

The auto generated name is based on the current working dir, git repo name, or the current time, etc.

All session info is stored as plain files under a single directory (`~/.tm` by default,
override with the `TM_HOME` environment variable), one directory per session:

```
~/.tm/server.lock                          # held by the running server
~/.tm/server.log                           # the server's own diagnostics
~/.tm/last-namespace                       # the namespace tm opens in, the one last switched to
~/.tm/namespaces/<namespace_id>/meta.json  # the namespace's name
~/.tm/sessions/<session_id>/meta.json      # name, namespace id, shell, cwd, pid
~/.tm/sessions/<session_id>/std.log        # the session's history: every line that scrolled off its screen
~/.tm/sessions/<session_id>/worker.log     # the session's background process's own diagnostics
~/.tm/sessions/<session_id>/worker.lock    # locked while the background process runs
```

Everything a session owns lives in its own directory, so a session is one self-contained thing
to look at, copy, or delete. There is no database.

tm doesn't migrate this directory between versions, so if a new version can't read it, remove
`~/.tm` and start fresh.

### Server

Like tmux, tm is a client and a server: `tm` is the client, and a background server, one per
`TM_HOME`, keeps the session list and serves every `tm` you open. Unlike tmux, the shells don't
live in the server. Each session runs in its own background process, its *worker*, so neither a
server crash nor an upgrade kills your shells:

- `tm` starts the server when it isn't running, so there is nothing to set up.
- If the server crashes, every attached `tm` prints `[tm reconnecting…]`, starts a new one and
  redraws its session where it was; a session's worker restarts it too, when no `tm` is around.
  The new server takes the running sessions over.
- `tm server --stop` stops the server, and only the server: the sessions keep running, an attached
  `tm` prints `[tm server stopped]` and leaves, and the next `tm` starts a server again. The
  menu's `/stop-server` does the same.
- `tm server --restart` restarts the server from the `tm` binary — after you upgraded it, say. It
  keeps its process, so a service manager running it carries on, and every attached `tm`
  reconnects to its session, as after a crash. `/self-upgrade` does this for you.
- `tm server` runs the server in the foreground, and `tm server --detach` starts it in the
  background, unless it is running, and returns once it answers.

A reboot ends every session. The server comes back with the next `tm`; to have it — and with it
the namespaces you share — come back on its own, have it start at login:

```bash
tm service install    # set it up, and start the server
tm service            # is it installed, and is the server running?
tm service uninstall  # stop starting it at login
```

The menu's `/service` command does the same (see [Start the server at login](#start-the-server-at-login)).

It uses what the system has for that:

| OS      | Service manager | What `tm service install` adds                                      |
| ------- | --------------- | ------------------------------------------------------------------- |
| macOS   | launchd         | the agent `~/Library/LaunchAgents/io.github.ysmood.tm.plist`        |
| Linux   | systemd         | the user unit `~/.config/systemd/user/tm.service`                   |
| Windows | the registry    | the value `tm` under `HKCU\Software\Microsoft\Windows\CurrentVersion\Run` |

- The service runs the `tm` you installed it with, and keeps the `PATH`, shell and locale of the
  shell you installed it from: a session created from another machine starts with them. Run
  `tm service install` again after moving tm, or to pick up changes; `tm service` says when it is
  out of date.
- A service is per `TM_HOME`: another home's is named `tm-<hash>` instead of `tm`.
- On Linux, a user's systemd runs from login to logout. To start the server at boot, before you
  log in, and keep it after you log out, run `loginctl enable-linger`.
- The service only starts the server; the server is the same as one `tm` started. On macOS and
  Linux, stopping the service (`systemctl --user stop tm`, uninstalling it) ends the server the way
  a crash does, so the sessions keep running and a new server takes over. `tm server --stop` stops
  it for good.
- On Windows the entry runs `tm server --detach`, so a console window flashes at login.
- If a server `tm` started is already running when you install the service, it keeps serving; the
  service starts the next one.

A session whose worker died (a crash, `kill -9`, a reboot) is removed as soon as the server
notices. tm knows it is dead because its `worker.lock` is no longer locked — the OS drops the lock
however the process ends — so this holds even when the old process id has since been reused by an
unrelated process.

The server and the workers listen on unix sockets under `/tmp/tm-<uid>` (`~/.tm/sock` on Android,
such as in Termux, where an app can't use `/tmp`), which must be a directory only you can open (tm
refuses to use it otherwise). The server's socket is named after
its home, so two `TM_HOME`s get a server each. Move the directory with the `TM_RUNTIME` environment
variable (say, onto a per-user runtime tmpfs); every `tm` that talks to the same home must resolve
it to the same path, so set it in a shared profile rather than per command.

### Rename a session

The command is `/rename-session`. You just type words like `rename`, `rs`, `/r`, etc. and hit enter.

Pick the session you want to rename — including the one you are currently inside — then edit its
name and hit enter. The session keeps running throughout; only its label changes. Names must be
unique within a namespace.

tm then prints `[tm renamed session <old> → <new>]` above the menu, the same way it notes attaching,
switching and detaching, so the change stays in your scrollback.

### Kill a session

The command is `/kill-session`. You just type words like `kill`, `ks`, `/k`, etc. and hit enter.

Pick the session to kill: its shell is terminated and the session — scrollback and all — is removed
from the list. A session whose background process has already died is simply cleared from the list.

The session you are currently inside is offered too, marked `current` — handy when its shell is
stuck. Killing it ends what is on your terminal along with it and drops you back to the top-level
menu (a `tm` run from inside the session goes down with the shell, and the outer terminal falls
back to the menu the same way).

tm then prints `[tm killed session <name>]` above the menu, so the change stays in your scrollback.

### Clear a session's history

The command is `/clear-history`. You just type words like `clear`, `ch`, `/cl`, etc. and hit enter.

Pick the session whose history to wipe — including the one you are currently inside, marked
`current`. The session's log file is truncated and the copy of its screen tm keeps is blanked, so
nothing of its past is left on disk or in memory. The session keeps running; only its recorded past
is gone, so nothing of it can be paged or replayed on a later attach.

This is handy when a secret — a password, a token — was echoed to the terminal: clearing the
history keeps it from leaking through the session's log file or a later replay.

Re-attaching before the session has produced anything new replays a dim
`[tm history cleared here - might need to press enter for a prompt]` line instead of a blank
screen — the shell prints its prompt only when asked, so right after a wipe there is nothing
else to show.

tm then prints `[tm cleared history of session <name>]` above the menu, so the change stays in
your scrollback.

### View a session's history

The command is `/history`. You just type words like `history`, `/hi`, etc. and hit enter.

Pick the session whose recorded output you want to read — including the one you are currently
inside, marked `current`. tm opens it in `less -R`, the same way `git show` opens its output in a
pager, so the whole scrollback is scrollable and searchable and its colors are preserved: first the
session's log file, then what its screen shows right now. The session keeps running and nothing on
your screen is disturbed; quit the pager (`q`) to return to the menu.

History is what your terminal's own scrollback would hold. tm keeps a copy of each session's
screen — a small terminal emulator, fed the same output your terminal gets — and a line is
recorded only when it scrolls off the top of that screen, or when the screen is cleared (`clear`
and Ctrl-L keep what was on screen, as tmux does). A program that redraws in place — a shell
prompt, a progress bar, an inline UI like Claude Code repainting itself — changes the screen but
adds nothing to the history, and a full-screen app (vim, htop, ...) never does. Like a reflowing
terminal, resizing re-wraps long lines to the new width, and a wrapped line is recorded as the one
line it is. Hyperlinks (OSC 8) are kept with their text.

A session's log is capped at 500 MiB, so a session that prints forever can't fill the disk: once the
log grows past that, its oldest lines are dropped, keeping the newest 250 MiB.

### Attach to a session

Each session will be listed with its name, just type in the name of the session you want to attach to and hit enter. You will be attached to that session.

Attaching redraws the session's screen exactly as it stands — text, colors, links, cursor position — with
a screenful of its history above it in your terminal's scrollback, so you land on the screen you
left, however long the session has been running, and a program in the middle of redrawing itself
carries on from the right place. The rest of the history stays in the log file, where `tm` never
has to stream it to your terminal.

If the session is inside a full-screen app (lazygit, vim, htop, ...), attaching hands the terminal
back to it: the app's screen and modes are restored and the app itself is prompted to repaint, so
you land back in its UI rather than on a broken mix of history and stale paint.

If you are already in a session, it will switch to the new session instead of nesting sessions.

Any number of terminals can be attached to the same session at once — from other windows, or other
machines. They all show the same shell, and whatever any of them types goes to it. The session takes
the size of the terminal that was active last (typing, attaching or resizing), so a full-screen app
redraws for it; the others see its layout until they type. A terminal that can't keep up with a
chatty session — a slow link, say — skips ahead to a fresh paint of the screen instead of slowing the
others down; what it skipped is still in the session's history.

### Open the menu from inside a session

While you are inside a session, press `Ctrl-\` to pop up the tm menu without
leaving the session. From there you can switch to another session or start a new
one, and pressing `esc` (or `Ctrl-\` again) drops you straight back into the
session you came from, right where you left off.

### Exit a session

Exiting the session's shell itself (typing `exit` or pressing `Ctrl-D`) ends the
session for good — its background process stops and it disappears from the list.
Instead of dropping you out of tm, this returns you to the menu, where you can
pick another session or start a new one. (To keep the session alive, use
`/detach-session` below; to leave tm entirely, `/exit`.)

### Detach from a session

While you are inside a session, choose the `/detach-session` command from the menu
(`Ctrl-\` opens it). You just type words like `detach`, `ds`, `/d`, `/ds`, etc. and hit enter.
It drops you back to the top-level menu with the session — and every other one — still
running in the background.

The top-level menu, where there is no session to detach from, doesn't offer the command;
leaving tm from there is `/exit`'s job (also on `esc`, `Ctrl-D`, or `Ctrl-\`). Run `tm`
again to pick a session back up.

Leaving tm prints how many sessions it left running in the background, e.g.
`[tm exited, 2 sessions still running]`, so the scrollback shows what is still around.

### Use namespace

The command is `/use-namespace`. You just type words like `namespace`, `un`, `/u`, etc. and hit enter.
`Ctrl-G` runs it straight from the menu.

A namespace is a way to group sessions together. The first time you enter tm, it uses the default
namespace, which is named after your machine (its hostname, e.g. `laptop`), and you only see sessions
under your current namespace. Pick a namespace from the list to switch to it, or type a name that
doesn't exist yet and choose `/new-namespace <name>` to create it and switch to it in one step.

tm stays in the namespace you switched to: coming back from a session keeps the namespace you were
in, and the next time you enter tm it opens there again.

If you want to see all sessions, you can switch to the `*` namespace.

Each namespace has a name, which you can change, and a fixed id (a UUID). Names are unique among
your namespaces; should two namespaces on screen ever share one, each is shown with where it lives,
e.g. `work (devbox)`.

Set the `TM_NAMESPACE` environment variable to choose the namespace tm opens in
(instead of the one you last switched to); new sessions you create then land in it. It takes a namespace's name
or the first few characters of its id. For example, `TM_NAMESPACE=work tm` starts in the `work`
namespace, creating it if there is none; a value that matches more than one namespace is refused
with the candidates listed.

### Rename namespace

The command is `/rename-namespace`. You just type words like `rn`, `/rn`, etc. and hit enter.

Pick the namespace, then edit its name and hit enter. Its sessions stay in it: they refer to the
namespace by its id, which never changes.

### Share namespace

The command is `/share-namespace`. You just type words like `share`, `/sh`, etc. and hit enter.

It shares the namespace you are in with other machines, over
[tailcat](https://github.com/tailscale/tailcat): tm shows the namespace's address, and tm on another
machine adds it with `/connect`. From there the namespace works in that machine's menu like one of
its own: its sessions are listed, and attaching, creating, renaming and killing them all work.
A session created from another machine starts in the directory of the namespace's newest session.

Showing the address lets one machine in: the first to `/connect` with it in the next 3 minutes is
let in for good, and the screen says once that window has closed. To let in another machine, show
the address again. Any other machine is refused, and its tm doesn't keep trying, so a copy of the
address that went astray can't wait for the next window. **Machines let in can use the namespace's
shells, as you.** Keep the address private all the same — during a window it is all a machine
needs — which is why tm keeps it in files only you can read, and shows it only on a page of its
own: the address alone on its line, to select and copy with nothing around it, gone from the
terminal once you press a key.

Run `/share-namespace` again to see the address, to rotate it — every machine let in is cut off and
forgotten, and the next to connect with the new address is let in — or to stop sharing.

A namespace keeps its address across restarts of tm's server — unless the relay region it names
leaves the relay list, when it gets a new one. Connections start through Tailscale's public relays,
which see when you connect but not what you send, and go direct when the network allows. Set `TM_DERP_MAP_URL` to use a relay list of your own instead.

### Connect to a namespace

The command is `/connect`. You just type words like `connect`, `/co`, etc. and hit enter.

Paste the address another machine's `/share-namespace` showed (line breaks a copy picked up are
ignored) and hit enter. The namespace is added and the menu switches to it. It is listed in
`/use-namespace` with the machine it lives on, e.g. `devbox ⇄ devbox`, and stays there: its address
is kept, in a file only you can read, until you drop it.

Your tm server keeps one connection to each such namespace for every `tm` you open, so the menu
shows its sessions at once and updates as they change. While the other machine can't be reached the
namespace shows `offline` and tm keeps trying; if its address was rotated or it stopped being
shared, it stays offline until you `/connect` again with the new address. If the other machine
didn't let this one in, `/connect` says so: show the address there, then connect within 3 minutes. The `*` namespace lists
only this machine's sessions.

### Drop namespace

The command is `/drop-namespace`. You just type words like `drop`, `dn`, `/dn`, etc. and hit enter.

Pick the namespace to remove. Its sessions are not touched — they keep running and move to the
default namespace, so nothing is lost by dropping the group they were grouped under. The
default namespace itself can't be dropped, so it is not offered. Dropping a shared namespace stops
sharing it first; dropping one connected from another machine only forgets it here.

### Show status

The command is `/status`. You just type words like `status`, `st`, `/s`, etc. and hit enter.

It shows an overview of tm as a whole: how many sessions are running (in total and in the current
namespace), how many namespaces there are, how much disk tm's home directory takes, where it
keeps its files and sockets, and its server's process id and uptime. The namespaces you share are
listed, and so are the ones you connected from other machines, with their round-trip time and
whether the connection is direct or relayed. No address is ever shown here.

Below that, each session in the current namespace is listed with its background process id, how
long it has been up, and how much disk its directory takes — mostly its history log, so this is
where to look before reaching for `/clear-history`. The session you are inside is marked
`current`; in the `*` namespace every session is listed, with its namespace.

It opens in `less`, like [`/history`](#view-a-sessions-history), so a long list scrolls instead of running off the
top of a short terminal; quit it (`q`) to return to the menu.

### Start the server at login

The command is `/service`. You just type words like `service`, `sv`, `/se`, etc. and hit enter.

Pick what to do: `status` says whether the service is installed and whether the server runs,
`install` has the server start at login (and starts it), and `uninstall` stops that; your sessions
keep running. The rows say whether the service is installed, or out of date. The cursor starts on
`status`, so an Enter typed out of habit changes nothing. It is `tm service` in the menu: see
[Server](#server) for how each system runs it.

Any key returns to the menu.

### Stop the server

The command is `/stop-server`. You just type words like `stop`, `/stop`, etc. and hit enter.

It stops tm's server, as `tm server --stop` does (see [Server](#server)): the sessions keep running,
every `tm` attached to one prints `[tm server stopped]` and leaves, and so does this menu. The next
`tm` starts the server again.

### Upgrade tm

The command is `/self-upgrade`. You just type words like `upgrade`, `self`, `/self`, etc. and hit enter.

It installs tm's latest release from the [releases page](https://github.com/ysmood/tm/releases) in
place of the `tm` you run — the file a symlink to it names — once its download matches the
release's checksums and the new binary runs. Then it restarts the server from it and opens the
menu again, now the new version's, which prints `[tm upgraded to v…]` above it. The sessions keep
running, and every attached `tm` reconnects to its session — unless the new version changed how
`tm` talks to its server, when it says so: run `tm` again there. When tm is the latest release
already, it says so and changes nothing.

A `tm` built from a checkout isn't a release, so it is left alone: upgrade it the way you built
it. Where you can't write to the directory `tm` is in, install the new version the way you
installed it, then run `tm server --restart`.

### Show the help

The command is `/help`. You just type words like `h`, `help`, `/h`, etc. and hit enter.

It lists every key and every command with a one-line description — the same reference as this
section of the README, without leaving the menu. It opens in `less`, like `/status`; quit it
(`q`) to return to the menu.
