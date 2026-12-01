//go:build dragonfly || linux || openbsd || solaris

package engine

import (
	"os"
	"syscall"
)

// hasChangeTime reports whether changeTime gives the change time here.
const hasChangeTime = true

// changeTime is the inode change time of the file fi describes: writing the
// file sets it, and setting the modification time back sets it again.
// What os.Stat returns here holds a *syscall.Stat_t.
func changeTime(fi os.FileInfo) int64 {
	return fi.Sys().(*syscall.Stat_t).Ctim.Nano()
}
