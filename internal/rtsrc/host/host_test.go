package host

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"weak"

	rt "github.com/Koki-Taniguchi/gomutator/internal/rtsrc"
)

type fakeT struct {
	name     string
	cleanups []func()
}

func (t *fakeT) Name() string     { return t.name }
func (t *fakeT) Cleanup(f func()) { t.cleanups = append(t.cleanups, f) }
func (t *fakeT) finish() {
	for _, v := range slices.Backward(t.cleanups) {
		v()
	}
}
func newT(name string) *fakeT { return &fakeT{name: name} }

func credited(local int) []string {
	mu.Lock()
	defer mu.Unlock()
	var names []string
	for _, name := range order {
		for _, e := range recs[name] {
			if e.kind == 'H' && int(e.local) == local {
				names = append(names, name)
				break
			}
		}
	}
	return names
}

// fakeUsage is what the host is told the processes this one started used,
// and fakeChildren whether one of them is still its child: the tests' own,
// as the processes the tests of this package start (and the ones of the
// tests that ran before) must not count.
var (
	fakeUsage       usage
	fakeChildren    bool
	realChildUsage  = childUsage
	realHasChildren = hasChildren
)

// forget empties the host's state.
func forget() {
	mu.Lock()
	order, recs = nil, map[string][]entry{}
	states, running, leakers, example, runs, credit = map[any]*tstate{}, map[string]int{}, map[string]int{}, "", 0, nil
	durs, clocks, fails = map[string]time.Duration{}, map[string]*clock{}, nil
	fakeUsage, fakeChildren = usage{}, false
	childUsage, hasChildren = func() usage { return fakeUsage }, func() bool { return fakeChildren }
	mu.Unlock()
	watching.Clear()
	panicked.Clear()
	dying.Clear()
	watchingCount.Store(0)
	testLog, testImportPath, testLogPath, mainG = nil, "", "", 0
	seenTestRoot.Store(0)
	seenFuzzRoot.Store(0)
	postBuf.b, postActive = nil, false
	postLogFailed.Store(false)
	replaced = false
	flushed, flushErr = false, nil
	exit = os.Exit
}

// startArgs sets the runtime and the host up anew, as in a process started
// with the arguments args and the environment env.
func startArgs(t *testing.T, args []string, env ...string) {
	t.Helper()
	rt.Reset(env, args)
	forget()
	if p := rt.Live(); p != "" {
		_ = os.Remove(p) // as the engine does before it starts a process
	}
	install()
	t.Cleanup(func() { rt.Reset(nil, nil); forget() })
}

// again sets the runtime and the host up anew as in a program that takes
// the place of the one started last (syscall.Exec): the same process, its
// files left as they are.
func again(t *testing.T, env ...string) {
	t.Helper()
	rt.Reset(env, []string{"p.test"})
	forget()
	install()
	t.Cleanup(func() { rt.Reset(nil, nil); forget() })
}

func start(t *testing.T, env ...string) {
	t.Helper()
	startArgs(t, []string{"p.test"}, env...)
}

// dry starts a dry run whose records go to out, and returns a file of it.
func dry(t *testing.T, out string) *rt.File {
	t.Helper()
	t.Setenv("GOMUTATOR_OUT", out)
	start(t, "GOMUTATOR_MODE=dry", "GOMUTATOR_OUT="+out)
	exit = func(int) {}
	return &rt.File{Key: "p/p.go", Mutants: 10, Scopes: 1}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Error(err)
	}
	return string(b)
}

// notEngine is the value of GOMUTATOR_ENGINE that makes this process one the
// tests started: a process that is not its parent.
var notEngine = "GOMUTATOR_ENGINE=" + strconv.Itoa(os.Getppid()+1)

