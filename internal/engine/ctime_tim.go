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
func changeTime(fi os.FileInfo) int64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Ctim.Nano()
	}
	return 0
}
