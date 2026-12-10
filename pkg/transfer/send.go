// Package transfer copies one file or folder over a copy stream (see
// proto.KindCopy): Send walks the item and streams it, entry by entry, and
// Receiver writes what arrives beside its destination, moving it into place
// once all of it is there. The client runs one end on the machine it is on,
// and the server of the other machine runs the other.
package transfer

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/ysmood/tm/pkg/proto"
)

const (
	// chunk is how much of a file one MsgData frame carries: what a frame
	// sends in a single write.
	chunk = 32 << 10
	// maxSkipped is how many of the entries left out a copy names.
	maxSkipped = 5
	// replyGrace is how long a sender whose stream broke waits for the other
	// end's reason, which was sent before it closed the stream.
	replyGrace = 2 * time.Second
)

// Scan counts what copying the item at path sends, for the progress shown.
func Scan(path string) (proto.CopyStat, error) {
	stat := proto.CopyStat{Name: filepath.Base(path)}

	err := filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if !d.Type().IsRegular() {
			return nil
		}

		info, err := d.Info()
		if err != nil {
			return err
		}

		stat.Files++
		stat.Bytes += info.Size()

		return nil
	})

	return stat, err
}

// connError is a failure of the stream itself, rather than of reading what
// is copied: the other end is gone, or said why it gave up and closed.
type connError struct{ error }

// Send streams the item at path on c, whose copy the other end has accepted,
// and returns once that end says it has all of it in place. It tells progress
// how many bytes of files it has sent so far, as it goes. A file or folder it
// can't read ends the copy, which the other end then discards; the devices,
// sockets and pipes a copy can't carry are left out and named in the result.
func Send(c *proto.Conn, path string, progress func(sent int64)) (proto.CopyStat, error) {
	// The other end keeps the stream alive while it only listens, and so must
	// this one: it reads nothing but that end's verdict.
	c.KeepAlive(proto.PingEvery, proto.PingTimeout)

	reply := make(chan error, 1)

	go func() {
		_, err := proto.ReadReply(c)
		reply <- err
	}()

	s := &sender{c: c, root: path, progress: progress, buf: make([]byte, chunk)}

	err := filepath.WalkDir(path, s.visit)
	if err == nil {
		err = s.write(proto.MsgDone, s.stat)
	}

	var broken connError

	switch {
	case err == nil:
		return s.stat, <-reply
	case errors.As(err, &broken):
		// The other end gave up: what it said, sent before it closed the
		// stream, is the reason.
		select {
		case rerr := <-reply:
			if rerr != nil {
				err = rerr
			}
		case <-time.After(replyGrace):
		}
	default:
		_ = c.WriteString(proto.MsgError, err.Error())
	}

	return s.stat, err
}

// sender is one Send under way.
type sender struct {
	c        *proto.Conn
	root     string
	progress func(int64)
	buf      []byte
	stat     proto.CopyStat
}

// write sends one frame with a JSON payload.
func (s *sender) write(t proto.MsgType, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}

	if err := s.c.Write(t, data); err != nil {
		return connError{err}
	}

	return nil
}

// visit sends one entry of the walk.
func (s *sender) visit(path string, d fs.DirEntry, err error) error {
	if err != nil {
		return err
	}

	rel, err := filepath.Rel(s.root, path)
	if err != nil {
		return err
	}

	if rel == "." {
		rel = ""
	}

	info, err := d.Info()
	if err != nil {
		return err
	}

	e := proto.CopyEntry{
		Path:  filepath.ToSlash(rel),
		Mode:  uint32(info.Mode().Perm()),
		MTime: info.ModTime().UnixNano(),
	}

	switch mode := info.Mode(); {
	case mode.IsRegular():
		return s.file(path, e)
	case mode.IsDir():
		e.Type = proto.EntryDir
	case mode&fs.ModeSymlink != 0:
		e.Type = proto.EntryLink

		if e.Link, err = os.Readlink(path); err != nil {
			return err
		}
	default:
		if rel == "" {
			return errors.New("not a file or a folder: " + path)
		}

		s.skip(e.Path)

		return nil
	}

	return s.write(proto.MsgEntry, e)
}

// skip notes an entry left out.
func (s *sender) skip(path string) {
	if len(s.stat.Skipped) < maxSkipped {
		s.stat.Skipped = append(s.stat.Skipped, path)
	} else {
		s.stat.SkippedMore++
	}
}

// file sends a file: its entry, then what it holds.
func (s *sender) file(path string, e proto.CopyEntry) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}

	defer func() { _ = f.Close() }()

	e.Type = proto.EntryFile

	if info, err := f.Stat(); err == nil {
		e.Size = info.Size()
	}

	if err := s.write(proto.MsgEntry, e); err != nil {
		return err
	}

	for {
		n, err := f.Read(s.buf)
		if n > 0 {
			if werr := s.c.Write(proto.MsgData, s.buf[:n]); werr != nil {
				return connError{werr}
			}

			s.stat.Bytes += int64(n)

			if s.progress != nil {
				s.progress(s.stat.Bytes)
			}
		}

		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return err
		}
	}

	s.stat.Files++

	return nil
}
