//go:build !windows

package proc

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// LoginShell is the shell to start for the user running tm: $SHELL, else the
// login shell the passwd database lists for them, else /bin/bash if it
// exists, else /bin/sh.
//
// $SHELL is only a copy of the passwd entry that login, sshd or su - make, so
// it is missing wherever nothing logged the user in, such as a shell started as
// a container's first process. The entry is asked of NSS through getent first,
// which also sees users from LDAP or sssd, then read from /etc/passwd where
// there is no getent.
func LoginShell() string {
	uid := strconv.Itoa(os.Getuid())

	return loginShell(os.Getenv("SHELL"), fallbackShells, getent(uid), passwdFile("/etc/passwd", uid))
}

// fallbackShells are tried in order when the user has no usable passwd entry,
// such as a uid docker runs as that /etc/passwd doesn't list.
var fallbackShells = []string{"/bin/bash", "/bin/sh"}

func loginShell(env string, fallbacks []string, entries ...string) string {
	if env != "" {
		return env
	}

	for _, e := range entries {
		if s := entryShell(e); usableShell(s) {
			return s
		}
	}

	for _, s := range fallbacks {
		if usableShell(s) {
			return s
		}
	}

	return "/bin/sh"
}

// getent is the passwd entry NSS has for uid, "" when it can't be asked.
func getent(uid string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	out, err := exec.CommandContext(ctx, "getent", "passwd", uid).Output()
	if err != nil {
		return ""
	}

	line, _, _ := bytes.Cut(out, []byte("\n"))

	return string(line)
}

// passwdFile is the entry for uid in the passwd file at path, "" when it has none.
func passwdFile(path, uid string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Split(sc.Text(), ":")
		if len(fields) == 7 && fields[2] == uid {
			return sc.Text()
		}
	}

	return ""
}

// entryShell is the last of a passwd entry's seven fields, the login shell.
func entryShell(entry string) string {
	fields := strings.Split(strings.TrimSpace(entry), ":")
	if len(fields) != 7 {
		return ""
	}

	return fields[6]
}

// usableShell reports whether s is an executable that opens a shell: not the
// nologin or false that accounts without one list.
func usableShell(s string) bool {
	if !filepath.IsAbs(s) {
		return false
	}

	switch filepath.Base(s) {
	case "nologin", "false":
		return false
	}

	info, err := os.Stat(s)

	return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
}