// TestInstall: the host gives the runtime the system calls, and takes what
// the dry run recorded before it (the packages initialized first), credited
// to all the tests. The test log's path is GOMUTATOR_TESTLOG, or the flag's
// in the arguments the process started with. The environment stays as the
// tests' processes are to inherit it: they are known by their parent, which
// is not the engine (TestDryChild), and no variable is taken from them.
func TestInstall(t *testing.T) {
	t.Setenv("GOMUTATOR_TESTLOG", "/log")
	t.Setenv("GOMUTATOR_HITLIMIT", "5")
	before := os.Environ()
	rt.Reset([]string{"GOMUTATOR_MODE=dry", "GOMUTATOR_TESTLOG=/log", "GOMUTATOR_ENGINE=" + strconv.Itoa(os.Getppid())}, []string{"p.test", "-test.testlogfile=/args"})
	f := &rt.File{Key: "p/p.go", Mutants: 10, Scopes: 1}
	f.V(4, 2)
	forget()
	install()
	t.Cleanup(func() { rt.Reset(nil, nil); forget() })
	if after := os.Environ(); !slices.Equal(after, before) {
		t.Errorf("environment %q, was %q", after, before)
	}
	if rt.DryChild() {
		t.Error("the process the engine started counts as one the tests started")
	}
	if got := fmt.Sprint(recs[""]); got != "[{72 0 4 2}]" || !slices.Equal(order, []string{""}) || testLogPath != "/log" {
		t.Errorf("records %s, order %q, test log %q", got, order, testLogPath)
	}
	if rt.SetHost(&rt.Host{}) {
		t.Error("a second host")
	}

	for args, want := range map[string]string{
		"-test.testlogfile=/a":                              "/a",
		"--test.testlogfile /b":                             "/b",
		"-test.v -test.testlogfile /c -test.testlogfile=/d": "/d",
		"-test.run=X -- -test.testlogfile=/e":               "",
		"-test.testlogfile":                                 "",
		"x-test.testlogfile=/f":                             "",
	} {
		startArgs(t, append([]string{"p.test"}, strings.Fields(args)...))
		if testLogPath != want {
			t.Errorf("%s: test log %q, want %q", args, testLogPath, want)
		}
	}
}

func TestAttribution(t *testing.T) {
	f := dry(t, "")
	f.V(0, 1) // before any test: static
	a := newT("TestA")
	Enter(a)
	Pause(a) // t.Parallel(): A waits
	b := newT("TestB")
	Enter(b)
	sub := newT("TestB/sub")
	Enter(sub)
	f.V(1, 1) // only B runs
	sub.finish()
	Enter(a) // A resumes while B still runs
	f.V(2, 1)
	b.finish()
	f.V(3, 1) // only A
	a.finish()

	for local, want := range map[int]string{0: "", 1: "TestB", 2: "TestA,TestB", 3: "TestA"} {
		if got := strings.Join(credited(local), ","); got != want {
			t.Errorf("hit %d credited to %q, want %q", local, got, want)
		}
	}
	if len(running) != 0 {
		t.Errorf("tests that run no more: %v", running)
	}
	// The processes a test starts credit their records to it.
	if got := os.Getenv("GOMUTATOR_CREDIT"); got != "" {
		t.Errorf("GOMUTATOR_CREDIT=%q with no test running", got)
	}
	Enter(a)
	Enter(sub)
	if got := os.Getenv("GOMUTATOR_CREDIT"); got != "TestA"+rt.CreditSep+"TestB" {
		t.Errorf("GOMUTATOR_CREDIT=%q", got)
	}
}

// TestSubtestAttribution: a hit in a subtest, at any depth, is its
// top-level test's, as is one while a subtest waits in t.Parallel.
func TestSubtestAttribution(t *testing.T) {
	f := dry(t, "")
	top := newT("TestT")
	Enter(top)
	f.V(0, 1) // the test's own code
	one := newT("TestT/one")
	Enter(one)
	deep := newT("TestT/one/deep")
	Enter(deep)
	f.V(1, 1)
	deep.finish()
	one.finish()
	two := newT("TestT/two")
	Enter(two)
	Pause(two) // t.Parallel(): waits for the parent
	f.V(2, 1)
	Enter(two)
	f.V(3, 1)
	two.finish()
	top.finish()

	for local := range 4 {
		if got := strings.Join(credited(local), ","); got != "TestT" {
			t.Errorf("hit %d credited to %q, want TestT", local, got)
		}
	}
}

func TestLeakedGoroutine(t *testing.T) {
	f := dry(t, "")
	base := runtime.NumGoroutine()
	c := newT("TestC")
	Enter(c)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { <-stop; f.V(5, 1); close(done) }()
	c.finish() // C leaves a goroutine behind
	d := newT("TestD")
	Enter(d)
	close(stop)
	<-done // C's goroutine hits while D runs
	d.finish()
	if got := strings.Join(credited(5), ","); got != "TestC,TestD" {
		t.Errorf("hit of a leaked goroutine credited to %q, want both tests", got)
	}
	for deadline := time.Now().Add(5 * time.Second); runtime.NumGoroutine() > base && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond) // let the goroutine exit
	}
	e := newT("TestE")
	Enter(e)
	f.V(6, 1)
	e.finish()
	if got := strings.Join(credited(6), ","); got != "TestE" {
		t.Errorf("after the goroutine ended, hit credited to %q", got)
	}
}

