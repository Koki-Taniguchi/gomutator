//go:build unix

package gitdiff

import (
	"os"
	"syscall"
)

type fileKey struct {
	dev uint64
	ino uint64
}

func fileID(st os.FileInfo) (fileKey, bool) {
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && sys != nil {
		return fileKey{dev: uint64(sys.Dev), ino: uint64(sys.Ino)}, true
	}
	return fileKey{}, false
}
