// The trampoline proc_darwin.go calls libSystem's proc_pidinfo through, laid out
// as golang.org/x/sys/unix lays out its own (zsyscall_darwin_*.s). The same text
// assembles on amd64 and arm64.

#include "textflag.h"

TEXT libc_proc_pidinfo_trampoline<>(SB),NOSPLIT,$0-0
	JMP	libc_proc_pidinfo(SB)

GLOBL	·procPidinfoAddr(SB), RODATA, $8
DATA	·procPidinfoAddr(SB)/8, $libc_proc_pidinfo_trampoline<>(SB)