// TestSubtestLeakedGoroutine: a goroutine a subtest left behind is its
// top-level test's, once that has ended too.
func TestSubtestLeakedGoroutine(t *testing.T) {
	f := dry(t, "")
	top := newT("TestT")
	Enter(top)
	one := newT("TestT/one")
	Enter(one)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { <-stop; f.V(0, 1); close(done) }()
	one.finish() // one leaves a goroutine behind
	top.finish()
	u := newT("TestU")
	Enter(u)
	close(stop)
	<-done
	u.finish()
	if got := strings.Join(credited(0), ","); got != "TestT,TestU" {
		t.Errorf("hit of a subtest's leaked goroutine credited to %q", got)
	}
}

// TestFlush: the records hold the files whose code ran, each test's hits,
// infections and scopes, once, and how many times the sites were reached.
func TestFlush(t *testing.T) {
	f := dry(t, "")
	g := &rt.File{Key: "p/q.go", Mutants: 1, Scopes: 1}
	g.V(0, 1)
	a := newT("TestA")
	Enter(a)
	f.V(4, 2)
	f.V(4, 2)
	f.I(5)
	f.I(5)
	f.S(0)
	f.S(0)
	a.finish()
	Enter(newT("TestB/sub"))
	f.V(4, 2)
	if err := flush(filepath.Join(t.TempDir(), "missing", "out.txt"), false); err == nil {
		t.Fatal("flush into a missing directory succeeded")
	}
	out := filepath.Join(t.TempDir(), "out.txt")
	if err := flush(out, true); err != nil {
		t.Fatal(err)
	}
	// A subtest's hits are its test's. How long TestA ran is there once it
	// ended (TestDurations).
	got := regexp.MustCompile(`(?m)^D \d+ `).ReplaceAllString(read(t, out), "D ")
	if want := "F 0 p/q.go\nF 1 p/p.go\nT \nH 0 0 1\nT TestA\nH 1 4 2\nI 1 5 1\nS 1 0 1\nT TestB\nH 1 4 2\nC 0 0 1\nC 1 4 3\nD TestA\nP\nE\n"; got != want {
		t.Errorf("records:\n%s\nwant:\n%s", got, want)
	}
}

// TestDryChild: a process the tests of the dry run started writes its
// records as they come to a file of its own, credited to the tests that ran
// in its parent: its own tests do not count, and it writes no records at
// its end.
func TestDryChild(t *testing.T) {
	out := filepath.Join(t.TempDir(), "dry.txt")
	t.Setenv("GOMUTATOR_OUT", out)
	start(t, "GOMUTATOR_MODE=dry", "GOMUTATOR_OUT="+out, notEngine, "GOMUTATOR_CREDIT=TestA"+rt.CreditSep+"TestB")
	f := &rt.File{Key: "p/p.go", Mutants: 2, Scopes: 1}
	f.V(1, 1)
	Enter(newT("TestC")) // the parent's tests are what counts
	EnterName("ExampleC")
	f.I(1)
	f.S(0)
	Ran(0)
	Flush(true)
	if code := Exiting(0); code != 0 {
		t.Errorf("Exiting(0) = %d", code)
	}
	if got, want := read(t, out+".child."+strconv.Itoa(os.Getpid())), "T TestA\nT TestB\nF 0 p/p.go\nH 0 1 1\nI 0 1 1\nS 0 0 1\n"; got != want {
		t.Errorf("records of the process:\n%s\nwant:\n%s", got, want)
	}
	if _, err := os.Stat(out); err == nil || len(running) != 0 {
		t.Errorf("the process wrote the records of a test binary (%v), running %v", err, running)
	}
}

// TestHitLimit: past the limit, the active mutant ends the binary with
// HitLimitExit.
func TestHitLimit(t *testing.T) {
	start(t, "GOMUTATOR_ACTIVE=p/p.go#0", "GOMUTATOR_HITLIMIT=3")
	var codes []int
	exit = func(c int) { codes = append(codes, c) }
	f := &rt.File{Key: "p/p.go", Mutants: 1}
	for range 3 {
		f.V(0, 1)
	}
	if codes != nil {
		t.Fatalf("exit %v within the limit", codes)
	}
	f.V(0, 1)
	if !slices.Equal(codes, []int{rt.HitLimitExit}) {
		t.Errorf("exit %v past the limit", codes)
	}
}

// TestInfectionsAndScopes: a test's infections and scope entries are
// recorded once.
func TestInfectionsAndScopes(t *testing.T) {
	f := dry(t, "")
	a := newT("TestA")
	Enter(a)
	f.I(2)
	f.I(2)
	f.S(0)
	f.S(0)
	a.finish()
	mu.Lock()
	got := fmt.Sprint(recs["TestA"])
	mu.Unlock()
	if got != "[{73 0 2 1} {83 0 0 1}]" {
		t.Errorf("records %s", got)
	}
}

