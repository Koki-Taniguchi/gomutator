//go:build linux

package main

import (
	"syscall"
	"unsafe"
)

const prGetChildSubreaper = 37

// isSubreaper reports whether PR_SET_CHILD_SUBREAPER is set on this process
// (in which case orphaned descendants of test binaries are re-parented to it).
func isSubreaper() bool {
	var v int32
	_, _, errno := syscall.Syscall(syscall.SYS_PRCTL, prGetChildSubreaper, uintptr(unsafe.Pointer(&v)), 0)
	return errno == 0 && v != 0
}
