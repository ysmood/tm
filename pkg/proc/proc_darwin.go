package proc

import (
	"bytes"
	"errors"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// foreground is the foreground process group of pid's controlling terminal (its
// tpgid), which is also the pid of that group's leader; 0 when it can't be read.
func foreground(pid int) int {
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return 0
	}

	return int(k.Eproc.Tpgid)
}

// proc_pidinfo's PROC_PIDVNODEPATHINFO fills a struct proc_vnodepathinfo: the
// process's current directory, then its root directory, each a struct
// vnode_info_path — a 152-byte struct vnode_info followed by a MAXPATHLEN,
// NUL-terminated path.
const (
	procPIDVnodePathInfo = 9
	vnodeInfoSize        = 152
	maxPathLen           = 1024
	vnodePathInfoSize    = 2 * (vnodeInfoSize + maxPathLen)
)

// cwd is pid's working directory. macOS has no file to read it from, only
// libproc's proc_pidinfo, which is called the way golang.org/x/sys/unix calls
// libSystem — through a trampoline (proc_darwin.s) — since tm builds without cgo.
func cwd(pid int) (string, error) {
	buf := make([]byte, vnodePathInfoSize)

	n, _, errno := syscall6(procPidinfoAddr, uintptr(pid), procPIDVnodePathInfo, 0,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0)
	if int(n) != len(buf) {
		if errno != 0 {
			return "", errno
		}

		return "", errors.New("proc_pidinfo: short read")
	}

	path := buf[vnodeInfoSize : vnodeInfoSize+maxPathLen]
	if end := bytes.IndexByte(path, 0); end >= 0 {
		path = path[:end]
	}

	return string(path), nil
}

//go:cgo_import_dynamic libc_proc_pidinfo proc_pidinfo "/usr/lib/libSystem.B.dylib"

// procPidinfoAddr is the address of the trampoline to libSystem's proc_pidinfo,
// set in proc_darwin.s.
var procPidinfoAddr uintptr

// syscall6 calls the C function at fn with the runtime's libc calling
// convention, as golang.org/x/sys/unix does for every libSystem call.
//
//go:linkname syscall6 syscall.syscall6
func syscall6(fn, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2 uintptr, err syscall.Errno)