// TestExamples: examples, which have no *testing.T, are credited one at a
// time.
func TestExamples(t *testing.T) {
	f := dry(t, "")
	EnterName("ExampleA")
	f.V(1, 1)
	EnterName("ExampleB")
	f.V(2, 1)
	for local, want := range map[int]string{1: "ExampleA", 2: "ExampleB"} {
		if got := strings.Join(credited(local), ","); got != want {
			t.Errorf("hit %d credited to %q, want %q", local, got, want)
		}
	}
	start(t)
	EnterName("ExampleC")
	if running["ExampleC"] != 0 {
		t.Error("an example entered outside the dry run")
	}
}

// TestExitingAndFlush: in the dry run, Ran writes the records so far marked
// provisional, Exiting and Flush write the final records once, and Exiting
// returns the code to exit with; a run whose records cannot be written
// fails. Outside the dry run, Exiting only returns its code.
func TestExitingAndFlush(t *testing.T) {
	var codes []int
	begin := func(out string) {
		t.Helper()
		dry(t, out)
		exit = func(c int) { codes = append(codes, c) }
	}
	out := filepath.Join(t.TempDir(), "dry.txt")
	begin(out)
	if code := Ran(5); code != 5 {
		t.Errorf("Ran returned %d", code)
	}
	if got := read(t, out); !strings.HasSuffix(got, "\nP\nE\n") {
		t.Errorf("provisional records %q", got)
	}
	codes = append(codes, Exiting(3))
	if got := read(t, out); !strings.HasSuffix(got, "E\n") || strings.Contains(got, "\nP\n") {
		t.Errorf("records %q", got)
	}
	if err := os.Remove(out); err != nil {
		t.Fatal(err)
	}
	Ran(0)
	Flush(true)
	codes = append(codes, Exiting(0))
	if _, err := os.Stat(out); err == nil {
		t.Error("records written twice")
	}

	begin("")
	Flush(true)
	codes = append(codes, Exiting(0))
	begin("")
	codes = append(codes, Exiting(2))
	start(t)
	exit = func(c int) { codes = append(codes, c) }
	Flush(true)
	codes = append(codes, Exiting(0), Exiting(4))
	if fmt.Sprint(codes) != "[3 0 1 1 2 0 4]" {
		t.Errorf("exit codes %v", codes)
	}
}

// TestExitingInATest: os.Exit(0) inside a test is a panic under
// -test.paniconexit0, which the test can recover from and go on: the
// records it writes are provisional, and the final ones come later. A code
// other than 0 ends the process there: its records are final.
func TestExitingInATest(t *testing.T) {
	out := filepath.Join(t.TempDir(), "dry.txt")
	dry(t, out)
	mu.Lock()
	running["TestA"] = 1
	mu.Unlock()
	if code := Exiting(0); code != 0 {
		t.Errorf("Exiting(0) in a test returned %d", code)
	}
	if got := read(t, out); !strings.HasSuffix(got, "\nP\nE\n") {
		t.Errorf("records of an exit 0 in a test %q", got)
	}
	if code := Exiting(1); code != 1 {
		t.Errorf("Exiting(1) in a test returned %d", code)
	}
	if got := read(t, out); strings.Contains(got, "\nP\n") {
		t.Errorf("records of an exit 1 in a test %q", got)
	}
}

// TestExitingAfterAnExample: nothing ends the last example but m.Run()
// returning (Ran): the os.Exit of TestMain after it writes the final
// records, and the code after m.Run() is credited to all the tests.
func TestExitingAfterAnExample(t *testing.T) {
	out := filepath.Join(t.TempDir(), "dry.txt")
	f := dry(t, out)
	EnterName("ExampleA")
	Ran(0)
	f.V(3, 1)
	if got := credited(3); len(got) != 1 || got[0] != "" {
		t.Errorf("a hit after m.Run() credited to %q", got)
	}
	if code := Exiting(0); code != 0 {
		t.Errorf("Exiting(0) after an example returned %d", code)
	}
	if got := read(t, out); strings.Contains(got, "\nP\n") {
		t.Errorf("records of an exit 0 after an example %q", got)
	}
	// Exiting alone does not: an example can recover the panic of an
	// os.Exit(0) in it, and go on. Where m.Run() is called outside the test
	// files (no Ran), the records stay provisional (Partial).
	dry(t, out)
	EnterName("ExampleB")
	Exiting(0)
	if got := read(t, out); !strings.Contains(got, "\nP\n") {
		t.Errorf("records of an os.Exit(0) in an example %q", got)
	}
	// Nor does a TestMain that returns: Flush.
	dry(t, out)
	EnterName("ExampleC")
	Flush(true)
	if got := read(t, out); !strings.Contains(got, "\nP\n") {
		t.Errorf("records of a TestMain that returns in an example %q", got)
	}
}

