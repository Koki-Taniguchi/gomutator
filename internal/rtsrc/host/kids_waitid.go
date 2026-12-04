//go:build linux || darwin

package host

import (
	"syscall"
	"unsafe"
)

// hasChildren reports whether a process this one started is still its
// child: one that runs, or one that ended and was not waited for (a
// Process.Release, a Start without a Wait), which stays until this process
// ends and is in no usage. waitid looks without taking anything (WNOWAIT:
// a later Wait gets the status) and without waiting (WNOHANG); it fails
// with ECHILD when there is none. The system call is the same on both
// systems, to the place of what the process used, which Linux has last and
// is not asked for; its result is at most 128 bytes (Linux's siginfo; 104
// on Darwin).
//
// What neither this nor the usage has: a process started while SIGCHLD is
// ignored (signal.Ignore), which the system takes away as it ends, and on
// Linux adds to no usage.
//
// A variable for the tests.
var hasChildren = func() bool {
	var info [16]uint64
	const all = 0 // P_ALL
	_, _, err := syscall.Syscall6(syscall.SYS_WAITID, all, 0, uintptr(unsafe.Pointer(&info)), syscall.WEXITED|syscall.WNOHANG|syscall.WNOWAIT, 0, 0)
	return err != syscall.ECHILD
}
