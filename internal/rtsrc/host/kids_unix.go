//go:build unix

package host

import "syscall"

// usage is what the processes this one started, and waited for, have used:
// all zero until the first of them ends, and other at every one that does
// (its page faults, at least, add up). Not the ones still running, nor the
// ones never waited for. (On Linux the first os.StartProcess, or
// os.FindProcess, of a process starts and waits for one of its own, to see
// what the kernel has: it counts, for the test that called it.)
type usage = syscall.Rusage

// childUsage is a variable for the tests, which give the host a usage of
// their own.
var childUsage = func() (u usage) {
	_ = syscall.Getrusage(syscall.RUSAGE_CHILDREN, &u) // fails for a bad address only
	return u
}