var nilNameCalled bool

type nilNameT struct{}

func (*nilNameT) Name() string {
	nilNameCalled = true
	return "TestNil"
}

type panicNameT struct{}

func (panicNameT) Name() string { panic("boom") }

// TestEnterNil: a helper the tests call with a nil *testing.T enters
// nothing, without invoking Name on a nil pointer (which would cause a
// hardware access violation on Windows instead of returning cleanly).
func TestEnterNil(t *testing.T) {
	dry(t, "")
	var none *fakeT
	Enter(none)
	Enter(nil)
	if len(running) != 0 {
		t.Errorf("running %v", running)
	}
	nilNameCalled = false
	var trap *nilNameT
	if name, ok := testName(trap); ok || name != "" || nilNameCalled {
		t.Errorf("testName(nil *nilNameT) = (%q, %v), called=%v", name, ok, nilNameCalled)
	}
	if name, ok := testName(nil); ok || name != "" {
		t.Errorf("testName(nil) = (%q, %v)", name, ok)
	}
	if name, ok := testName(panicNameT{}); ok || name != "" {
		t.Errorf("testName(panicNameT{}) = (%q, %v)", name, ok)
	}

	start(t, "GOMUTATOR_ENTERED="+filepath.Join(t.TempDir(), "entered"))
	var noneW *watchedT
	Enter(noneW)
	if n := watchingCount.Load(); n != 0 {
		t.Errorf("watchingCount = %d after Enter(nil *watchedT)", n)
	}
	if p := Panicking(noneW); p != nil {
		t.Errorf("Panicking(nil *watchedT) = %v", p)
	}
}

// TestRanAgain: m.Run() called a second time marks the records (R): the
// test log holds what the first call read only.
func TestRanAgain(t *testing.T) {
	out := filepath.Join(t.TempDir(), "dry.txt")
	dry(t, out)
	Ran(0)
	if got := read(t, out); got != "T \nP\nE\n" {
		t.Errorf("one m.Run(): %q", got)
	}
	Ran(0)
	if got := read(t, out); got != "R\nT \nP\nE\n" {
		t.Errorf("m.Run() again: %q", got)
	}
}

