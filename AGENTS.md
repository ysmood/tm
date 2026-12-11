# Agent instructions

Guidance for AI coding agents working in this repo.

## Testing

Use [got](github.com/ysmood/got) for testing.

```bash
go test ./...
```

Most of tm's behavior is only observable through a terminal, so `pkg/app` drives the real
binary under a pseudo-terminal. Build those tests on the harness in
`pkg/app/harness_test.go` (`setupTM`, `term`) rather than starting PTYs by hand: it builds
the binary once, gives each test its own `TM_HOME`/`TM_RUNTIME`, and waits for what tm drew
instead of sleeping. Two rules keep the suite fast and non-flaky — never mutate this
process's environment (it forbids parallel tests; hand paths to children through their own
env), and synchronize on output (`term.must`, `term.mustFrom`) rather than on a timer.

Each test's installation gets its own `tm server`, started on demand like a user's, though as a
plain process (`TM_DIRECT_SERVER`, set in `pinEnv`) rather than through launchd or systemd, which
would keep a job loaded per test home. The harness stops it in cleanup (`tm server --stop`)
before killing leftover workers — a worker restarts a server that dies without saying Bye.
Create sessions through the server (`e.spawn`, `e.client()`), not by writing records. Tests that
share or connect namespaces run a relay on localhost with `transporttest.Relay` and hand its URL
to tm as `TM_DERP_MAP_URL`, so they need no internet.

## Menu screens

The menu renders inline, never on the alternate screen, and Bubble Tea's inline renderer drops
the top rows of a frame taller than the terminal — they are never drawn, so scrollback can't
reach them either. Keep what the menu draws itself short and bounded (the picker caps its list
at `maxRows` lines, and a long input line or status wraps to at most `maxInputRows` or
`maxStatusRows`). Within those bounds nothing is cut: text too long for its place — a path, a
file's name, a notice — wraps to the rows below (`pkg/tui/wrap.go`), in the input line, the
list's rows, the header, any line of a box, and the notices left in the scrollback. Don't
truncate; wrap. Anything whose length grows with its content or could outgrow a short terminal
— `/help`, `/status`, `/history` — is paged instead: the menu quits with the rendered text as
its result (`tui.ActionPage`) and `app` shows it in `less` (`page` in `pkg/app/menu.go`), then
reopens the menu. Cover such a page with a test on a short terminal (set `e.rows` before
`e.start()`).

## Linting

```bash
go run github.com/ysmood/golangci-lint@latest -v 2.15.0
```

It will use golangci-lint v2.15.0 to lint the project.
