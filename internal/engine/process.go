package engine

import (
	"context"
	"errors"
	"maps"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type procResult struct {
	exit      int
	err       error
	timedOut  bool
	failed    []string // top-level tests that failed, in order
	durations map[string]float64
	subDurs   map[string]float64 // subtest durations, by full name
	elapsed   time.Duration
	buf       []byte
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
	maps.DeleteFunc(r.durations, func(name string, _ float64) bool { return other(name) })
	maps.DeleteFunc(r.subDurs, func(name string, _ float64) bool { return other(name) })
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

var resultLine = regexp.MustCompile(`^\s*--- (PASS|FAIL|SKIP): (\S+) \(([0-9.]+)s\)`)

// lineWriter scans test output for top-level results and keeps its tail.
// With -test.v=test2json (json), testing marks its own lines (\x16), and a
// line without the mark is what a test printed (another binary's results).
// As test2json reads it, a mark that does not begin a line begins one (a
// test printed what does not end with a line break), unless escaped (\x1b,
// which testing puts before a mark in what a test logs).
type lineWriter struct {
	partial []byte
	res     *procResult
	json    bool
	escaped bool // the next byte is escaped (json)
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.res.buf = append(w.res.buf, p...)
	if len(w.res.buf) > 64000 {
		w.res.buf = append([]byte(nil), w.res.buf[len(w.res.buf)-32000:]...)
	}
	for _, c := range p {
		switch {
		case c == '\n': // escaped too (test2json's indexEOL)
			w.line(string(w.partial))
			w.partial = w.partial[:0]
			continue
		case !w.json:
		case w.escaped:
			w.escaped = false
		case c == '\x1b':
			w.escaped = true
		case c == '\x16' && len(w.partial) > 0:
			w.line(string(w.partial))
			w.partial = w.partial[:0]
		}
		w.partial = append(w.partial, c)
	}
	return len(p), nil
}

func (w *lineWriter) line(s string) {
	s, marked := strings.CutPrefix(s, "\x16")
	if w.json && !marked {
		return
	}
	m := resultLine.FindStringSubmatch(s)
	if m == nil {
		return
	}
	d, _ := strconv.ParseFloat(m[3], 64)
	if strings.Contains(m[2], "/") {
		w.res.subDurs[m[2]] = d
		return
	}
	w.res.durations[m[2]] = d
	if m[1] == "FAIL" {
		w.res.failed = append(w.res.failed, m[2])
	}
}

// waitDelay is how long the output pipes of an exited test binary are waited
// for; a variable for the tests.
var waitDelay = 2 * time.Second

// runProcess runs a test binary. A timeout of 0 means none. On timeout the
// whole process group is killed, so that processes the tests started go too.
func runProcess(ctx context.Context, bin string, args []string, dir string, env []string, timeout time.Duration) *procResult {
	res := &procResult{durations: map[string]float64{}, subDurs: map[string]float64{}}
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Env = withPWD(env, dir)
	w := &lineWriter{res: res, json: slices.Contains(args, "-test.v=test2json")}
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
