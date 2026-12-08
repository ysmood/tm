//go:build !windows

package proc

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ysmood/got"
)

// exe is a fresh executable file named name, by its absolute path.
func exe(t *testing.T, name string) string {
	g := got.T(t)
	p := filepath.Join(t.TempDir(), name)
	g.E(os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755))

	return p
}

func TestLoginShell(t *testing.T) {
	g := got.T(t)
	bash := exe(t, "bash")
	nologin := exe(t, "nologin")


	const missing = "/no/such/shell"

	none := []string{missing}

	entry := func(shell string) string { return "u:x:1000:1000::/home/u:" + shell }

	// $SHELL wins over the passwd database.
	g.Eq(loginShell("/bin/zsh", none, entry(bash)), "/bin/zsh")

	// Without $SHELL, the first usable passwd entry's shell.
	g.Eq(loginShell("", none, "", entry(bash)), bash)
	g.Eq(loginShell("", none, entry(nologin), entry(bash)), bash)
	g.Eq(loginShell("", none, entry(missing), entry(bash)), bash)
	g.Eq(loginShell("", none, entry(""), entry(bash)), bash)
	g.Eq(loginShell("", none, "malformed", entry(bash)), bash)

	// No usable entry: the first fallback that exists.
	g.Eq(loginShell("", []string{missing, bash}, entry(nologin)), bash)

	// Nothing usable at all: /bin/sh.
	g.Eq(loginShell("", none, entry(nologin), ""), "/bin/sh")
	g.Eq(loginShell("", nil), "/bin/sh")
}

func TestPasswdFile(t *testing.T) {
	g := got.T(t)
	p := filepath.Join(t.TempDir(), "passwd")
	g.E(os.WriteFile(p, []byte(
		"root:x:0:0:root:/root:/bin/bash\n"+
			"# comment\n"+
			"u:x:1000:1000::/home/u:/bin/zsh\n"), 0o644))

	g.Eq(passwdFile(p, "1000"), "u:x:1000:1000::/home/u:/bin/zsh")
	g.Eq(passwdFile(p, "0"), "root:x:0:0:root:/root:/bin/bash")
	g.Eq(passwdFile(p, "42"), "")
	g.Eq(passwdFile(filepath.Join(t.TempDir(), "none"), "0"), "")
}
