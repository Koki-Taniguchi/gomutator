//go:build !unix

package engine

import (
	"os"
	"os/exec"
)

func setProcessGroup(*exec.Cmd) {}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// lockFile does not lock: the cache is not guarded on this platform.
func lockFile(*os.File) error { return nil }