// TestEntered: outside the dry run, with GOMUTATOR_ENTERED, the functions a
// process enters are appended to the file as they are; as m.Run() returns,
// its code (RanMark); as the process ends (TestMain's os.Exit, outside a
// test, or its return), how many lines it wrote before (EndMark).
func TestEntered(t *testing.T) {
	path := filepath.Join(t.TempDir(), "entered")
	// The file holds a line already: the count is of what this process
	// wrote.
	if err := os.WriteFile(path, []byte("child 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	start(t, "GOMUTATOR_ENTERED="+path)
	exit = func(int) {}
	f := &rt.File{Key: "p/a b.go", Mutants: 1, Scopes: 3}
	f.S(1)
	f.S(1)
	f.S(2)
	if code := Ran(1); code != 1 {
		t.Errorf("Ran(1) = %d", code)
	}
	if got := read(t, path); got != "child 0\np/a b.go 1\np/a b.go 2\nran 1\n" {
		t.Errorf("entered %q", got)
	}
	Exiting(1)
	if got := read(t, path); !strings.HasSuffix(got, "\nran 1\nend 3\n") {
		t.Errorf("entered at the end %q", got)
	}
	running["TestX"] = 1 // an os.Exit(0) in a test goes on (a panic): no end
	flushed, flushErr = false, nil
	Exiting(0)
	delete(running, "TestX")
	Flush(true) // TestMain returns to main
	if got := read(t, path); !strings.HasSuffix(got, "\nend 3\nend 4\n") {
		t.Errorf("entered at TestMain's return %q", got)
	}
}

// watchedT is a test that keeps what it was told to report, and its cleanups,
// which runCleanups runs, as testing does, the last registered first.
type watchedT struct {
	name     string
	errs     []string
	skipped  bool
	cleanups []func()
}

func (t *watchedT) Name() string  { return t.name }
func (t *watchedT) Failed() bool  { return len(t.errs) > 0 }
func (t *watchedT) Skipped() bool { return t.skipped }
func (t *watchedT) Errorf(format string, args ...any) {
	t.errs = append(t.errs, fmt.Sprintf(format, args...))
}
func (t *watchedT) Cleanup(f func()) { t.cleanups = append(t.cleanups, f) }
func (t *watchedT) runCleanups() {
	for i := len(t.cleanups) - 1; i >= 0; i-- {
		t.cleanups[i]()
	}
	t.cleanups = nil
}

// panics runs a test's function that panics with v, deferring the runtime's
// Recover, as the instrumented test files do, and returns what reached the
// caller (testing's runner).
func panics(ft any, fromRunner bool, v any) (r any) {
	defer func() { r = recover() }()
	defer rt.Recover(ft, fromRunner)
	panic(v)
}

// TestRecover: in a mutant's run, a panic leaving a function testing called
// is noted (PanicMark) and goes on, as go test has it; AbortMark follows if
// a cleanup skipped the test, which ends the panic; FailMark as a test that
// failed ends. Nothing for a function that returns or a runtime.Goexit, for
// a helper's panic (its caller can recover it), in the dry run, in a
// process the tests started, nor for a test whose cleanup watchFailure did
// not register. Without testing's test log (no *testing.M, Main), the
// top-level test's cleanup cannot write it out: no DyingMark.
func TestRecover(t *testing.T) {
	path := filepath.Join(t.TempDir(), "entered")
	start(t, "GOMUTATOR_ENTERED="+path)
	records := func() string {
		got := read(t, path)
		if err := os.Truncate(path, 0); err != nil {
			t.Fatal(err)
		}
		return got
	}
	watched := func(name string) *watchedT {
		ft := &watchedT{name: name}
		Enter(ft)
		return ft
	}

	for _, skip := range []bool{false, true} {
		ft := watched("TestA/sub")
		if got := panics(ft, true, "boom"); got != "boom" {
			t.Errorf("the panic did not go on: %v", got)
		}
		ft.skipped = skip
		ft.runCleanups()
		want := rt.PanicMark + " TestA/sub\n"
		if skip {
			want += rt.AbortMark + " TestA/sub\n"
		}
		if got := records(); got != want || len(ft.errs) != 0 {
			t.Errorf("skipped %v: records %q, want %q; reported %q", skip, got, want, ft.errs)
		}
	}
	dying.Delete("TestA")
	ft := watched("TestB")
	panics(ft, true, nil) // *runtime.PanicNilError
	ft.Errorf("failed")
	ft.runCleanups()
	if got := records(); got != rt.PanicMark+" TestB\n"+rt.FailMark+" TestB\n" {
		t.Errorf("no test log to write out: records %q", got)
	}
	if _, ok := dying.Load("TestB"); !ok {
		t.Error("TestB not dying")
	}
	dying.Delete("TestB")

	ft = watched("TestD")
	func() { defer rt.Recover(ft, true) }()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer rt.Recover(ft, true)
		runtime.Goexit()
	}()
	<-done
	if got := panics(ft, false, "helper"); got != "helper" {
		t.Error("a helper's panic was recovered")
	}
	if got := panics(&watchedT{name: "TestE"}, true, "unwatched"); got != "unwatched" {
		t.Error("the panic of a test not watched was recovered")
	}
	ft.runCleanups()
	if got := records(); got != "" || len(ft.errs) != 0 {
		t.Errorf("no panic, Goexit, a helper's, a test not watched: records %q, reported %q", got, ft.errs)
	}

	for name, env := range map[string][]string{
		"dry run": {"GOMUTATOR_MODE=dry"},
		"a child": {"GOMUTATOR_ENTERED=" + path, notEngine},
	} {
		start(t, env...)
		ft := &watchedT{name: "TestF"}
		Enter(ft)
		if len(ft.cleanups) != 0 && name == "a child" {
			t.Errorf("%s: the test is watched", name)
		}
		watching.Store(ft, true)
		if got := panics(ft, true, "boom"); got != "boom" {
			t.Errorf("%s: the panic did not go on: %v", name, got)
		}
		if _, ok := panicked.Load(ft); ok {
			t.Errorf("%s: the panic was noted", name)
		}
	}
	if got := records(); got != rt.ChildMark+"\n" {
		t.Errorf("records %q", got)
	}
}

// TestWatchFailureForgets: the host does not keep a test once it ended (the
// garbage collector takes it, and what it holds, as without gomutator): a
// test can see that.
func TestWatchFailureForgets(t *testing.T) {
	start(t, "GOMUTATOR_ENTERED="+filepath.Join(t.TempDir(), "entered"))
	var ws []weak.Pointer[testing.T]
	for i := range 8 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			Enter(t)
			if n := watchingCount.Load(); n != 1 {
				t.Errorf("%d tests watched", n)
			}
			ws = append(ws, weak.Make(t))
		})
	}
	for range 4 {
		runtime.GC()
	}
	kept := 0
	for _, w := range ws {
		if w.Value() != nil {
			kept++
		}
	}
	if kept > 0 || watchingCount.Load() != 0 {
		t.Errorf("%d of %d subtests kept after they ended, %d watched", kept, len(ws), watchingCount.Load())
	}
}

