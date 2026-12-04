package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
)

const reaperChildEnv = "GOMUTATOR_REAPER_CHILD"

// needReaperChild reports whether the engine must re-exec itself as a child so
// orphaned grandchildren are not re-parented to the engine PID (which would
// make their ppid equal GOMUTATOR_ENGINE and mistake them for workers).
func needReaperChild(pid int, subreaper bool, alreadyChild bool) bool {
	return !alreadyChild && (pid == 1 || subreaper)
}

// runAsReaperChild runs the same binary as a child process, forwarding stdio
// and termination signals and returning the child's exit code.
func runAsReaperChild(args []string) int {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "gomutator: cannot locate executable for child re-exec: %v\n", err)
		return exitError
	}
	cmd := exec.Command(exe, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = append(os.Environ(), reaperChildEnv+"=1")
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "gomutator: cannot start child process: %v\n", err)
		return exitError
	}
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case sig := <-sigCh:
				_ = cmd.Process.Signal(sig)
			case <-done:
				return
			}
		}
	}()
	err = cmd.Wait()
	close(done)
	signal.Stop(sigCh)
	if err == nil {
		return exitOK
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	fmt.Fprintf(os.Stderr, "gomutator: child process failed: %v\n", err)
	return exitError
}
