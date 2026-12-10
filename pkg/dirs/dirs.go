// Package dirs is what a machine knows of its own directories: the ones its
// user goes to often, and what one holds. The menu's directory picker reads
// them directly for the machine it runs on, and asks the server of another
// machine for a namespace that lives there (see proto.OpDirsKnown).
package dirs

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/ysmood/tm/pkg/proto"
)

// MaxRows caps how many directories are taken from a source that can be long
// — zoxide's database — so a huge one stays quick to filter.
const MaxRows = 500

const (
	// maxEntries and maxNames cap a listing, in entries and in the bytes of
	// their names, so that of a huge directory still fits a frame.
	maxEntries = 5000
	maxNames   = 256 << 10
)

// recentPrefix leads the key a directory has among the menu rows used
// recently (see store.Store.Recent).
const recentPrefix = "dir:"

// RecentKey names directory path among the menu rows used recently, so the
// directories new sessions started in lead the picker next time.
func RecentKey(path string) string { return recentPrefix + path }

// FromRecentKey is the directory a recently used row's key names, when it
// names one.
func FromRecentKey(key string) (path string, ok bool) {
	return strings.CutPrefix(key, recentPrefix)
}

// Zoxide is the directories zoxide knows, most used first, or none when
// zoxide isn't installed.
func Zoxide() []string {
	if _, err := exec.LookPath("zoxide"); err != nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	out, err := exec.CommandContext(ctx, "zoxide", "query", "--list").Output()
	if err != nil {
		return nil
	}

	lines := strings.Split(strings.TrimSpace(string(out)), "\n")

	return lines[:min(len(lines), MaxRows)]
}

// IsDir reports whether path is a directory, or a link to one.
func IsDir(path string) bool {
	info, err := os.Stat(path)

	return err == nil && info.IsDir()
}

// Expand turns a path as typed into an absolute one: "~" is the home
// directory. A relative path is refused: there is nothing it could start
// from on a machine the user isn't at.
func Expand(path string) (string, error) {
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}

		return filepath.Join(home, strings.TrimPrefix(path, "~")), nil
	}

	if !filepath.IsAbs(path) {
		return "", errors.New("not an absolute path: " + path)
	}

	return filepath.Clean(path), nil
}

// List is what directory dir holds: its subdirectories — a link to a
// directory counts as one — and everything else, as files. It is for sending
// to another machine: a directory too large to list in a frame is cut short,
// and says so.
func List(dir string) (proto.DirList, error) { return list(dir, true) }

// ListAll is List for the machine that asks, however much the directory holds.
func ListAll(dir string) (proto.DirList, error) { return list(dir, false) }

func list(dir string, capped bool) (proto.DirList, error) {
	entries, err := os.ReadDir(dir)
	if err != nil && len(entries) == 0 {
		return proto.DirList{}, err
	}

	list := proto.DirList{Path: dir}
	size := 0

	for i, e := range entries {
		name := e.Name()

		if size += len(name); capped && (i >= maxEntries || size > maxNames) {
			list.More = true

			break
		}

		if e.IsDir() || e.Type()&os.ModeSymlink != 0 && IsDir(filepath.Join(dir, name)) {
			list.Dirs = append(list.Dirs, name)
		} else {
			list.Files = append(list.Files, name)
		}
	}

	return list, nil
}
