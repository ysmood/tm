// Package naming generates default session names from the working directory,
// or the current time.
package naming

import (
	"fmt"
	"path/filepath"
	"time"
)

// Generate returns a default session name for cwd: its last two path elements
// (e.g. "/a/b/c/d" -> "c/d"), so directories of the same name under different
// parents stay distinguishable, or a timestamp when cwd has none. It is the
// directory itself, not the git repository it is in: a session started in a
// repository's subdirectory was started there on purpose.
func Generate(cwd string, now time.Time) string {
	if cwd != "" {
		base := filepath.Base(cwd)
		if base != "." && base != string(filepath.Separator) && base != "" {
			return lastTwo(cwd)
		}
	}

	return now.Format("2006-01-02-150405")
}

// lastTwo returns the final two elements of path joined ("/a/b/c/d" -> "c/d"), or
// just the final element when the path has only one ("/a" -> "a").
func lastTwo(path string) string {
	base := filepath.Base(path)
	parent := filepath.Base(filepath.Dir(path))

	if parent == "." || parent == string(filepath.Separator) {
		return base
	}

	return filepath.Join(parent, base)
}

// Unique returns base if it is free, otherwise base with the smallest "-N"
// suffix (starting at 2) that is not present in taken.
func Unique(base string, taken map[string]bool) string {
	if !taken[base] {
		return base
	}

	for i := 2; ; i++ {
		candidate := fmt.Sprintf("%s-%d", base, i)
		if !taken[candidate] {
			return candidate
		}
	}
}
