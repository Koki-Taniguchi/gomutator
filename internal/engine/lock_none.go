//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd)

package engine

import "os"

// canLock reports whether lockFile locks on this platform: syscall has no
// flock here (Windows, Solaris, illumos, AIX, ...).
const canLock = false

// lockFile does not lock: the cache is not guarded on this platform.
func lockFile(*os.File) error { return nil }
