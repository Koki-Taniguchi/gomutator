//go:build unix && !linux && !darwin

package host

// hasChildren reports whether a process this one started is still its
// child (kids_waitid.go). Package syscall has no non-consuming peek here
// (waitid with WNOWAIT is only wired on Linux and Darwin); returning false
// leaves waited children to Getrusage(RUSAGE_CHILDREN) and un-waited children
// to the engine's test-log fallback, rather than marking zero-child binaries
// as Kids on every run (Codex review 25, 9).
//
// A variable for the tests.
var hasChildren = func() bool { return false }
