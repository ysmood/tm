package proc

import (
	"bytes"
	"os"
	"strconv"
	"strings"
)

// foreground is the foreground process group of pid's controlling terminal (its
// tpgid), which is also the pid of that group's leader; 0 when it can't be read.
func foreground(pid int) int {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0
	}

	// The command name before the fields is in parentheses and may itself hold
	// spaces or ')', so they are counted from the last ')': state, ppid, pgrp,
	// session, tty_nr, tpgid.
	_, rest, ok := bytes.CutLast(stat, []byte(")"))
	if !ok {
		return 0
	}

	const tpgid = 5

	fields := strings.Fields(string(rest))
	if len(fields) <= tpgid {
		return 0
	}

	pg, _ := strconv.Atoi(fields[tpgid])

	return pg
}

// cwd is pid's working directory.
func cwd(pid int) (string, error) {
	return os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd")
}
