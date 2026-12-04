//go:build linux || darwin

package host

import (
	"io"
	"os"
	"os/exec"
	"syscall"
	"testing"
)

// TestHasChildren: the system tells whether a process this one started is
// still its child, one that runs or one that ended and was not waited for,
// which no usage has (Codex review 24, 1: a process read to its end and
// released was in no record, and the verdict that hung on what it read was
// reused); and telling takes nothing away: a later wait gets the status.
// In a process of its own, which has no other child.
func TestHasChildren(t *testing.T) {
	const mode = "GOMUTATOR_TEST_HASCHILDREN"
	switch os.Getenv(mode) {
	case "":
		cmd := exec.Command(os.Args[0], "-test.run=^TestHasChildren$")
		cmd.Env = append(os.Environ(), mode+"=check")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	case "wait": // runs until its input ends
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	self := func(mode string) *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHasChildren$")
		cmd.Env = append(os.Environ(), mode)
		return cmd
	}
	if realHasChildren() {
		t.Fatal("a child before any process was started")
	}
	// One that ended and was waited for (on Linux, the first start has os
	// start and wait for a process of its own).
	if err := exec.Command(os.Args[0], "-test.run=^$").Run(); err != nil {
		t.Fatal(err)
	}
	if realHasChildren() {
		t.Error("a child after the only process was waited for")
	}
	used := realChildUsage()
	if used == (usage{}) {
		t.Error("no usage after a process was waited for")
	}
	// One that ended, read to its end and released: never waited for.
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Dir, cmd.SysProcAttr = t.TempDir(), &syscall.SysProcAttr{}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	if _, err := io.ReadAll(out); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Process.Release(); err != nil {
		t.Fatal(err)
	}
	for range 2 { // looking takes nothing away
		if !realHasChildren() {
			t.Error("no child with a process not waited for")
		}
	}
	if realChildUsage() != used {
		t.Error("the usage has a process that was not waited for")
	}
	var status syscall.WaitStatus
	if got, err := syscall.Wait4(pid, &status, 0, nil); err != nil || got != pid || !status.Exited() || status.ExitStatus() != 0 {
		t.Errorf("waiting for the process after the look: %d, %v, status %#x", got, err, status)
	}
	if realHasChildren() {
		t.Error("a child after the process was waited for")
	}
	// One that still runs.
	running := self(mode + "=wait")
	in, err := running.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	if !realHasChildren() {
		t.Error("no child with a process that runs")
	}
	if err := in.Close(); err != nil {
		t.Fatal(err)
	}
	if err := running.Wait(); err != nil {
		t.Fatal(err)
	}
	if realHasChildren() {
		t.Error("a child after the last process was waited for")
	}
}
