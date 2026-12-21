package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// shellBinary writes an executable shell script and returns its path.
func shellBinary(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("runs shell scripts as test binaries")
	}
	bin := filepath.Join(t.TempDir(), "p.test")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// Observe what the go command receives without building a test binary.
// Only go test -c needs to override the caller's choice of build output.
func TestExecGoBuildEnv(t *testing.T) {
	bin := shellBinary(t, `printf '%s\n%s' "$GODEBUG" "$OTHER"`)
	dir := filepath.Dir(bin)
	if err := os.Rename(bin, filepath.Join(dir, "go")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	const debug = "panicnil=1,gotestjsonbuildtext=1"
	e := &engine{root: dir, env: []string{"GODEBUG=" + debug, "OTHER=" + debug}}
	check := func(want string, args ...string) {
		t.Helper()
		out, stderr, err := e.execGo(t.Context(), args...)
		if err != nil || string(out) != want+"\n"+debug {
			t.Errorf("go %v: environment %q, want %q, %q (err %v, stderr %s)", args, out, want, debug, err, stderr)
		}
	}
	check(debug+",gotestjsonbuildtext=0", "test", "-c", "-json")
	check(debug, "test", "-json")
	check(debug, "tool", "compile", "-c", "1")
	check(debug)
	e.env[0] = "GODEBUG=panicnil=1"
	check("panicnil=1", "test", "-c", "-json")
}

// TestRunProcess: what runProcess makes of a test binary's run: its exit
// code, the results in its output (on stdout and stderr), its directory and
// environment.
func TestRunProcess(t *testing.T) {
	dir := t.TempDir()
	bin := shellBinary(t, `echo "args $*"
echo "dir $(pwd -P) $PWD"
echo "env $X"
echo "--- PASS: TestA (0.50s)"
echo "    --- FAIL: TestB/sub (0.25s)" >&2
echo "--- FAIL: TestB (1.00s)"
echo "--- SKIP: TestC (0.00s)"
printf -- "--- FAIL: TestLast (2.00s)"
exit 3
`)
	r := runProcess(context.Background(), bin, []string{"-a", "-b"}, dir, []string{"X=1"}, 0)
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := string(r.buf)
	for _, want := range []string{"args -a -b\n", "dir " + real + " " + dir + "\n", "env 1\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	got := fmt.Sprintf("%d %v %v %v", r.exit, r.err, r.timedOut, r.failed)
	if want := "3 <nil> false [TestB TestLast]"; got != want {
		t.Errorf("result %s, want %s", got, want)
	}
	if r.elapsed <= 0 {
		t.Errorf("elapsed %s", r.elapsed)
	}
}

// TestRunProcessTimeout: a binary that runs past its time limit is killed.
func TestRunProcessTimeout(t *testing.T) {
	bin := shellBinary(t, "sleep 30\n")
	r := runProcess(context.Background(), bin, nil, t.TempDir(), nil, 100*time.Millisecond)
	if !r.timedOut || r.err != nil || r.exit == 0 || r.elapsed > 10*time.Second {
		t.Errorf("timed out %v, err %v, exit %d, took %s", r.timedOut, r.err, r.exit, r.elapsed)
	}
}

// TestRunProcessCanceled: an interruption kills the binary and what it
// started in its process group, and says so.
func TestRunProcessCanceled(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	bin := shellBinary(t, fmt.Sprintf("sleep 30 &\necho $! > %s.tmp\nmv %s.tmp %s\nwait\n", pidFile, pidFile, pidFile))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for {
			if _, err := os.Stat(pidFile); err == nil {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	r := runProcess(ctx, bin, nil, t.TempDir(), nil, 0)
	if r.timedOut || r.err != context.Canceled || r.exit == 0 {
		t.Errorf("timed out %v, err %v, exit %d", r.timedOut, r.err, r.exit)
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); p.Signal(syscall.Signal(0)) == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			_ = p.Kill()
			t.Fatal("the process the binary started is alive")
		}
	}
}

// TestTail: the end of a run's output, at most 8000 bytes.
func TestTail(t *testing.T) {
	r := &procResult{buf: []byte(strings.Repeat("a", 9000) + "end")}
	if got := r.tail(); len(got) != 8000 || !strings.HasSuffix(got, "end") {
		t.Errorf("tail of %d bytes", len(got))
	}
	if got := (&procResult{buf: []byte("short")}).tail(); got != "short" {
		t.Errorf("tail %q", got)
	}
}
