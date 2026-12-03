package engine

import (
	"context"
	"errors"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

type procResult struct {
	exit     int
	err      error
	timedOut bool
	failed   []string // top-level tests that failed, in order
	elapsed  time.Duration
	buf      []byte
}

func (r *procResult) tail() string {
	b := r.buf
	if len(b) > 8000 {
		b = b[len(b)-8000:]
	}
	return string(b)
}

// selectedOnly keeps of r's results those of the tests selected (names, and
// their subtests): a test that prints the output of a test binary it runs
// shows that binary's results, under names that are not this one's tests or
// that name one of them that did not fail, and TestMain's code can run tests
// of its own (testing.RunTests), which the runtime notes too.
func (r *procResult) selectedOnly(names []string) {
	other := func(name string) bool {
		top, _, _ := strings.Cut(name, "/")
		return !slices.Contains(names, top)
	}
	r.failed = slices.DeleteFunc(r.failed, other)
}

// fromRecords takes the failed tests of r from what the runtime noted as
// they happened (FailMark: the tests that failed, as testing knows it, and
// their subtests, which count by their test), not from the output. The
// examples, which testing decides once they return, from what they printed,
// no record names: where no test failed, the examples the output names stand
// in, which exampleKiller checks.
func (r *procResult) fromRecords(fails []string) {
	examples := slices.DeleteFunc(r.failed, func(name string) bool { return !strings.HasPrefix(name, "Example") })
	r.failed = nil
	for _, name := range fails {
		if !strings.Contains(name, "/") {
			r.failed = append(r.failed, name)
		}
	}
	if len(r.failed) == 0 {
		r.failed = examples
	}
}

var resultLine = regexp.MustCompile(`--- FAIL: (\S+) \([0-9.]+s\)`)

// lineWriter scans test output for the top-level tests that failed and
// keeps its tail. testing's line can follow what a test printed with no
// line break; what a test prints can look like one, so the names count only
// as selectedOnly and the runtime's records allow.
type lineWriter struct {
	partial []byte
	res     *procResult
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.res.buf = append(w.res.buf, p...)
	if len(w.res.buf) > 64000 {
		w.res.buf = append([]byte(nil), w.res.buf[len(w.res.buf)-32000:]...)
	}
	for _, c := range p {
		if c == '\n' {
			w.line(string(w.partial))
			w.partial = w.partial[:0]
			continue
		}
		w.partial = append(w.partial, c)
	}
	return len(p), nil
}

func (w *lineWriter) line(s string) {
	if m := resultLine.FindStringSubmatch(s); m != nil && !strings.Contains(m[1], "/") {
		w.res.failed = append(w.res.failed, m[1])
	}
}

// waitDelay is how long the output pipes of an exited test binary are waited
// for; a variable for the tests.
var waitDelay = 2 * time.Second

// runProcess runs a test binary. A timeout of 0 means none. On timeout the
// whole process group is killed, so that processes the tests started go too.
func runProcess(ctx context.Context, bin string, args []string, dir string, env []string, timeout time.Duration) *procResult {
	res := &procResult{}
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Env = withPWD(env, dir)
	w := &lineWriter{res: res}
	cmd.Stdout = w
	cmd.Stderr = w
	setProcessGroup(cmd)
	// A process the tests started in another process group can keep the
	// output pipes open after the binary is gone; do not wait for it.
	cmd.WaitDelay = waitDelay
	start := time.Now()
	if err := cmd.Start(); err != nil {
		res.err = err
		res.exit = -1
		return res
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var timer <-chan time.Time
	if timeout > 0 {
		t := time.NewTimer(timeout)
		defer t.Stop()
		timer = t.C
	}
	var err error
	select {
	case err = <-done:
	case <-timer:
		killProcessGroup(cmd)
		err = <-done
		res.timedOut = true
	case <-ctx.Done():
		killProcessGroup(cmd)
		err = <-done
		res.err = ctx.Err()
	}
	res.elapsed = time.Since(start)
	if len(w.partial) > 0 {
		w.line(string(w.partial))
	}
	var ee *exec.ExitError
	switch {
	case err == nil, errors.Is(err, exec.ErrWaitDelay): // exited with 0, pipes held open
	case errors.As(err, &ee):
		res.exit = ee.ExitCode()
	default:
		res.exit = -1
		if res.err == nil {
			res.err = err
		}
	}
	return res
}
