package launch

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

// Android keeps an app from running the files it writes itself, so Termux runs
// a program of its own — tm, the shell, less — through the system's dynamic
// linker instead: `/system/bin/linker64 /abs/program args…`. The program then
// sees its own path as argv[0], while os.Executable names the linker. Termux
// does that for every exec through a preloaded library, which Go bypasses — it
// makes the system call itself — so tm does the same for the programs it runs.

// envSelfExe is where Termux puts the path of a program it ran through the
// linker, for that program: /proc/self/exe names the linker.
const envSelfExe = "TERMUX_EXEC__PROC_SELF_EXE"

// linker is the system linker this process was run through, or "" when it was
// run as itself.
var linker = sync.OnceValue(func() string {
	self, err := os.Executable()
	if err != nil {
		return ""
	}

	return linkerOf(self)
})

// linkerOf is the linker to run programs through when the running binary is
// self — the linker itself when a program was run through it — or "".
func linkerOf(self string) string {
	switch base := filepath.Base(self); base {
	case "linker64", "linker":
		return "/system/bin/" + base
	}

	return ""
}

// Self is the path of the running tm binary: os.Executable, unless tm was run
// through the system linker, which that names instead.
func Self() (string, error) {
	self, err := os.Executable()
	if err != nil || linker() == "" {
		return self, err
	}

	if filepath.IsAbs(os.Args[0]) {
		return os.Args[0], nil
	}

	if p := os.Getenv(envSelfExe); filepath.IsAbs(p) {
		return p, nil
	}

	return "", errors.New("tm was run through " + self + " with no path to its own binary")
}

// Command is exec.Command for name with args, run with env (nil: this
// process's own) — through the system linker where tm itself was (see Wrap).
func Command(name string, args, env []string) *exec.Cmd {
	return CommandContext(context.Background(), name, args, env)
}

// CommandContext is Command with exec.CommandContext's ctx.
func CommandContext(ctx context.Context, name string, args, env []string) *exec.Cmd {
	path, argv, env := Wrap(name, args, env)

	cmd := exec.CommandContext(ctx, path, argv[1:]...)
	cmd.Env = env

	return cmd
}

// Wrap is how to run name with args and env (nil: this process's own): the
// program to execute, its whole argv, and its environment. Where tm was run
// through the system linker, a program outside the system's own partitions is
// run through it too, with its path where Termux puts it; anything else runs
// as itself.
func Wrap(name string, args, env []string) (path string, argv, outEnv []string) {
	return wrap(linker(), name, args, env)
}

func wrap(linker, name string, args, env []string) (path string, argv, outEnv []string) {
	plain := func() (string, []string, []string) {
		return name, append([]string{name}, args...), env
	}

	if linker == "" {
		return plain()
	}

	found, err := exec.LookPath(name)
	if err != nil {
		return plain()
	}

	abs, err := filepath.Abs(found)
	if err != nil || onSystem(abs) || !isELF(abs) {
		return plain()
	}

	if env == nil {
		env = os.Environ()
	}

	return linker, append([]string{linker, abs}, args...), setEnv(env, envSelfExe, abs)
}

// onSystem reports whether path is on one of Android's read-only system
// partitions, whose programs run as themselves.
func onSystem(path string) bool {
	for _, dir := range []string{"/system/", "/system_ext/", "/apex/", "/vendor/", "/product/", "/odm/"} {
		if strings.HasPrefix(path, dir) {
			return true
		}
	}

	return false
}

// isELF reports whether path is an ELF binary, which the linker can run; a
// script it can't.
func isELF(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}

	defer func() { _ = f.Close() }()

	magic := make([]byte, 4)
	if _, err := io.ReadFull(f, magic); err != nil {
		return false
	}

	return bytes.Equal(magic, []byte("\x7fELF"))
}

// setEnv is env with key set to val.
func setEnv(env []string, key, val string) []string {
	out := make([]string, 0, len(env)+1)

	for _, kv := range env {
		if !strings.HasPrefix(kv, key+"=") {
			out = append(out, kv)
		}
	}

	return append(out, key+"="+val)
}
