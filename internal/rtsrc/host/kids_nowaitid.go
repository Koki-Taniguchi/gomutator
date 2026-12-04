//go:build unix && !linux && !darwin

package host

// hasChildren reports whether a process this one started is still its
// child (kids_waitid.go). Package syscall has no call here that looks
// without taking the process's status away from the tests: it may be, so
// every binary is taken to have started one.
//
// A variable for the tests.
var hasChildren = func() bool { return true }
