//go:build unix

package transfer_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/proto"
	"github.com/ysmood/tm/pkg/transfer"
)

// What these tests copy is called proj, and a link in it out.
const (
	proj = "proj"
	out  = "out"
)

// pipe is the two ends of a copy stream.
func pipe(g got.G) (*proto.Conn, *proto.Conn) {
	a, b := net.Pipe()
	ca, cb := proto.NewConn(a), proto.NewConn(b)

	g.Cleanup(func() { _ = ca.Close(); _ = cb.Close() })

	return ca, cb
}

// outcome is how the two ends of a copy ended.
type outcome struct {
	sent, received proto.CopyStat
	sendErr, err   error
}

// copyTo copies src into directory dir as name, and waits for both ends.
func copyTo(g got.G, src, dir, name string, overwrite bool) outcome {
	g.Helper()

	rcv, err := transfer.Prepare(dir, name, overwrite)
	if err != nil {
		return outcome{err: err}
	}

	a, b := pipe(g)

	var (
		out  outcome
		done = make(chan struct{})
	)

	go func() {
		defer close(done)

		out.sent, out.sendErr = transfer.Send(a, src, nil)
	}()

	out.received, out.err = rcv.Run(b, nil)
	// As the server does once its end of a stream is done.
	_ = b.Close()

	<-done

	return out
}

// write makes a file, and the directories it is in.
func write(g got.G, path string, data []byte, mode os.FileMode) {
	g.Helper()
	g.E(os.MkdirAll(filepath.Dir(path), 0o755))
	g.E(os.WriteFile(path, data, mode))
	g.E(os.Chmod(path, mode))
}

// names is what directory dir holds, hidden entries too.
func names(g got.G, dir string) []string {
	g.Helper()

	entries, err := os.ReadDir(dir)
	g.E(err)

	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Name()
	}

	return out
}

// A folder arrives as it was: its files with what they hold, their modes and
// times, its empty folders, and its links as links.
func TestCopyFolder(t *testing.T) {
	g := got.T(t)
	src, dst := filepath.Join(t.TempDir(), "proj"), t.TempDir()

	big := make([]byte, 3<<20+17)
	_, _ = rand.Read(big)

	write(g, filepath.Join(src, "README"), []byte("hello\n"), 0o644)
	write(g, filepath.Join(src, "bin", "run"), []byte("#!/bin/sh\n"), 0o755)
	write(g, filepath.Join(src, "data", "big"), big, 0o600)
	write(g, filepath.Join(src, "data", "empty"), nil, 0o644)
	g.E(os.Mkdir(filepath.Join(src, "void"), 0o755))
	g.E(os.Mkdir(filepath.Join(src, "locked"), 0o555))
	g.E(os.Symlink("../README", filepath.Join(src, "bin", "doc")))
	g.E(os.Symlink("/nowhere/at/all", filepath.Join(src, "dangling")))

	old := time.Date(2020, 2, 3, 4, 5, 6, 0, time.UTC)
	g.E(os.Chtimes(filepath.Join(src, "README"), old, old))
	g.E(os.Chtimes(filepath.Join(src, "void"), old, old))

	out := copyTo(g, src, dst, "copy", false)
	g.E(out.sendErr)
	g.E(out.err)
	g.Eq(out.sent.Files, 4)
	g.Eq(out.sent.Bytes, int64(len(big)+6+10))
	g.Eq(out.received.Files, 4)

	// Nothing but the copy is left in the destination.
	g.Eq(names(g, dst), []string{"copy"})

	at := filepath.Join(dst, "copy")

	got, err := os.ReadFile(filepath.Join(at, "data", "big"))
	g.E(err)
	g.True(bytes.Equal(got, big))

	for path, mode := range map[string]os.FileMode{
		"README": 0o644, "bin/run": 0o755, "data/big": 0o600, "locked": 0o555, "void": 0o755,
	} {
		info, err := os.Stat(filepath.Join(at, path))
		g.E(err)
		g.Desc("mode of %s", path).Eq(info.Mode().Perm(), mode)
	}

	for _, path := range []string{"README", "void"} {
		info, err := os.Stat(filepath.Join(at, path))
		g.E(err)
		g.Desc("time of %s", path).True(info.ModTime().Equal(old))
	}

	link, err := os.Readlink(filepath.Join(at, "bin", "doc"))
	g.E(err)
	g.Eq(link, "../README")

	link, err = os.Readlink(filepath.Join(at, "dangling"))
	g.E(err)
	g.Eq(link, "/nowhere/at/all")

	g.Eq(names(g, filepath.Join(at, "data")), []string{"big", "empty"})
	g.Len(names(g, filepath.Join(at, "void")), 0)

	g.E(os.Chmod(filepath.Join(at, "locked"), 0o755)) // so the test can clean up
}

