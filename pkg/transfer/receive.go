package transfer

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ysmood/tm/pkg/proto"
)

// Receiver writes the item a copy stream carries into a directory, under a
// name. What arrives comes from another machine, so nothing it says is
// trusted to stay inside the destination: every path is checked, a folder's
// entries are written through an os.Root, which follows no link out of it,
// and nothing is written through a link the copy made.
//
// The item is written under a temporary name beside its destination and moved
// into place once all of it has arrived, so a copy that fails, or is cut off,
// leaves nothing behind.
type Receiver struct {
	dir, name string
	overwrite bool

	// tmp is the temporary copy, once the first entry made it, and root the
	// same when the item is a folder.
	tmp  string
	root *os.Root
	// file is the file being written, at path within the item, with entry
	// what it should end up as.
	file  *os.File
	path  string
	entry proto.CopyEntry
	// dirs is the folders made, whose mode and time are set once they are
	// filled, and links the links, which nothing is written through.
	dirs  []proto.CopyEntry
	links []string

	stat     proto.CopyStat
	progress func(int64)
}

// Prepare checks that an item called name can be copied into directory dir:
// dir is a directory, name is a plain file name, and nothing is called that
// there already — unless overwrite lets the copy replace it.
func Prepare(dir, name string, overwrite bool) (*Receiver, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) || !filepath.IsLocal(name) {
		return nil, errors.New("not a file name: " + name)
	}

	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return nil, errors.New("not a directory: " + dir)
	}

	r := &Receiver{dir: dir, name: name, overwrite: overwrite}

	return r, r.free()
}

// Dest is where the item ends up.
func (r *Receiver) Dest() string { return filepath.Join(r.dir, r.name) }

// free reports whether the destination can be written: nothing is there, or
// the copy may replace it.
func (r *Receiver) free() error {
	if _, err := os.Lstat(r.Dest()); err == nil && !r.overwrite {
		return errors.New(r.name + " is already in " + r.dir)
	}

	return nil
}

// Run receives the item on c, which the other end is sending (see Send), and
// returns once it is in place and the other end was told so. It tells
// progress how many bytes of files it has written so far, as it goes. On any
// failure what arrived is removed, and the other end is told why.
func (r *Receiver) Run(c *proto.Conn, progress func(received int64)) (proto.CopyStat, error) {
	c.KeepAlive(proto.PingEvery, proto.PingTimeout)

	r.progress = progress

	theirs, err := r.receive(c)
	if err != nil {
		r.discard()

		// The other end knows already what it said itself.
		if !theirs {
			_ = c.WriteString(proto.MsgError, err.Error())
		}

		return r.stat, err
	}

	return r.stat, c.Write(proto.MsgOK, nil)
}

// receive reads the stream until the item is in place. theirs reports that a
// failure is the other end's: it gave up, or is gone.
func (r *Receiver) receive(c *proto.Conn) (theirs bool, err error) {
	for {
		mt, payload, err := c.Read()
		if err != nil {
			return true, errors.New("the copy was cut off")
		}

		switch mt {
		case proto.MsgEntry:
			var e proto.CopyEntry
			if err := json.Unmarshal(payload, &e); err != nil {
				return false, err
			}

			if err := r.next(e); err != nil {
				return false, err
			}
		case proto.MsgData:
			if err := r.write(payload); err != nil {
				return false, err
			}
		case proto.MsgDone:
			var sent proto.CopyStat
			if err := json.Unmarshal(payload, &sent); err != nil {
				return false, err
			}

			return false, r.finish(sent)
		case proto.MsgError:
			return true, &proto.RemoteError{Msg: string(payload)}
		case proto.MsgBye:
			return true, &proto.ByeError{Reason: string(payload)}
		}
	}
}

// next ends the file being written and starts entry e.
func (r *Receiver) next(e proto.CopyEntry) error {
	if err := r.closeFile(); err != nil {
		return err
	}

	if r.tmp == "" {
		return r.first(e)
	}

	if r.root == nil {
		return errors.New("a file holds no entries")
	}

	path := filepath.FromSlash(e.Path)
	if !filepath.IsLocal(path) || filepath.Clean(path) != path {
		return errors.New("not a path within the copy: " + e.Path)
	}

	for _, link := range r.links {
		if strings.HasPrefix(path, link+string(filepath.Separator)) {
			return errors.New("an entry behind a link: " + e.Path)
		}
	}

	switch e.Type {
	case proto.EntryFile:
		// Never an entry that is there already — a link, say, to write through.
		f, err := r.root.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}

		r.file, r.path, r.entry = f, path, e
	case proto.EntryDir:
		if err := r.root.Mkdir(path, 0o700); err != nil {
			return err
		}

		r.dirs = append(r.dirs, e)
	case proto.EntryLink:
		if err := r.root.Symlink(e.Link, path); err != nil {
			return err
		}

		r.links = append(r.links, path)
	default:
		return errors.New("an entry of an unknown type: " + e.Type)
	}

	return nil
}

