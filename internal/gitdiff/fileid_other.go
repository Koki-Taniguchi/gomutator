//go:build !unix

package gitdiff

import "os"

type fileKey struct {
	dev uint64
	ino uint64
}

func fileID(os.FileInfo) (fileKey, bool) {
	return fileKey{}, false
}
