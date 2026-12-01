package rtsrc

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"weak"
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

func dry(t *testing.T) *File {
	t.Helper()
	Dry = true
	order, recs, files, keys = []string{""}, map[string][]entry{"": nil}, nil, nil
	states, running, leakers, example, credit, hadSub = map[any]*tstate{}, map[string]int{}, map[string]int{}, "", nil, map[string]bool{}
	epoch.Store(1)
	t.Cleanup(func() { Dry = false })
	return Register("p/p.go", 10, 1)
}

func TestAttribution(t *testing.T) {
	f := dry(t)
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

	for local, want := range map[int]string{0: "", 1: "TestB,TestB/sub", 2: "TestA,TestA/,TestB,TestB/", 3: "TestA,TestA/"} {
		if got := strings.Join(credited(local), ","); got != want {
			t.Errorf("hit %d credited to %q, want %q", local, got, want)
		}
	}
	if len(running) != 0 {
		t.Errorf("tests that run no more: %v", running)
	}
}

func TestSubtestAttribution(t *testing.T) {
	f := dry(t)
	top := newT("TestT")
	Enter(top)
	f.V(0, 1) // the parent's own code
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

	for local, want := range map[int]string{0: "TestT,TestT/", 1: "TestT,TestT/one", 2: "TestT,TestT/", 3: "TestT,TestT/two"} {
		if got := strings.Join(credited(local), ","); got != want {
			t.Errorf("hit %d credited to %q, want %q", local, got, want)
		}
	}
}

func TestLeakedGoroutine(t *testing.T) {
	f := dry(t)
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
	if got := strings.Join(credited(5), ","); got != "TestC,TestD,TestD/" {
		t.Errorf("hit of a leaked goroutine credited to %q, want both tests", got)
	}
	for deadline := time.Now().Add(5 * time.Second); runtime.NumGoroutine() > base && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond) // let the goroutine exit
	}
	e := newT("TestE")
	Enter(e)
	f.V(6, 1)
	e.finish()
	if got := strings.Join(credited(6), ","); got != "TestE,TestE/" {
		t.Errorf("after the goroutine ended, hit credited to %q", got)
	}
}

func TestSubtestLeakedGoroutine(t *testing.T) {
	f := dry(t)
	top := newT("TestT")
	Enter(top)
	one := newT("TestT/one")
	Enter(one)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { <-stop; f.V(0, 1); close(done) }()
	one.finish() // one leaves a goroutine behind
	two := newT("TestT/two")
	Enter(two)
	close(stop)
	<-done
	two.finish()
	top.finish()
	if got := strings.Join(credited(0), ","); got != "TestT,TestT/one,TestT/two" {
		t.Errorf("hit of a subtest's leaked goroutine credited to %q", got)
	}
}

func TestFlushFailsWithoutDirectory(t *testing.T) {
	dry(t)
	if err := flush(filepath.Join(t.TempDir(), "missing", "out.txt"), false); err == nil {
		t.Fatal("flush into a missing directory succeeded")
	}
	out := filepath.Join(t.TempDir(), "out.txt")
	if err := flush(out, false); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(out)
	if !strings.HasSuffix(string(b), "E\n") {
		t.Errorf("records lack the end marker:\n%s", b)
	}
}

// reset restores the runtime's state after the test.
func reset(t *testing.T) {
	t.Helper()
	dryWas, activeFileWas, activeLocalWas, hitLimitWas, noTwinWas, childWas, exitWas, runsWas := Dry, activeFile, activeLocal, hitLimit, noTwin, child, exit, runs
	t.Cleanup(func() {
		Dry, activeFile, activeLocal, hitLimit, noTwin, child, exit, runs = dryWas, activeFileWas, activeLocalWas, hitLimitWas, noTwinWas, childWas, exitWas, runsWas
		actHits.Store(0)
	})
}