// first makes the temporary copy from the item's own entry, which comes
// first.
func (r *Receiver) first(e proto.CopyEntry) error {
	if e.Path != "" {
		return errors.New("the copy did not start with the item itself")
	}

	var b [6]byte

	_, _ = rand.Read(b[:])
	tmp := filepath.Join(r.dir, "."+r.name+".tm-"+hex.EncodeToString(b[:]))

	switch e.Type {
	case proto.EntryFile:
		f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}

		r.file, r.path, r.entry = f, "", e
	case proto.EntryDir:
		if err := os.Mkdir(tmp, 0o700); err != nil {
			return err
		}

		root, err := os.OpenRoot(tmp)
		if err != nil {
			_ = os.Remove(tmp)

			return err
		}

		r.root = root
		r.dirs = append(r.dirs, e)
	case proto.EntryLink:
		if err := os.Symlink(e.Link, tmp); err != nil {
			return err
		}
	default:
		return errors.New("an entry of an unknown type: " + e.Type)
	}

	r.tmp = tmp

	return nil
}

// write adds data to the file being written.
func (r *Receiver) write(data []byte) error {
	if r.file == nil {
		return errors.New("data for no file")
	}

	if _, err := r.file.Write(data); err != nil {
		return err
	}

	r.stat.Bytes += int64(len(data))

	if r.progress != nil {
		r.progress(r.stat.Bytes)
	}

	return nil
}

// closeFile ends the file being written, if any, giving it its mode and time.
func (r *Receiver) closeFile() error {
	f := r.file
	if f == nil {
		return nil
	}

	r.file = nil

	if err := f.Close(); err != nil {
		return err
	}

	r.stat.Files++

	return r.dress(r.path, r.entry)
}

// dress gives the entry at path within the item, "" for the item itself, the
// mode and time it had where it came from.
func (r *Receiver) dress(path string, e proto.CopyEntry) error {
	mode, at := os.FileMode(e.Mode).Perm(), time.Unix(0, e.MTime)

	if path == "" {
		if err := os.Chmod(r.tmp, mode); err != nil {
			return err
		}

		return os.Chtimes(r.tmp, at, at)
	}

	if err := r.root.Chmod(path, mode); err != nil {
		return err
	}

	return r.root.Chtimes(path, at, at)
}

// finish checks that everything sent arrived, and moves the item into place.
func (r *Receiver) finish(sent proto.CopyStat) error {
	if err := r.closeFile(); err != nil {
		return err
	}

	if r.tmp == "" || sent.Files != r.stat.Files || sent.Bytes != r.stat.Bytes {
		return errors.New("the copy arrived incomplete")
	}

	r.stat.Skipped, r.stat.SkippedMore = sent.Skipped, sent.SkippedMore

	if err := r.free(); err != nil {
		return err
	}

	// Deepest first: a folder's time changes as it is filled, and one that
	// can't be written to can't be filled.
	for _, e := range slices.Backward(r.dirs) {
		if err := r.dress(filepath.FromSlash(e.Path), e); err != nil {
			return err
		}
	}

	if r.root != nil {
		_ = r.root.Close()
		r.root = nil
	}

	// Replacing a folder takes it away whole: what the new one doesn't hold
	// is not left in it.
	if err := os.RemoveAll(r.Dest()); err != nil {
		return err
	}

	return os.Rename(r.tmp, r.Dest())
}

// discard removes what a failed copy wrote.
func (r *Receiver) discard() {
	if r.file != nil {
		_ = r.file.Close()
		r.file = nil
	}

	if r.root != nil {
		_ = r.root.Close()
		r.root = nil
	}

	if r.tmp == "" {
		return
	}

	// A folder already given a mode that forbids writing to it can't be
	// emptied until it is given back.
	_ = filepath.WalkDir(r.tmp, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(path, 0o700)
		}

		return nil
	})

	_ = os.RemoveAll(r.tmp)
}
