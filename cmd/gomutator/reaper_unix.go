//go:build unix

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
)

// runAsReaperChild runs the same binary as a child process while reaping any
// adopted orphaned grandchildren via a single Wait4(-1) loop (never calling
// cmd.Wait, which would race with Wait4(-1)), forwarding termination signals,
// and returning the child's exit code (Codex review 25, 10).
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
	childPID := cmd.Process.Pid
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	sigDone := make(chan struct{})
	go func() {
		defer close(sigDone)
		for {
			select {
			case sig := <-sigCh:
				_ = cmd.Process.Signal(sig)
			case <-done:
				return
			}
		}
	}()
	code := waitAndReap(childPID)
	close(done)
	<-sigDone
	signal.Stop(sigCh)
	_ = cmd.Process.Release()
	return code
}

// waitAndReap reaps all child processes (including adopted orphans) with
// Wait4(-1) until childPID exits, drains any remaining zombies with WNOHANG,
// and returns childPID's exit code.
func waitAndReap(childPID int) int {
	code := exitError
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, 0, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			if !errors.Is(err, syscall.ECHILD) {
				fmt.Fprintf(os.Stderr, "gomutator: wait4 failed: %v\n", err)
			}
			break
		}
		if pid == childPID {
			code = waitStatusExitCode(ws)
			// Drain any already-exited adopted orphans before exiting.
			for {
				var drain syscall.WaitStatus
				p, derr := syscall.Wait4(-1, &drain, syscall.WNOHANG, nil)
				if errors.Is(derr, syscall.EINTR) {
					continue
				}
				if p <= 0 || derr != nil {
					break
				}
			}
			break
		}
	}
	return code
}

func waitStatusExitCode(ws syscall.WaitStatus) int {
	if ws.Exited() {
		return ws.ExitStatus()
	}
	if ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return exitError
}