// A single file is copied under the name asked for.
func TestCopyFile(t *testing.T) {
	g := got.T(t)
	src, dst := filepath.Join(t.TempDir(), "notes.txt"), t.TempDir()

	write(g, src, []byte("remember"), 0o640)

	out := copyTo(g, src, dst, "kept.txt", false)
	g.E(out.sendErr)
	g.E(out.err)
	g.Eq(out.sent.Files, 1)

	got, err := os.ReadFile(filepath.Join(dst, "kept.txt"))
	g.E(err)
	g.Eq(string(got), "remember")
	g.Eq(names(g, dst), []string{"kept.txt"})

	stat, err := transfer.Scan(src)
	g.E(err)
	g.Eq(stat, proto.CopyStat{Name: "notes.txt", Files: 1, Bytes: 8})
}

// What is there already is kept unless the copy may replace it, and then a
// folder is replaced whole: what the new one doesn't hold is gone.
func TestCopyOverwrite(t *testing.T) {
	g := got.T(t)
	src, dst := filepath.Join(t.TempDir(), "proj"), t.TempDir()

	write(g, filepath.Join(src, "new"), []byte("new"), 0o644)
	write(g, filepath.Join(dst, "proj", "old"), []byte("old"), 0o644)

	out := copyTo(g, src, dst, "proj", false)
	g.Has(out.err.Error(), "proj is already in")
	g.Eq(names(g, filepath.Join(dst, "proj")), []string{"old"})

	out = copyTo(g, src, dst, "proj", true)
	g.E(out.sendErr)
	g.E(out.err)
	g.Eq(names(g, dst), []string{proj})
	g.Eq(names(g, filepath.Join(dst, "proj")), []string{"new"})

	// Something that turned up while the copy ran is not replaced either.
	rcv, err := transfer.Prepare(dst, "late", false)
	g.E(err)

	a, b := pipe(g)

	go func() { _, _ = transfer.Send(a, src, nil) }()

	write(g, filepath.Join(dst, "late"), []byte("first"), 0o644)

	_, err = rcv.Run(b, nil)
	g.Has(err.Error(), "late is already in")

	got, err := os.ReadFile(filepath.Join(dst, "late"))
	g.E(err)
	g.Eq(string(got), "first")
	g.Eq(names(g, dst), []string{"late", "proj"})
}

// A name that is no plain file name, or a destination that is no directory,
// is refused before anything is sent.
func TestPrepareRefuses(t *testing.T) {
	g := got.T(t)
	dir := t.TempDir()

	for _, name := range []string{"", ".", "..", "a/b", `a\b`, "../x"} {
		_, err := transfer.Prepare(dir, name, true)
		g.Desc("name %q", name).Has(err.Error(), "not a file name")
	}

	_, err := transfer.Prepare(filepath.Join(dir, "missing"), "x", false)
	g.Has(err.Error(), "not a directory")
}

// A file that can't be read ends the copy, and nothing of it is left where it
// was going.
func TestCopyUnreadableLeavesNothing(t *testing.T) {
	g := got.T(t)

	if os.Getuid() == 0 {
		g.Skip("root reads everything")
	}

	src, dst := filepath.Join(t.TempDir(), "proj"), t.TempDir()

	write(g, filepath.Join(src, "a"), bytes.Repeat([]byte("a"), 100<<10), 0o644)
	write(g, filepath.Join(src, "b"), []byte("secret"), 0o000)

	out := copyTo(g, src, dst, "proj", false)
	g.Has(out.sendErr.Error(), "permission denied")
	g.Has(out.err.Error(), "permission denied")
	g.Len(names(g, dst), 0)
}

// A stream cut before the copy is done leaves nothing behind.
func TestCopyCutOffLeavesNothing(t *testing.T) {
	g := got.T(t)
	dst := t.TempDir()

	rcv, err := transfer.Prepare(dst, "proj", false)
	g.E(err)

	a, b := pipe(g)

	go func() {
		send(a, proto.CopyEntry{Type: proto.EntryDir, Mode: 0o755})
		send(a, proto.CopyEntry{Path: "half", Type: proto.EntryFile, Mode: 0o644})
		_ = a.Write(proto.MsgData, []byte("only the start"))
		_ = a.Close()
	}()

	_, err = rcv.Run(b, nil)
	g.Has(err.Error(), "cut off")
	g.Len(names(g, dst), 0)
}

