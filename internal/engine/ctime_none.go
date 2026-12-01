//go:build !(darwin || freebsd || netbsd || dragonfly || linux || openbsd || solaris)

package engine

import "os"

// hasChangeTime reports whether changeTime gives the change time here: not
// on Windows, AIX, ..., where a file edited to the same size with its
// modification time set back keeps its last hash.
const hasChangeTime = false

// changeTime is 0: the file's change time is not known here.
func changeTime(os.FileInfo) int64 { return 0 }