func runnerOfHelper() bool { return rt.Runner() }

// TestRunner: Runner tells a test, or a subtest's function, which testing
// called, from a helper the test called: through the runtime, as the
// instrumented test files call it.
func TestRunner(t *testing.T) {
	start(t)
	if !rt.Runner() || runnerOfHelper() {
		t.Errorf("test %v, helper %v", rt.Runner(), runnerOfHelper())
	}
	t.Run("sub", func(t *testing.T) {
		if !rt.Runner() {
			t.Error("subtest: not called by testing")
		}
	})
}

// TestUnseen: a binary whose test files may call m.Run() where Ran does not
// see it (Unseen) has records that never pass for whole, however many
// calls Ran saw: the dry run's say m.Run() ran again (R), a mutant run's
// end with UnseenMark before EndMark.
func TestUnseen(t *testing.T) {
	out := filepath.Join(t.TempDir(), "dry.txt")
	dry(t, out)
	rt.Unseen()
	Ran(0)
	if got := read(t, out); got != "R\nT \nP\nE\n" {
		t.Errorf("dry run: %q", got)
	}

	path := filepath.Join(t.TempDir(), "entered")
	rt.Reset([]string{"GOMUTATOR_ENTERED=" + path}, nil) // no arguments: a process can be started so
	rt.Unseen()                                          // an init of a test file, before the host is there
	forget()
	install()
	t.Cleanup(func() { rt.Reset(nil, nil); forget() })
	Ran(0)
	Exiting(0)
	if got := read(t, path); got != "unseen\nran 0\nend 2\n" {
		t.Errorf("mutant run: %q", got)
	}
}

func driverOfHelper() bool { return rt.Driver() }

// TestDriver: Driver tells TestMain called by the binary's main from one the
// tests' code called (here a test's); Flush then writes nothing.
func TestDriver(t *testing.T) {
	out := filepath.Join(t.TempDir(), "dry.txt")
	dry(t, out)
	if rt.Driver() || driverOfHelper() {
		t.Error("called by a test: driver")
	}
	Flush(false)
	if _, err := os.Stat(out); err == nil || flushed {
		t.Errorf("records written, flushed %v, %v", flushed, err)
	}
}

