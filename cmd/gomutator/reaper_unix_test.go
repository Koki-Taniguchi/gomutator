//go:build unix

package main

import (
	"errors"
	"os/exec"
	"syscall"
	"testing"
)

func TestWaitAndReap(t *testing.T) {
	// Start an unrelated child (simulating an adopted orphan) that exits fast,
	// alongside the main target child that exits with code 2.
	orphan := exec.Command("sh", "-c", "exit 0")
	if err := orphan.Start(); err != nil {
		t.Fatal(err)
	}
	orphanPID := orphan.Process.Pid
	defer func() { _ = orphan.Process.Release() }()

	target := exec.Command("sh", "-c", "sleep 0.05; exit 2")
	if err := target.Start(); err != nil {
		t.Fatal(err)
	}
	targetPID := target.Process.Pid
	defer func() { _ = target.Process.Release() }()

	if code := waitAndReap(targetPID); code != 2 {
		t.Fatalf("waitAndReap(%d) = %d, want 2", targetPID, code)
	}
	// Both orphan and target must already be reaped (Wait4 returns ECHILD).
	var ws syscall.WaitStatus
	if pid, err := syscall.Wait4(orphanPID, &ws, syscall.WNOHANG, nil); !errors.Is(err, syscall.ECHILD) {
		t.Errorf("orphan pid %d not reaped: wait4 returned pid=%d err=%v", orphanPID, pid, err)
	}
}
