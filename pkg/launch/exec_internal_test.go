package launch

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ysmood/got"
)

// A program run through the system linker is told apart by its executable
// being the linker, whichever path the linker was found at.
func TestLinkerOf(t *testing.T) {
	g := got.T(t)

	g.Eq(linkerOf("/apex/com.android.runtime/bin/linker64"), "/system/bin/linker64")
	g.Eq(linkerOf("/system/bin/linker"), "/system/bin/linker")
	g.Eq(linkerOf("/data/data/com.termux/files/usr/bin/tm"), "")
}

// Run through the linker, tm runs a binary of its own through it too, telling
// it its path the way Termux does; a script, a system program, or anything
// tm wasn't run through the linker for runs as itself.
func TestWrap(t *testing.T) {
	g := got.T(t)
	dir := t.TempDir()

	bin := filepath.Join(dir, "zsh")
	g.E(os.WriteFile(bin, []byte("\x7fELF\x02\x01\x01"), 0o755))

	script := filepath.Join(dir, "script")
	g.E(os.WriteFile(script, []byte("#!/bin/sh\n"), 0o755))

	const linker = "/system/bin/linker64"

	env := []string{"A=1", envSelfExe + "=/stale/tm"}

	path, argv, out := wrap(linker, bin, []string{"-l"}, env)
	g.Eq(path, linker)
	g.Eq(argv, []string{linker, bin, "-l"})
	g.Eq(out, []string{"A=1", envSelfExe + "=" + bin})

	path, argv, out = wrap("", bin, []string{"-l"}, env)
	g.Eq(path, bin)
	g.Eq(argv, []string{bin, "-l"})
	g.Eq(out, env)

	path, argv, _ = wrap(linker, script, nil, env)
	g.Eq(path, script)
	g.Eq(argv, []string{script})

	path, _, _ = wrap(linker, "/system/bin/sh", nil, env)
	g.Eq(path, "/system/bin/sh")

	path, _, _ = wrap(linker, filepath.Join(dir, "missing"), nil, env)
	g.Eq(path, filepath.Join(dir, "missing"))
}