// TestDurations: the dry run has no -test.v (testing.Verbose() would hold
// there only), so the host times the top-level tests and the examples
// itself, and the records say how long each ran: not while paused in
// t.Parallel, and a subtest in its test's time.
func TestDurations(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	dry(t, out)
	const step = 20 * time.Millisecond
	top := newT("TestT")
	Enter(top)
	time.Sleep(step)
	one := newT("TestT/one")
	Enter(one)
	deep := newT("TestT/one/deep")
	Enter(deep)
	time.Sleep(step)
	deep.finish()
	one.finish()
	par := newT("TestP")
	Enter(par)
	Pause(par) // t.Parallel(): until the others are done
	top.finish()
	time.Sleep(3 * step)
	Enter(par)
	time.Sleep(step)
	par.finish()
	// A test whose subtest runs in parallel waits for it from the return of
	// its function, and testing runs another test first (-test.parallel=1,
	// Codex review 23): that one's time is not the parent's, which has its
	// function's, its subtest's (the deeper one's too) and its cleanups'.
	parent, other := newT("TestParent"), newT("TestOther")
	Enter(parent)
	Pause(parent) // t.Parallel()
	Enter(other)
	Pause(other)
	Enter(parent)
	time.Sleep(step)
	q := newT("TestParent/q")
	Enter(q)
	Pause(q) // t.Parallel(): until TestParent's function returns
	time.Sleep(step)
	Panicking(parent) // its function returns (the deferred Recover)
	Enter(other)
	time.Sleep(3 * step)
	other.finish()
	Enter(q)
	time.Sleep(step)
	below := newT("TestParent/q/deep")
	Enter(below)
	time.Sleep(step)
	below.finish()
	q.finish()
	time.Sleep(step) // TestParent's cleanups
	parent.finish()
	// A subtest whose function is no literal of t.Run says nothing as it
	// returns: it waits from the resumption of its first subtest, not while
	// testing runs another test between two of them.
	g, named := newT("TestG"), newT("TestG/named")
	Enter(g)
	Enter(named)
	Pause(named)
	Panicking(g)
	Enter(named)
	time.Sleep(step)
	l1, l2 := newT("TestG/named/l1"), newT("TestG/named/l2")
	Enter(l1)
	Pause(l1)
	Enter(l2)
	Pause(l2)
	Enter(l1) // TestG/named's function has returned
	time.Sleep(step)
	l1.finish()
	time.Sleep(3 * step) // another test
	Enter(l2)
	time.Sleep(step)
	l2.finish()
	named.finish()
	g.finish()
	EnterName("ExampleA")
	time.Sleep(step)
	EnterName("ExampleB")
	if err := flush(out, false); err != nil {
		t.Fatal(err)
	}
	got := map[string]time.Duration{}
	for _, line := range strings.Split(read(t, out), "\n") {
		if p := strings.Fields(line); len(p) == 3 && p[0] == "D" {
			ns, err := strconv.ParseInt(p[1], 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			got[p[2]] = time.Duration(ns)
		}
	}
	// At least the time slept; at most that and what a busy machine adds,
	// which stays under the pause of TestP.
	want := map[string]time.Duration{"TestT": 2 * step, "TestP": step, "ExampleA": step,
		"TestParent": 5 * step, "TestOther": 3 * step, "TestG": 3 * step}
	for name, want := range want {
		if d, ok := got[name]; !ok || d < want || d >= want+3*step {
			t.Errorf("%s ran %s (recorded %v), want %s or a little more", name, d, ok, want)
		}
	}
	if len(got) != len(want) {
		t.Errorf("durations %v, want those of the tests and the example that ended", got)
	}
}

// TestFailedTestsRecorded: the dry run's records name the top-level tests
// that had failed when they ended ("X" lines), in that order, as testing
// has it (a cleanup's failure too, a subtest's through its test): the
// engine names them from there, not from lines of the output that a test
// can print. Not the subtests, nor the tests that passed.
func TestFailedTestsRecorded(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	dry(t, out)
	pass, fail, late := &watchedT{name: "TestPass"}, &watchedT{name: "TestFail"}, &watchedT{name: "TestLate"}
	Enter(late)
	Enter(pass)
	pass.runCleanups()
	Enter(fail)
	sub := &watchedT{name: "TestFail/sub"}
	Enter(sub)
	sub.Errorf("no")
	sub.runCleanups()
	fail.Errorf("its subtest failed") // testing fails the parent with it
	fail.runCleanups()
	late.Cleanup(func() { late.Errorf("in a cleanup") }) // runs before the host's, registered first
	late.runCleanups()
	Enter(newT("TestPlain")) // no Failed method: a fake of other tests
	if err := flush(out, false); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, line := range strings.Split(read(t, out), "\n") {
		if name, ok := strings.CutPrefix(line, "X "); ok {
			got = append(got, name)
		}
	}
	if !slices.Equal(got, []string{"TestFail", "TestLate"}) {
		t.Errorf("failed tests in the records: %q, want TestFail and TestLate", got)
	}
	if rec := read(t, out); !strings.HasSuffix(rec, "X TestFail\nX TestLate\nE\n") {
		t.Errorf("the records end with %q", rec[max(0, len(rec)-60):])
	}
}

// TestHostReplacedLiveFile verifies Review 24 #9: a second install in the same
// run (syscall.Exec) sees the .live file and writes M in dry runs and
// ImageMark in mutant runs.
func TestHostReplacedLiveFile(t *testing.T) {
	dir := t.TempDir()
	engine := "GOMUTATOR_ENGINE=" + strconv.Itoa(os.Getppid())
	out := filepath.Join(dir, "dry.txt")
	env := []string{engine, "GOMUTATOR_MODE=dry", "GOMUTATOR_OUT=" + out}
	start(t, env...)
	again(t, env...)
	if err := flush(out, false); err != nil {
		t.Fatal(err)
	}
	if got := read(t, out); !strings.Contains(got, "\nM\n") && !strings.HasPrefix(got, "M\n") {
		t.Errorf("dry run after re-exec missing M marker: %q", got)
	}

	entered := filepath.Join(dir, "entered.txt")
	menv := []string{engine, "GOMUTATOR_ACTIVE=p/p.go#0", "GOMUTATOR_ENTERED=" + entered}
	start(t, menv...)
	again(t, menv...)
	if got := read(t, entered); !strings.Contains(got, rt.ImageMark+"\n") {
		t.Errorf("mutant run after re-exec missing %q marker: %q", rt.ImageMark, got)
	}
}
