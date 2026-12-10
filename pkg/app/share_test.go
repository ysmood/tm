//go:build unix

package app_test

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ysmood/tm/pkg/client"
	"github.com/ysmood/tm/pkg/config"
	"github.com/ysmood/tm/pkg/proto"
	"github.com/ysmood/tm/pkg/transport"
	"github.com/ysmood/tm/pkg/transport/transporttest"
)

// withRelay points this installation's tm at a local relay, so sharing works
// offline, and starts its server with that setting.
func (e *tmEnv) withRelay(t *testing.T) transport.Options {
	e.Helper()

	opt := transport.Options{DERPMapURL: transporttest.Relay(t)}
	e.env = append(e.env, config.EnvDERPMapURL+"="+opt.DERPMapURL)

	e.startServer()

	return opt
}

// startServer starts the home's server with the test's environment, its
// output in the server log as when tm starts it (see logServerOnFailure).
func (e *tmEnv) startServer() {
	e.Helper()

	logf, err := os.OpenFile(e.paths.ServerLog(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	e.E(err)

	defer func() { _ = logf.Close() }()

	srv := exec.Command(e.bin, "server")
	srv.Env = e.env
	srv.Stdout, srv.Stderr = logf, logf
	e.E(srv.Start())

	go func() { _ = srv.Wait() }()

	e.True(e.serverUp())
}

// remoteClient connects to a shared namespace at addr through tailcat, as tm on
// another machine does.
func (e *tmEnv) remoteClient(addr string, opt transport.Options) *client.Client {
	e.Helper()

	tun := transport.NewTunnel(addr, opt)

	e.Cleanup(func() { _ = tun.Close() })

	c, err := client.Connect(func() (net.Conn, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		return tun.Dial(ctx)
	})
	e.E(err)
	e.Cleanup(func() { _ = c.Close() })

	return c
}

// A namespace shared from the menu can be used from another machine: a
// session created there starts in the directory of the namespace's last
// session, and its shell answers through the tunnel.
func TestShareNamespace(t *testing.T) {
	e := setupTM(t)
	opt := e.withRelay(t)

	dir, err := os.MkdirTemp("", "tmshare")
	e.E(err)
	e.Cleanup(func() { _ = os.RemoveAll(dir) })

	_, err = e.client().CreateSession(proto.CreateSession{ID: "base", NS: e.ns, Name: "base", Cwd: dir})
	e.E(err)

	tm := e.start()
	tm.must("base")

	mark := tm.mark()
	tm.write("/share" + keyEnter)
	tm.mustFrom(mark, "machines you let in")

	mark = tm.mark()
	tm.write(keyEnter)
	tm.mustFrom(mark, "next 3 minutes")

	page := tm.since(mark)

	mark = tm.mark()
	tm.write(keyEnter) // back to the menu
	tm.mustFrom(mark, "base")

	addr, err := e.client().ShareNamespace(e.ns) // the same address, shown again
	e.E(err)

	// The page wrote the address whole, on a line of its own, for the terminal
	// to wrap: selecting it copies nothing else.
	e.Has(page, "\r\n"+addr+"\r\n")

	remote := e.remoteClient(addr, opt)

	sess, err := remote.CreateSession(proto.CreateSession{NS: e.ns})
	e.E(err)
	e.Eq(sess.Cwd, dir)
	e.Neq(sess.Name, "")

	conn, err := remote.Attach(e.ns, sess.ID, proto.Attach{Cols: 80, Rows: 24})
	e.E(err)

	defer func() { _ = conn.Close() }()

	e.E(conn.Write(proto.MsgInput, []byte("echo REMOTE-$((6*7))\n")))

	var out strings.Builder

	for !strings.Contains(out.String(), "REMOTE-42") {
		mt, payload, err := conn.Read()
		e.E(err)

		if mt == proto.MsgOutput {
			out.Write(payload)
		}
	}

	tm.write(keyCtrlC)
	tm.waitExit()
}

// A session made from another machine in a namespace shared with it starts in
// the directory picked there — one of this machine's — and is named after it,
// as a session made here is. A directory this machine doesn't have is left for
// that of the namespace's last session.
func TestRemoteSessionStartsInPickedDir(t *testing.T) {
	a := setupTM(t)
	opt := a.withRelay(t)

	root, err := os.MkdirTemp("", "tmpick")
	a.E(err)
	a.Cleanup(func() { _ = os.RemoveAll(root) })

	root, err = filepath.EvalSymlinks(root)
	a.E(err)

	last, picked := filepath.Join(root, "last", "dir"), filepath.Join(root, "proj", "pkg")
	a.E(os.MkdirAll(last, 0o700))
	a.E(os.MkdirAll(picked, 0o700))

	_, err = a.client().CreateSession(proto.CreateSession{ID: "prev", NS: a.ns, Name: "prev", Cwd: last})
	a.E(err)

	addr, err := a.client().ShareNamespace(a.ns)
	a.E(err)

	b := a.otherHome()
	b.env = append(b.env, config.EnvDERPMapURL+"="+opt.DERPMapURL)
	b.startServer()

	c := b.client()
	_, err = c.Connect(addr)
	b.E(err)

	// The first answer waits for the namespace's tunnel to come up.
	var name string

	b.True(gone(func() bool {
		name, err = c.ProposeName(a.ns, filepath.Join(root, "missing"))

		return err == nil
	}))
	b.Eq(name, "last/dir")

	name, err = c.ProposeName(a.ns, picked)
	b.E(err)
	b.Eq(name, "proj/pkg")

	sess, err := c.CreateSession(proto.CreateSession{NS: a.ns, Name: name, Cwd: picked})
	b.E(err)
	b.Eq(sess.Cwd, picked)

	// Where a session was started from another machine leads that machine's
	// picker next time: it is among the directories this one says it knows.
	known, err := c.KnownDirs(a.ns)
	b.E(err)
	b.Eq(known.Recent, []string{picked})
}