// send writes one entry on c.
func send(c *proto.Conn, e proto.CopyEntry) { _ = c.Write(proto.MsgEntry, encode(e)) }

// encode is v as a frame carries it.
func encode(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}

	return data
}

// What the other machine sends is never trusted to stay inside the
// destination: an entry that would land outside it, or be written through a
// link, ends the copy, with nothing written anywhere.
func TestReceiverStaysInside(t *testing.T) {
	g := got.T(t)

	dir := proto.CopyEntry{Type: proto.EntryDir, Mode: 0o755}
	file := func(path string) proto.CopyEntry {
		return proto.CopyEntry{Path: path, Type: proto.EntryFile, Mode: 0o644}
	}

	outside := t.TempDir()

	link := func(to string) proto.CopyEntry {
		return proto.CopyEntry{Path: out, Type: proto.EntryLink, Link: to}
	}

	cases := map[string][]proto.CopyEntry{
		"a parent":             {dir, file("../escaped")},
		"a parent, deeper":     {dir, {Path: "sub", Type: proto.EntryDir, Mode: 0o755}, file("sub/../../escaped")},
		"an absolute path":     {dir, file(filepath.Join(outside, "escaped"))},
		"an unclean path":      {dir, file("./escaped")},
		"through a link":       {dir, link(outside), file(out + "/escaped")},
		"onto a link":          {dir, link(filepath.Join(outside, "escaped")), file(out)},
		"a folder behind link": {dir, link(outside), {Path: out + "/sub", Type: proto.EntryDir}},
		"no item first":        {file("escaped")},
		"entries in a file":    {{Type: proto.EntryFile, Mode: 0o644}, file("escaped")},
		"an unknown type":      {dir, {Path: "dev", Type: "device"}},
		"a file twice":         {dir, file("same"), file("same")},
	}

	for name, entries := range cases {
		dst := t.TempDir()

		rcv, err := transfer.Prepare(dst, "proj", false)
		g.E(err)

		a, b := pipe(g)

		go func() {
			for _, e := range entries {
				send(a, e)
				_ = a.Write(proto.MsgData, []byte("x"))
			}

			_ = a.Write(proto.MsgDone, encode(proto.CopyStat{Files: 1, Bytes: 1}))
		}()

		reply := make(chan error, 1)

		go func() {
			_, err := rcv.Run(b, nil)
			_ = b.Close()

			reply <- err
		}()

		// The sender is told why.
		_, rerr := proto.ReadReply(a)
		g.Desc("%s", name).Err(rerr)
		g.Desc("%s", name).Err(<-reply)

		_ = a.Close()

		g.Desc("%s", name).Len(names(g, dst), 0)
		g.Desc("%s", name).Len(names(g, outside), 0)
	}
}

// A copy that says it sent more than arrived is not put in place.
func TestReceiverChecksWhatArrived(t *testing.T) {
	g := got.T(t)
	dst := t.TempDir()

	rcv, err := transfer.Prepare(dst, "f", false)
	g.E(err)

	a, b := pipe(g)

	go func() {
		send(a, proto.CopyEntry{Type: proto.EntryFile, Mode: 0o644})
		_ = a.Write(proto.MsgData, []byte("half"))

		_ = a.Write(proto.MsgDone, encode(proto.CopyStat{Files: 1, Bytes: 8}))
		_, _ = proto.ReadReply(a)
	}()

	_, err = rcv.Run(b, nil)
	g.Has(err.Error(), "incomplete")
	g.Len(names(g, dst), 0)
}

// What a copy can't carry — a pipe, a socket — is left out and named.
func TestCopySkipsSpecialFiles(t *testing.T) {
	g := got.T(t)
	src, dst := filepath.Join(t.TempDir(), "proj"), t.TempDir()

	write(g, filepath.Join(src, "a"), []byte("a"), 0o644)
	g.E(syscall.Mkfifo(filepath.Join(src, "pipe"), 0o644))

	out := copyTo(g, src, dst, "proj", false)
	g.E(out.sendErr)
	g.E(out.err)
	g.Eq(out.sent.Skipped, []string{"pipe"})
	g.Eq(out.received.Skipped, []string{"pipe"})
	g.Eq(names(g, filepath.Join(dst, "proj")), []string{"a"})

	// One on its own is not a thing to copy.
	out = copyTo(g, filepath.Join(src, "pipe"), dst, "pipe", false)
	g.Has(out.sendErr.Error(), "not a file or a folder")
	g.Eq(names(g, dst), []string{proj})
}
