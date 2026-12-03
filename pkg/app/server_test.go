//go:build unix

package app_test

// The server's lifecycle as a user meets it: started on demand, one per home,
// stopped on request, and survived — shells and all — when it crashes.

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ysmood/tm/pkg/client"
	"github.com/ysmood/tm/pkg/config"
	"github.com/ysmood/tm/pkg/proto"
)

// serverPID asks the running server for its process id, without starting one.
func (e *tmEnv) serverPID() int {
	e.Helper()

	addr := proto.ServerAddr(e.paths)

	c, err := client.Connect(func() (net.Conn, error) { return proto.Dial(addr) })
	e.E(err)

	defer func() { _ = c.Close() }()

	st, err := c.Status(proto.AllNamespaces)
	e.E(err)
	e.Gt(st.ServerPID, 0)

	return st.ServerPID
}

// serverUp reports whether a server answers on the home's socket within the
// wait timeout, without starting one.
func (e *tmEnv) serverUp() bool { return gone(e.serverAnswers) }

// serverAnswers reports whether a server answers on the home's socket now.
func (e *tmEnv) serverAnswers() bool {
	nc, err := proto.Dial(proto.ServerAddr(e.paths))
	if err == nil {
		_ = nc.Close()
	}

	return err == nil
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// A server killed outright takes no shell with it: the relay reconnects —
// starting a new server — and the session carries on where it was.
func TestServerCrashRelayReconnects(t *testing.T) {
	e := setupTM(t)
	worker := e.spawn("aaa")

	tm := e.start()
	tm.enter("aaa")
	tm.run("before")

	old := e.serverPID()

	mark := tm.mark()

	e.E(syscall.Kill(old, syscall.SIGKILL))
	tm.mustFrom(mark, "[tm reconnecting")
	tm.quiet()

	tm.run("after") // the same shell answers, through a new server
	e.True(alive(worker))
	e.Neq(e.serverPID(), old)

	tm.detach()
	tm.waitExit()
}

// With no client around to notice, a worker restarts its crashed server, so a
// machine reached only from elsewhere gets it back.
func TestWorkerRestartsServer(t *testing.T) {
	e := setupTM(t)
	worker := e.spawn("aaa")

	old := e.serverPID()
	e.E(syscall.Kill(old, syscall.SIGKILL))
	e.True(pidGone(old))

	e.True(e.serverUp())
	e.Neq(e.serverPID(), old)
	e.True(alive(worker))

	// The new server took the worker over: the session is still listed.
	sessions, err := e.client().Sessions(e.ns)
	e.E(err)
	e.Len(sessions, 1)
}

// `tm server --stop` stops the server and nothing more: an attached relay says
// so and leaves tm, no one starts the server again, and the shells run on.
func TestServerStopLeavesSessionsRunning(t *testing.T) {
	e := setupTM(t)
	worker := e.spawn("aaa")

	tm := e.start()
	tm.enter("aaa")

	stop := exec.Command(e.bin, "server", "--stop")
	stop.Env = e.env
	e.E(stop.Run())

	tm.must("[tm server stopped]")
	tm.waitExit()

	time.Sleep(3 * time.Second) // longer than a worker's restart delay
	e.False(e.serverAnswers())
	e.True(alive(worker))
}

// Several tm started at once with no server running end up sharing one: every
// server but the first finds the lock taken and exits.
func TestConcurrentStartsShareOneServer(t *testing.T) {
	e := setupTM(t)

	terms := make([]*term, 4)
	for i := range terms {
		terms[i] = e.start()
	}

	for _, tm := range terms {
		tm.must(menuRow)
	}

	log, err := os.ReadFile(e.paths.ServerLog())
	e.E(err)
	e.Desc("server log: %s", log).Eq(strings.Count(string(log), "listening on"), 1)

	for _, tm := range terms {
		tm.write(keyCtrlC)
		tm.waitExit()
	}
}

// Two homes that share a runtime directory get a server each, and each lists
// only its own sessions.
func TestHomesShareRuntime(t *testing.T) {
	a := setupTM(t)
	b := a.otherHome()

	a.spawn("alpha")
	b.spawn("bravo")

	a.Neq(a.serverPID(), b.serverPID())

	tm := b.start()
	tm.must("bravo")
	tm.quiet()
	a.False(strings.Contains(tm.screen().visible(), "alpha"))

	tm.write(keyCtrlC)
	tm.waitExit()
}

// A new session's shell starts from the terminal that created it — its
// environment and working directory — not the server's.
func TestNewSessionGetsClientEnv(t *testing.T) {
	e := setupTM(t)

	dir, err := os.MkdirTemp("", "tmcwd")
	e.E(err)
	e.Cleanup(func() { _ = os.RemoveAll(dir) })

	tm := e.startIn(dir, []string{"TMTEST_MARK=client-env"}, e.bin)
	tm.newSession()
	tm.quiet()

	tm.write("echo $TMTEST_MARK-$((6*7)); pwd" + keyEnter)
	tm.must("client-env-42")
	tm.must(filepath.Base(dir))

	tm.detach()
	tm.waitExit()
}

// A service manager stops the server with SIGTERM (`systemctl stop`, `launchctl
// bootout`, `tm service uninstall`), which ends it as a crash does — with no
// Bye — so its workers restart it and the sessions carry on.
func TestWorkerRestartsTerminatedServer(t *testing.T) {
	e := setupTM(t)
	worker := e.spawn("aaa")

	old := e.serverPID()
	e.E(syscall.Kill(old, syscall.SIGTERM))
	e.True(pidGone(old))

	e.True(e.serverUp())
	e.Neq(e.serverPID(), old)
	e.True(alive(worker))
}

// tmRun runs the tm binary with args in the test's home and returns its output.
func (e *tmEnv) tmRun(args ...string) string {
	e.Helper()

	cmd := exec.Command(e.bin, args...)
	cmd.Env = e.env
	out, err := cmd.CombinedOutput()
	e.Desc("%s", out).E(err)

	return string(out)
}

// `tm server --detach` starts the server in the background and returns once it
// answers — what a login item runs; with one running already, it leaves it be.
func TestServerDetach(t *testing.T) {
	e := setupTM(t)

	e.tmRun("server", "--detach")
	e.True(e.serverAnswers())

	pid := e.serverPID()

	e.tmRun("server", "--detach")
	e.Eq(e.serverPID(), pid)
}

// `tm service` reports a home's service, without installing anything or
// starting a server; this test's home has never had one.
func TestServiceStatus(t *testing.T) {
	e := setupTM(t)

	out := e.tmRun("service")
	e.Has(out, "service  not installed")
	e.Has(out, "server   not running")
	e.False(e.serverAnswers())

	e.tmRun("server", "--detach")
	e.Has(e.tmRun("service", "status"), "server   running, started by tm")
}

// /service in the menu does what `tm service` does: its status row reports the
// home's service, and that the menu's own server runs, started by tm.
func TestMenuServiceStatus(t *testing.T) {
	e := setupTM(t)

	tm := e.start()
	tm.must(menuRow)

	mark := tm.mark()
	tm.write("/service" + keyEnter)
	tm.mustFrom(mark, "uninstall")

	mark = tm.mark()
	tm.write(keyEnter) // the cursor starts on status
	tm.mustFrom(mark, "tm — service")

	screen := tm.waitScreen(func(v *vt) bool { return strings.Contains(v.visible(), "server   running") })
	e.Has(screen.visible(), "service  not installed")
	e.Has(screen.visible(), "server   running, started by tm")

	mark = tm.mark()
	tm.write(keyEnter) // any key goes back
	tm.mustFrom(mark, menuRow)

	tm.write(keyCtrlC)
	tm.waitExit()
}

// `tm server --restart` restarts the server in its own process — a service
// manager watching it sees it carry on — and nothing is lost: the attached
// terminal reconnects to the same shell, an open menu keeps working, and the
// sessions keep running.
func TestServerRestart(t *testing.T) {
	e := setupTM(t)
	worker := e.spawn("aaa", "bbb")

	old := e.serverPID()

	c := e.client()
	before, err := c.Status(proto.AllNamespaces)
	e.E(err)

	tm := e.start()
	tm.enter("aaa")
	tm.run("before")

	menu := e.start()
	menu.must("bbb")

	mark := tm.mark()

	e.tmRun("server", "--restart")
	tm.mustFrom(mark, "[tm reconnecting")
	tm.quiet()
	tm.run("after") // the same shell answers, through the restarted server

	e.Eq(e.serverPID(), old)
	e.True(alive(worker))

	after, err := c.Status(proto.AllNamespaces) // the client reconnected
	e.E(err)
	e.True(after.ServerStarted.After(before.ServerStarted))
	e.Eq(after.Sessions, 2)

	mark = menu.mark()
	menu.write("bb" + keyEnter) // the menu still attaches
	menu.mustFrom(mark, testPrompt)

	tm.detach()
	tm.waitExit()
	menu.detach()
	menu.waitExit()
}

// With no server running, `tm server --restart` starts one.
func TestServerRestartStartsOne(t *testing.T) {
	e := setupTM(t)

	e.False(e.serverAnswers())
	e.tmRun("server", "--restart")
	e.True(e.serverAnswers())
}

// /stop-server stops the server from the menu, which leaves saying so; the
// sessions keep running.
func TestMenuStopServer(t *testing.T) {
	e := setupTM(t)
	worker := e.spawn("aaa")

	tm := e.start()
	tm.must("aaa")

	mark := tm.mark()
	tm.write("/stop-server" + keyEnter)
	tm.mustFrom(mark, "[tm server stopped]")
	tm.waitExit()

	e.False(e.serverAnswers())
	e.True(alive(worker))
}

// /self-upgrade leaves a tm that isn't a release alone — the tests run one
// built from the checkout.
func TestMenuUpgradeDevBuild(t *testing.T) {
	e := setupTM(t)

	tm := e.start()
	tm.must(menuRow)

	mark := tm.mark()
	tm.write("/self-upgrade" + keyEnter)
	tm.mustFrom(mark, "isn't a release build")

	tm.write(keyEnter) // back to the menu
	tm.write(keyCtrlC)
	tm.waitExit()
}

// A server tm needs is started by the OS service manager — a launchd job of its
// own on macOS, a transient systemd unit on Linux — rather than by the tm that
// needed it, so the app that tm runs in can't take it down with it, and the
// sessions' workers, which the server starts, live where it does.
func TestServerUnderServiceManager(t *testing.T) {
	e := setupTM(t)

	var job string

	switch runtime.GOOS {
	case "darwin":
		domain := "gui/" + strconv.Itoa(os.Getuid())
		if exec.Command("launchctl", "print", domain).Run() != nil {
			t.Skip("no GUI login session for launchd to start the server in")
		}

		job = domain + "/io.github.ysmood.tm-" + e.paths.HomeHash() + "-server"
	case "linux":
		if exec.Command("systemctl", "--user", "show-environment").Run() != nil {
			t.Skip("no systemd user manager to start the server with")
		}
	default:
		t.Skip("no service manager tm starts the server with")
	}

	// Stop the server for good before unloading its job, so the worker doesn't
	// restart it in between; the harness kills the worker after.
	e.Cleanup(func() {
		stop := exec.Command(e.bin, "server", "--stop")
		stop.Env = e.env
		_ = stop.Run()

		if job != "" {
			_ = exec.Command("launchctl", "bootout", job).Run()
		}
	})

	detach := exec.Command(e.bin, "server", "--detach")
	detach.Env = append(slices.Clone(e.env), config.EnvDirectServer+"=")
	out, err := detach.CombinedOutput()
	e.Desc("%s", out).E(err)

	pid := e.serverPID()
	worker := e.spawn("aaa")
	e.Eq(parentOf(e, worker), pid)

	if job != "" {
		out, err := exec.Command("launchctl", "print", job).CombinedOutput()
		e.Desc("%s", out).E(err)
		e.Has(string(out), "\tpid = "+strconv.Itoa(pid)+"\n")

		return
	}

	cgroup := func(pid int) string {
		b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cgroup")
		e.E(err)

		return string(b)
	}

	e.Has(cgroup(pid), "/tm-"+e.paths.HomeHash()+"-server-")
	e.Eq(cgroup(worker), cgroup(pid))
}

// parentOf is the parent process id of pid.
func parentOf(e *tmEnv, pid int) int {
	e.Helper()

	out, err := exec.Command("ps", "-o", "ppid=", "-p", strconv.Itoa(pid)).Output()
	e.E(err)

	ppid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	e.E(err)

	return ppid
}
