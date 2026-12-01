//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package engine

import (
	"os"
	"syscall"
)

// canLock reports whether lockFile locks on this platform.
const canLock = true

// lockFile takes an exclusive lock on f, failing at once if another open
// file holds it. Closing f (or the process ending) lets go of it.
func lockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}