// TestConfigure: what the environment sets up.
func TestConfigure(t *testing.T) {
	reset(t)
	out := filepath.Join(t.TempDir(), "dry.txt")
	t.Setenv("GOMUTATOR_MODE", "dry")
	t.Setenv("GOMUTATOR_OUT", out)
	t.Setenv("GOMUTATOR_CHILD", "")
	t.Setenv("GOMUTATOR_ACTIVE", "p/a#b.go#7")
	t.Setenv("GOMUTATOR_HITLIMIT", "500")
	order, recs = nil, map[string][]entry{}
	configure()
	if !Dry || epoch.Load() != 1 || !slices.Equal(order, []string{""}) || child != nil || os.Getenv("GOMUTATOR_CHILD") != "1" {
		t.Errorf("dry run: Dry %v, epoch %d, order %q, child %v, GOMUTATOR_CHILD %q", Dry, epoch.Load(), order, child, os.Getenv("GOMUTATOR_CHILD"))
	}
	if activeFile != "p/a#b.go" || activeLocal != 7 || hitLimit != 500 {
		t.Errorf("active %q #%d, limit %d", activeFile, activeLocal, hitLimit)
	}
	if v, ok := os.LookupEnv("GOMUTATOR_HITLIMIT"); ok {
		t.Errorf("GOMUTATOR_HITLIMIT=%s left for the processes the tests start", v)
	}

	// A process the tests started writes its records as they come, credited
	// to the tests running in its parent.
	t.Setenv("GOMUTATOR_CREDIT", "TestA"+creditSep+"TestB/")
	t.Setenv("GOMUTATOR_ACTIVE", "p/a.go#x")
	activeFile, activeLocal = "", -1
	configure()
	if child == nil {
		t.Fatal("no records file for the process")
	}
	f := Register("p/p.go", 2, 1)
	f.V(1, 1)
	f.I(1)
	f.S(0)
	Enter(newT("TestC")) // the parent's tests are what counts
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out + ".child." + strconv.Itoa(os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(b); !strings.HasPrefix(got, "T TestA\nT TestB/\nF ") || !strings.HasSuffix(got, " p/p.go\nH "+strings.Fields(got[strings.Index(got, "F "):])[1]+" 1 1\nI "+strings.Fields(got[strings.Index(got, "F "):])[1]+" 1 1\nS "+strings.Fields(got[strings.Index(got, "F "):])[1]+" 0 1\n") {
		t.Errorf("records of the process:\n%s", got)
	}
	if activeFile != "" {
		t.Errorf("a malformed GOMUTATOR_ACTIVE set %q", activeFile)
	}

	// Without a records file, the process runs on and records nothing.
	child = nil
	t.Setenv("GOMUTATOR_OUT", filepath.Join(t.TempDir(), "missing", "dry.txt"))
	configure()
	if child != nil {
		t.Error("a records file in a missing directory")
	}
}

// TestSwitching: which mutant a site runs, and when a function runs its
// uninstrumented copy.
func TestSwitching(t *testing.T) {
	reset(t)
	Dry, activeFile, activeLocal, noTwin = false, "p/p.go", 5, false
	f := Register("p/p.go", 10, 0)
	other := Register("p/q.go", 10, 0)
	for _, c := range []struct {
		f    *File
		b, n int
		want int
	}{
		{f, 3, 2, 0}, {f, 4, 2, 2}, {f, 5, 1, 1}, {f, 5, 3, 1}, {f, 6, 2, 0}, {other, 4, 2, 0},
	} {
		if got := c.f.V(c.b, c.n); got != c.want {
			t.Errorf("V(%d, %d): %d, want %d", c.b, c.n, got, c.want)
		}
	}
	for _, c := range []struct {
		f      *File
		lo, hi int
		want   bool
	}{
		{f, 0, 5, true}, {f, 5, 6, false}, {f, 0, 6, false}, {f, 6, 9, true}, {other, 0, 9, true},
	} {
		if got := c.f.Off(c.lo, c.hi); got != c.want {
			t.Errorf("Off(%d, %d): %v", c.lo, c.hi, got)
		}
	}
	noTwin = true
	if f.Off(0, 1) {
		t.Error("copies off: Off")
	}
	noTwin, Dry = false, true
	if f.Off(0, 1) {
		t.Error("dry run: Off")
	}
	// Outside the dry run, nothing is recorded.
	Dry = false
	f.I(5)
	f.S(0)
}

// TestHitLimit: the active mutant stops the binary once it ran past the
// limit.
func TestHitLimit(t *testing.T) {
	reset(t)
	code := -1
	exit = func(c int) { code = c }
	Dry, activeFile, activeLocal, hitLimit = false, "p/p.go", 0, 3
	f := Register("p/p.go", 1, 0)
	for range 3 {
		f.V(0, 1)
	}
	if code != -1 {
		t.Fatalf("exit %d within the limit", code)
	}
	f.V(0, 1)
	if code != HitLimitExit {
		t.Errorf("exit %d past the limit", code)
	}
	hitLimit, code = 0, -1
	for range 10 {
		f.V(0, 1)
	}
	if code != -1 {
		t.Errorf("exit %d without a limit", code)
	}
}

// TestInfectionsAndScopes: a test's infections and scope entries are
// recorded once.
func TestInfectionsAndScopes(t *testing.T) {
	reset(t)
	f := dry(t)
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
	reset(t)
	f := dry(t)
	EnterName("ExampleA")
	f.V(1, 1)
	EnterName("ExampleB")
	f.V(2, 1)
	for local, want := range map[int]string{1: "ExampleA,ExampleA/", 2: "ExampleB,ExampleB/"} {
		if got := strings.Join(credited(local), ","); got != want {
			t.Errorf("hit %d credited to %q, want %q", local, got, want)
		}
	}
	Dry = false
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
	reset(t)
	var codes []int
	exit = func(c int) { codes = append(codes, c) }
	start := func(out string) {
		t.Helper()
		dry(t)
		flushed, flushErr = false, nil
		t.Setenv("GOMUTATOR_OUT", out)
	}
	out := filepath.Join(t.TempDir(), "dry.txt")
	start(out)
	if code := Ran(5); code != 5 {
		t.Errorf("Ran returned %d", code)
	}
	if b, err := os.ReadFile(out); err != nil || !strings.HasSuffix(string(b), "\nP\nE\n") {
		t.Errorf("provisional records %q, %v", b, err)
	}
	codes = append(codes, Exiting(3))
	if b, err := os.ReadFile(out); err != nil || !strings.HasSuffix(string(b), "E\n") || strings.Contains(string(b), "\nP\n") {
		t.Errorf("records %q, %v", b, err)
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

	start("")
	Flush(true)
	codes = append(codes, Exiting(0))
	start("")
	codes = append(codes, Exiting(2))
	start(filepath.Join(t.TempDir(), "flushed.txt"))
	Flush(true)
	Dry = false
	codes = append(codes, Exiting(0))
	if fmt.Sprint(codes) != "[3 0 1 1 2 0]" {
		t.Errorf("exit codes %v", codes)
	}
}

// TestExitingInATest: os.Exit(0) inside a test is a panic under
// -test.paniconexit0, which the test can recover from and go on: the
// records it writes are provisional, and the final ones come later. A code
// other than 0 ends the process there: its records are final.
func TestExitingInATest(t *testing.T) {
	reset(t)
	exit = func(int) {}
	out := filepath.Join(t.TempDir(), "dry.txt")
	dry(t)
	flushed, flushErr = false, nil
	t.Setenv("GOMUTATOR_OUT", out)
	mu.Lock()
	running["TestA"] = 1
	mu.Unlock()
	if code := Exiting(0); code != 0 {
		t.Errorf("Exiting(0) in a test returned %d", code)
	}
	if b, err := os.ReadFile(out); err != nil || !strings.HasSuffix(string(b), "\nP\nE\n") {
		t.Errorf("records of an exit 0 in a test %q, %v", b, err)
	}
	if code := Exiting(1); code != 1 {
		t.Errorf("Exiting(1) in a test returned %d", code)
	}
	if b, err := os.ReadFile(out); err != nil || strings.Contains(string(b), "\nP\n") {
		t.Errorf("records of an exit 1 in a test %q, %v", b, err)
	}
}

// TestExitingAfterAnExample: nothing ends the last example but m.Run()
// returning (Ran): the os.Exit of TestMain after it writes the final
// records, and the code after m.Run() is credited to all the tests.
func TestExitingAfterAnExample(t *testing.T) {
	reset(t)
	exit = func(int) {}
	out := filepath.Join(t.TempDir(), "dry.txt")
	f := dry(t)
	flushed, flushErr = false, nil
	t.Setenv("GOMUTATOR_OUT", out)
	EnterName("ExampleA")
	Ran(0)
	f.V(3, 1)
	if got := credited(3); len(got) != 1 || got[0] != "" {
		t.Errorf("a hit after m.Run() credited to %q", got)
	}
	if code := Exiting(0); code != 0 {
		t.Errorf("Exiting(0) after an example returned %d", code)
	}
	if b, err := os.ReadFile(out); err != nil || strings.Contains(string(b), "\nP\n") {
		t.Errorf("records of an exit 0 after an example %q, %v", b, err)
	}
	// Exiting alone does not: an example can recover the panic of an
	// os.Exit(0) in it, and go on. Where m.Run() is called outside the test
	// files (no Ran), the records stay provisional (Partial).
	dry(t)
	flushed, flushErr = false, nil
	EnterName("ExampleB")
	Exiting(0)
	if b, err := os.ReadFile(out); err != nil || !strings.Contains(string(b), "\nP\n") {
		t.Errorf("records of an os.Exit(0) in an example %q, %v", b, err)
	}
	// Nor does a TestMain that returns: Flush.
	dry(t)
	flushed, flushErr = false, nil
	EnterName("ExampleC")
	Flush(true)
	if b, err := os.ReadFile(out); err != nil || !strings.Contains(string(b), "\nP\n") {
		t.Errorf("records of a TestMain that returns in an example %q, %v", b, err)
	}
}

// TestEnterNil: a helper the tests call with a nil *testing.T enters
// nothing (its Name would panic).
func TestEnterNil(t *testing.T) {
	reset(t)
	dry(t)
	var none *fakeT
	Enter(none)
	if len(running) != 0 {
		t.Errorf("running %v", running)
	}
}

// TestRanAgain: m.Run() called a second time marks the records (R): the
// test log holds what the first call read only.
func TestRanAgain(t *testing.T) {
	reset(t)
	exit = func(int) {}
	out := filepath.Join(t.TempDir(), "dry.txt")
	dry(t)
	flushed, flushErr = false, nil
	t.Setenv("GOMUTATOR_OUT", out)
	Ran(0)
	if b, _ := os.ReadFile(out); strings.Contains(string(b), "\nR\n") {
		t.Errorf("one m.Run(): %q", b)
	}
	Ran(0)
	if b, _ := os.ReadFile(out); !strings.Contains(string(b), "\nR\n") {
		t.Errorf("m.Run() again: %q", b)
	}
}

// TestEntered: outside the dry run, with GOMUTATOR_ENTERED, the functions a
// process enters are appended to the file as they are, once each, whatever
// the file names hold; as m.Run() returns, its code (RanMark); as the
// process ends (TestMain's os.Exit, outside a test, or its return), how many
// lines it wrote before (EndMark).
func TestEntered(t *testing.T) {
	reset(t)
	exit = func(int) {}
	notes.Store(0)
	path := filepath.Join(t.TempDir(), "entered")
	if err := os.WriteFile(path, []byte("child 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	Dry, enteredOut = false, out
	t.Cleanup(func() { _ = out.Close(); enteredOut = nil })
	f := Register("p/a b.go", 1, 3)
	Register("p/q.go", 0, 1)
	f.S(1)
	f.S(1)
	f.S(2)
	if code := Ran(1); code != 1 {
		t.Errorf("Ran(1) = %d", code)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "child 0\np/a b.go 1\np/a b.go 2\nran 1\n" {
		t.Errorf("entered %q, %v", b, err)
	}
	// The file held a line already (written before notes counted): the
	// count is of what this process wrote.
	flushed, flushErr = false, nil
	Exiting(1)
	if b, err := os.ReadFile(path); err != nil || !strings.HasSuffix(string(b), "\nran 1\nend 3\n") {
		t.Errorf("entered at the end %q, %v", b, err)
	}
	running["TestX"] = 1 // an os.Exit(0) in a test goes on (a panic): no end
	t.Cleanup(func() { delete(running, "TestX") })
	flushed, flushErr = false, nil
	Exiting(0)
	delete(running, "TestX")
	Flush(true) // TestMain returns to main
	if b, err := os.ReadFile(path); err != nil || !strings.HasSuffix(string(b), "\nend 3\nend 4\n") {
		t.Errorf("entered at TestMain's return %q, %v", b, err)
	}
	enteredOut = nil
	if g := Register("p/r.go", 0, 1); g.entered != nil {
		t.Error("recording without GOMUTATOR_ENTERED")
	}
}

// TestNoInit: this package, which the engine links, does not set itself up
// as it starts; the copy written into a module does. A binary that links the
// engine and is instrumented had two runtimes: the second found
// GOMUTATOR_CHILD, which the first set, and wrote ChildMark into
// GOMUTATOR_ENTERED, so that no verdict of its tests was reused.
func TestNoInit(t *testing.T) {
	if os.Getenv("RTSRC_NOINIT") != "" {
		// This package's state: under gomutator, the binary has the copy too.
		if enteredOut != nil || enteredPath != "" {
			t.Error("the package set itself up")
		}
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestNoInit$")
	cmd.Env = append(os.Environ(), "RTSRC_NOINIT=1", "GOMUTATOR_MODE=", "GOMUTATOR_ENTERED="+filepath.Join(t.TempDir(), "entered"), "GOMUTATOR_CHILD=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.HasSuffix(Source(), "\nfunc init() { configure() }\n") {
		t.Error("the copy does not set itself up")
	}
}

// TestEnteredLost: a process that cannot open GOMUTATOR_ENTERED (made by the
// process that started it) or write to it removes it: the engine takes a
// missing file for records it lacks.
func TestEnteredLost(t *testing.T) {
	reset(t)
	path := filepath.Join(t.TempDir(), "entered")
	// A directory in its place: no file mode a root or an ACL lets through.
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOMUTATOR_MODE", "")
	t.Setenv("GOMUTATOR_ENTERED", path)
	t.Setenv("GOMUTATOR_CHILD", "1")
	Dry = false
	t.Cleanup(func() { enteredOut = nil })
	configure()
	if _, err := os.Stat(path); enteredOut != nil || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("cannot open: enteredOut %v, %v", enteredOut, err)
	}
	if err := os.WriteFile(path, []byte("p/a.go 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := os.Open(path) // read only: a write fails
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.Close() })
	enteredOut = out
	Register("p/b.go", 0, 1).S(0)
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("cannot write: %v", err)
	}
	// The process the engine started, which cannot open it, still tells the
	// processes it starts that they are its children: they do not take its
	// place in a file they make.
	t.Setenv("GOMUTATOR_ENTERED", filepath.Join(path, "missing", "entered"))
	t.Setenv("GOMUTATOR_CHILD", "")
	configure()
	if enteredOut != nil || os.Getenv("GOMUTATOR_CHILD") != "1" {
		t.Errorf("cannot open: enteredOut %v, GOMUTATOR_CHILD %q", enteredOut, os.Getenv("GOMUTATOR_CHILD"))
	}
}

// TestEnteredByAChild: with GOMUTATOR_ENTERED, the process the engine
// started writes nothing as it starts, and the processes it starts find
// GOMUTATOR_CHILD set and write ChildMark: their reads are not in its test
// log.
func TestEnteredByAChild(t *testing.T) {
	reset(t)
	path := filepath.Join(t.TempDir(), "entered")
	t.Setenv("GOMUTATOR_MODE", "")
	t.Setenv("GOMUTATOR_ENTERED", path)
	t.Setenv("GOMUTATOR_CHILD", "")
	Dry = false
	t.Cleanup(func() { enteredOut = nil })
	configure()
	_ = enteredOut.Close()
	if b, err := os.ReadFile(path); err != nil || len(b) != 0 || os.Getenv("GOMUTATOR_CHILD") != "1" {
		t.Errorf("the test binary: entered %q, %v, GOMUTATOR_CHILD %q", b, err, os.Getenv("GOMUTATOR_CHILD"))
	}
	configure()
	_ = enteredOut.Close()
	if b, err := os.ReadFile(path); err != nil || string(b) != ChildMark+"\n" {
		t.Errorf("a process it started: entered %q, %v", b, err)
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

// TestRecover: in a mutant's run, a panic leaving a function testing called
// is noted (PanicMark) and goes on, as go test has it; AbortMark follows if
// a cleanup skipped the test. In a run that recovers the panics
// (GOMUTATOR_RECOVER), it is recovered and noted (RecoveredMark), and the
// test fails only as its cleanups end, unless they skipped it, told the
// value's type only (formatting it would run its methods). Nothing for a
// function that returns or a runtime.Goexit, for a helper's panic (its
// caller can recover it), in the dry run, in a process the tests started,
// nor for a test whose cleanup watchFailure did not register.
func TestRecover(t *testing.T) {
	reset(t)
	recoverWas := recoverPanics
	t.Cleanup(func() { recoverPanics, isChild = recoverWas, false })
	path := filepath.Join(t.TempDir(), "entered")
	out, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644) // as configure opens it
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.Close(); enteredOut = nil })
	records := func() string {
		b, _ := os.ReadFile(path)
		_ = out.Truncate(0)
		return string(b)
	}
	watched := func(name string) *watchedT {
		ft := &watchedT{name: name}
		watchFailure(ft)
		return ft
	}
	// panics runs a test's function that panics with v, deferring Recover,
	// and returns what reached the caller (testing's runner).
	panics := func(ft *watchedT, fromRunner bool, v any) (r any) {
		defer func() { r = recover() }()
		defer Recover(ft, fromRunner)
		panic(v)
	}
	Dry, enteredOut, isChild = false, out, false

	recoverPanics = false
	for _, skip := range []bool{false, true} {
		ft := watched("TestA/sub")
		if got := panics(ft, true, "boom"); got != "boom" {
			t.Errorf("go test's run: the panic did not go on: %v", got)
		}
		ft.skipped = skip
		ft.runCleanups()
		want := PanicMark + " TestA/sub\n"
		if skip {
			want += AbortMark + " TestA/sub\n"
		}
		if got := records(); got != want || len(ft.errs) != 0 {
			t.Errorf("go test's run, skipped %v: records %q, want %q; reported %q", skip, got, want, ft.errs)
		}
	}

	recoverPanics = true
	ft := watched("TestB")
	if got := panics(ft, true, formatter{}); got != nil {
		t.Errorf("the panic went on: %v", got)
	}
	if got := records(); got != RecoveredMark+" TestB\n" || len(ft.errs) != 0 {
		t.Errorf("as it recovers: records %q, reported %q (not before the cleanups)", got, ft.errs)
	}
	ft.runCleanups()
	if len(ft.errs) != 1 || !strings.HasPrefix(ft.errs[0], "panic of type rtsrc.formatter, recovered by gomutator\n") {
		t.Errorf("reported %q", ft.errs)
	}
	if got := records(); got != FailMark+" TestB\n" {
		t.Errorf("as the cleanups end: records %q", got)
	}
	ft = watched("TestC")
	panics(ft, true, nil) // *runtime.PanicNilError
	ft.skipped = true
	ft.runCleanups()
	if got := records(); got != RecoveredMark+" TestC\n" || len(ft.errs) != 0 {
		t.Errorf("skipped by a cleanup: records %q, reported %q", got, ft.errs)
	}

	for _, mode := range []bool{false, true} {
		recoverPanics = mode
		ft := watched("TestD")
		func() { defer Recover(ft, true) }()
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer Recover(ft, true)
			runtime.Goexit()
		}()
		<-done
		if got := panics(ft, false, "helper"); got != "helper" {
			t.Errorf("recover %v: a helper's panic was recovered", mode)
		}
		if got := panics(&watchedT{name: "TestE"}, true, "unwatched"); got != "unwatched" {
			t.Errorf("recover %v: the panic of a test not watched was recovered", mode)
		}
		ft.runCleanups()
		if got := records(); got != "" || len(ft.errs) != 0 {
			t.Errorf("recover %v: no panic, Goexit, a helper's: records %q, reported %q", mode, got, ft.errs)
		}
	}
	ft = watched("TestF")
	for name, set := range map[string]func(){
		"dry run": func() { Dry, enteredOut = true, nil },
		"a child": func() { isChild = true },
	} {
		Dry, enteredOut, isChild = false, out, false
		set()
		if got := panics(ft, true, "boom"); got != "boom" {
			t.Errorf("%s: recovered", name)
		}
	}
	Dry, enteredOut, isChild = false, out, false
	if got := records(); got != "" {
		t.Errorf("records %q", got)
	}
}

// TestWatchFailureForgets: the runtime does not keep a test once it ended
// (the garbage collector takes it, and what it holds, as without
// gomutator): a test can see that.
func TestWatchFailureForgets(t *testing.T) {
	reset(t)
	out, err := os.OpenFile(filepath.Join(t.TempDir(), "entered"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.Close(); enteredOut = nil })
	Dry, enteredOut, isChild = false, out, false
	var ws []weak.Pointer[testing.T]
	for i := range 8 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			watchFailure(t)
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
	if kept > 0 {
		t.Errorf("%d of %d subtests kept after they ended", kept, len(ws))
	}
}

// formatter panics if formatted: Recover does not format a panic's value.
type formatter struct{}

func (formatter) Format(fmt.State, rune) { panic("formatted") }

func runnerOfHelper() bool { return Runner() }

// TestRunner: Runner tells a test, or a subtest's function, which testing
// called, from a helper the test called.
func TestRunner(t *testing.T) {
	if !Runner() || runnerOfHelper() {
		t.Errorf("test %v, helper %v", Runner(), runnerOfHelper())
	}
	t.Run("sub", func(t *testing.T) {
		if !Runner() {
			t.Error("subtest: not called by testing")
		}
	})
}

// TestUnseen: a binary whose test files may call m.Run() where Ran does not
// see it (Unseen) has records that never pass for whole, however many
// calls Ran saw: the dry run's say m.Run() ran again (R), a mutant run's
// end with a RanMark of code -1 before EndMark.
func TestUnseen(t *testing.T) {
	reset(t)
	t.Cleanup(func() { unseen.Store(false) })
	exit = func(int) {}
	out := filepath.Join(t.TempDir(), "dry.txt")
	dry(t)
	flushed, flushErr = false, nil
	t.Setenv("GOMUTATOR_OUT", out)
	Unseen()
	Ran(0)
	if b, _ := os.ReadFile(out); !strings.Contains(string(b), "\nR\n") {
		t.Errorf("dry run: %q", b)
	}

	notes.Store(0)
	path := filepath.Join(t.TempDir(), "entered")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	Dry, enteredOut = false, f
	t.Cleanup(func() { _ = f.Close(); enteredOut = nil })
	Ran(0)
	flushed, flushErr = false, nil
	Exiting(0)
	if b, _ := os.ReadFile(path); string(b) != "ran 0\nran -1\nend 2\n" {
		t.Errorf("mutant run: %q", b)
	}
}

// TestDriver: Driver tells TestMain called by the binary's main from one the
// tests' code called (here a test's); Flush then writes nothing.
func TestDriver(t *testing.T) {
	reset(t)
	if driverOfHelper() {
		t.Error("called by a test: driver")
	}
	exit = func(int) {}
	out := filepath.Join(t.TempDir(), "dry.txt")
	dry(t)
	flushed, flushErr = false, nil
	t.Setenv("GOMUTATOR_OUT", out)
	Flush(false)
	if _, err := os.Stat(out); err == nil || flushed {
		t.Errorf("records written, flushed %v, %v", flushed, err)
	}
}

func driverOfHelper() bool { return Driver() }
