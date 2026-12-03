//go:build unix

package app_test

import (
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ysmood/tm/pkg/config"
	"github.com/ysmood/tm/pkg/proto"
	"github.com/ysmood/tm/pkg/transport"
)

// useRelay points this installation at the relay another one runs, as two
// machines both use the public ones, and starts its server with that setting.
func (e *tmEnv) useRelay(opt transport.Options) {
	e.Helper()

	e.env = append(e.env, config.EnvDERPMapURL+"="+opt.DERPMapURL)
	e.startServer()
}

// sharedPair is two machines: a shares its default namespace, with session
// aaa in it, and b has connected to it.
func sharedPair(t *testing.T) (a, b *tmEnv, addr string) {
	a = setupTM(t)
	opt := a.withRelay(t)

	b = a.otherHome()
	b.useRelay(opt)

	a.spawn("aaa")

	addr, err := a.client().ShareNamespace(a.ns)
	a.E(err)

	return a, b, addr
}

// stateOf is the state b's server reports for namespace id.
func (e *tmEnv) stateOf(id string) string {
	list, err := e.client().Namespaces()
	e.E(err)

	for _, ns := range list {
		if ns.ID == id {
			return ns.State
		}
	}

	return "missing"
}

// A namespace shared on one machine is added on another with /connect, and
// works in its menu like a local one: its session is listed, attached to, and
// typed into.
func TestConnectRemoteNamespace(t *testing.T) {
	a, b, addr := sharedPair(t)

	tm := b.start()
	tm.must(menuRow)

	mark := tm.mark()
	tm.write("/connect" + keyEnter)
	tm.mustFrom(mark, "Paste the address")

	mark = tm.mark()
	tm.write(addr + keyEnter)
	tm.mustFromRemote(mark, "connected to")
	tm.mustFromRemote(mark, "aaa") // the remote session, listed once its list arrives

	tm.enter("aaa")
	tm.must(testPrompt)
	tm.run("REMOTE")

	// It is aaa on the sharing machine that answered.
	tm.write("echo WHO=$" + config.EnvSession + keyEnter)
	tm.must("WHO=aaa")

	tm.detach()
	tm.waitExit()

	// The remote session runs on: a's worker for it is still there.
	sessions, err := a.client().Sessions(a.ns)
	a.E(err)
	a.Len(sessions, 1)
}

// Exiting a session of a namespace on another machine ends it there, and the
// menu tm goes back to no longer lists it — and keeps following the namespace.
func TestExitRemoteSession(t *testing.T) {
	a, b, addr := sharedPair(t)

	tm := b.start()
	tm.must(menuRow)

	mark := tm.mark()
	tm.write("/connect" + keyEnter)
	tm.mustFrom(mark, "Paste the address")

	mark = tm.mark()
	tm.write(addr + keyEnter)
	tm.mustFromRemote(mark, "connected to")

	tm.enterRemote("aaa")
	tm.run("REMOTE")

	mark = tm.mark()
	tm.write("exit" + keyEnter)
	tm.mustFrom(mark, exitedSess)
	tm.mustFrom(mark, menuRow)

	tm.mustMenu(func(menu string) bool { return !strings.Contains(menu, "aaa") }, "not list aaa")

	a.True(a.recordGone("aaa"))

	a.spawn("bbb")
	tm.mustMenu(func(menu string) bool { return strings.Contains(menu, "bbb") }, "list bbb")

	tm.write(keyEsc)
	tm.waitExit()
}

// The "*" view lists the sessions of the namespaces connected from other
// machines beside this machine's, marked ⇄, and attaches them like any other;
// leaving tm counts the two apart.
func TestAllSessionsViewShowsRemote(t *testing.T) {
	_, b, addr := sharedPair(t)

	_, err := b.client().Connect(addr)
	b.E(err)

	b.spawn("bbb")

	tm := b.startInNS(proto.AllNamespaces)
	tm.mustFromRemote(0, "bbb  (")
	tm.mustFromRemote(0, "aaa  (⇄ ")

	tm.enterRemote("aaa")
	tm.mustBeIn("aaa")

	tm.detach()
	tm.waitExit()
	tm.mustScreen("[tm exited, 1 local, 1 remote sessions still running]")
}

// When the sharing machine's server crashes, the namespace shows offline on the
// other machine, and comes back once the server does — its worker restarts it
// with the same address.
func TestRemoteServerCrash(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out a dead tunnel")
	}

	a, b, addr := sharedPair(t)

	far, err := b.client().Connect(addr)
	b.E(err)

	b.True(gone(func() bool {
		list, _ := b.client().Sessions(far.ID)

		return len(list) == 1
	}))

	e := a
	old := e.serverPID()
	e.E(syscall.Kill(old, syscall.SIGKILL))

	b.Desc("the namespace never went offline").True(waitLong(func() bool {
		return strings.HasPrefix(b.stateOf(far.ID), proto.StateOffline)
	}))

	b.Desc("the namespace never came back").True(waitLong(func() bool {
		return b.stateOf(far.ID) == ""
	}))
}

// waitLong polls check for up to a minute and a half: long enough for a tunnel
// to time out a dead peer and reconnect.
func waitLong(check func() bool) bool {
	deadline := time.Now().Add(90 * time.Second)

	for !check() {
		if time.Now().After(deadline) {
			return false
		}

		time.Sleep(200 * time.Millisecond)
	}

	return true
}
