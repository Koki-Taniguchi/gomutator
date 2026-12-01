// Package rtsrc is the runtime that instrumented sources call into.
//
// Its source is embedded (see embed.go) and written into the target module
// through the build overlay as a new package, so that every instrumented
// package and every test file of one test binary share a single copy of this
// state. Only that copy sets itself up from the environment as it starts
// (Source adds the init): this package, which the engine links, keeps out of
// the records of the binaries that link the engine (its own tests'), where it
// would be a second runtime, one the tests did not start, writing ChildMark.
//
// Environment:
//
//	GOMUTATOR_MODE=dry      record per-test reach, infection and scope hits
//	GOMUTATOR_OUT=<file>    where the dry run writes its records
//	GOMUTATOR_ACTIVE=<f>#<i> activate mutant i of file f
//	GOMUTATOR_HITLIMIT=<n>  exit with code 97 once the active mutant ran n times
//	                        (not in the processes the tests start)
//	GOMUTATOR_ENTERED=<file> outside the dry run, append to file the functions
//	                        entered ("<file key> <probe>" lines), as they are,
//	                        ChildMark for a process the tests started, and
//	                        RanMark with m.Run()'s code as it returns
//
// In the dry run, a process the tests start (a command built with go build or
// go run under the overlay, a test binary run again) finds
// GOMUTATOR_CHILD set: it writes its records as they happen to a file of its
// own (GOMUTATOR_OUT.child.<pid>), credited to the tests that were running
// in its parent when it started (GOMUTATOR_CREDIT). Outside it, with
// GOMUTATOR_ENTERED, such a process writes ChildMark there: what it reads is
// not in its parent's test log (-test.testlogfile).
package rtsrc

import (
	"bufio"
	"errors"
	"flag"
	"io"
	"os"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// HitLimitExit is the exit code of a run stopped by the hit limit.
const HitLimitExit = 97

// ChildMark is the line a process the tests started writes to
// GOMUTATOR_ENTERED as it starts (a file's lines hold a space).
const ChildMark = "child"

// RanMark starts the line a process writes to GOMUTATOR_ENTERED as m.Run()
// returns, with the code it returned ("ran 1"): testing has written the test
// log out. No file's line starts so (a file key ends in .go).
const RanMark = "ran"

// EndMark starts the line a process writes to GOMUTATOR_ENTERED as it ends
// (TestMain's os.Exit or return), with how many lines it wrote before
// ("end 7"): the records are whole when it is their last line and they hold
// as many before it. A write that failed, and a removal of the file that
// failed after it, leave fewer.
const EndMark = "end"

// PanicMark starts the line a mutant's run writes to GOMUTATOR_ENTERED as a
// panic leaves the function testing called for a test or subtest ("panic
// TestA/sub", Recover): go test ends at it, unless a cleanup of the test
// skips it (AbortMark), before m.Run() returns and the test log is written.
const PanicMark = "panic"

// AbortMark starts the line written as a test that a panic left ends
// skipped ("abort TestA"): a cleanup of it called SkipNow, which ends the
// panic, and the binary may have gone on.
const AbortMark = "abort"

// DyingMark is the line a mutant's run writes to GOMUTATOR_ENTERED once a
// panic that left a test (PanicMark), and that no cleanup skipped, has run
// the cleanups of the test's top-level test, the last of the tests' code go
// test runs before it ends: testing's test log is written out first
// (writeTestLog), so that it holds what the run read up to there.
const DyingMark = "dying"

// FailMark starts the line a process writes to GOMUTATOR_ENTERED as a test
// or subtest that failed ends ("fail TestA/sub"): which tests failed, as
// testing knows it, not as the output reads (a test can print another test
// binary's results). Not in a process the tests started.
const FailMark = "fail"

var (
	// Dry is true in the dry run (coverage collection).
	Dry bool
	// Err is the error returned by function-value mutants of error results.
	Err = errors.New("gomutator: injected error")

	activeFile  string
	activeLocal = -1
	hitLimit    int64
	enteredOut  *os.File // GOMUTATOR_ENTERED
	enteredPath string
	notes       atomic.Int64 // the lines written to it, or tried (noteEntered)
	actHits     atomic.Int64
	// noTwin turns the uninstrumented copies of the functions off, for tests
	// that see them (GOMUTATOR_NOTWIN).
	noTwin = os.Getenv("GOMUTATOR_NOTWIN") != ""

	mu    sync.Mutex
	files []*File
	keys  []string
	order []string
	recs  = map[string][]entry{}
	epoch atomic.Uint32

	// Attribution: a hit is credited to every top-level test that is running
	// (entered, not paused in t.Parallel, not finished) and to every test that
	// left goroutines behind. With none of them, it is credited to "" (all
	// tests of the binary). It is also credited to the running first-level
	// subtests ("Test/sub") and to the ones that left goroutines behind, and
	// to "Test/" while Test runs its own code (no subtest of it runs), so
	// that a slow test can be narrowed down to the subtests that reach a
	// mutant. "Test/" is only written for tests that have subtests.
	states  = map[any]*tstate{}
	running = map[string]int{}
	leakers = map[string]int{} // test -> goroutines when it started
	example string
	runs    int // calls of m.Run() that returned (Ran)
	credit  []string
	hadSub  = map[string]bool{} // top-level tests that started a subtest

	child *os.File // a process the tests started: where its records go

	isChild  bool     // outside the dry run, a process the tests started (GOMUTATOR_CHILD)
	watching sync.Map // the tests whose failure is noted (watchFailure), until they end
	panicked sync.Map // the tests a panic left (Recover), until they end
	dying    sync.Map // the top-level tests a panic in which no cleanup skipped (Recover)
	// testLog is testing's test log (its deps: Main), which writeTestLog
	// writes out.
	testLog interface {
		StartTestLog(io.Writer)
		StopTestLog() error
	}

	exit = os.Exit // a variable for the tests
)

// creditSep separates the tests of GOMUTATOR_CREDIT.
const creditSep = "\x1f"

type tstate struct {
	name   string
	sub    string // the first-level subtest t belongs to, "" for a top-level test
	top    bool
	first  bool // t is a first-level subtest
	active bool
	baseG  int
}

func (st *tstate) run(d int) {
	move(st.name, d)
	if st.sub != "" {
		move(st.sub, d)
	}
}

// move adds d to name's count in running; a test that runs no more leaves
// it, which recompute goes through at every start and end of a test.
func move(name string, d int) {
	if running[name] += d; running[name] == 0 {
		delete(running, name)
	}
}

type entry struct {
	kind  byte
	file  int32
	local int32
	n     int32
}

// configure sets the runtime up from the environment (see the package
// documentation).
func configure() {
	if os.Getenv("GOMUTATOR_MODE") == "dry" {
		Dry = true
		epoch.Store(1)
		order = append(order, "")
		recs[""] = nil
		if os.Getenv("GOMUTATOR_CHILD") != "" {
			startChild()
		} else {
			_ = os.Setenv("GOMUTATOR_CHILD", "1") // fails only for an invalid name
		}
	}
	if a := os.Getenv("GOMUTATOR_ACTIVE"); a != "" {
		if i := strings.LastIndexByte(a, '#'); i >= 0 {
			if n, err := strconv.Atoi(a[i+1:]); err == nil {
				activeFile, activeLocal = a[:i], n
			}
		}
	}
	hitLimit, _ = strconv.ParseInt(os.Getenv("GOMUTATOR_HITLIMIT"), 10, 64)
	// The dry run does not count what the processes the tests start run:
	// they run without the limit.
	_ = os.Unsetenv("GOMUTATOR_HITLIMIT")
	if p := os.Getenv("GOMUTATOR_ENTERED"); p != "" && !Dry {
		// Created here: that it is missing tells the engine the process
		// did not get to record what it entered.
		enteredPath = p
		isChild = os.Getenv("GOMUTATOR_CHILD") != ""
		_ = os.Setenv("GOMUTATOR_CHILD", "1") // fails only for an invalid name
		var err error
		if enteredOut, err = os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err != nil {
			enteredOut = nil
			_ = os.Remove(p) // made by the process that started this one
		} else if isChild {
			noteEntered(ChildMark + "\n")
		}
	}
}

// noteEntered appends s to GOMUTATOR_ENTERED. If it cannot, it removes the
// file, which the engine then takes for records it lacks: they are not whole.
func noteEntered(s string) {
	notes.Add(1)
	if _, err := enteredOut.WriteString(s); err != nil {
		_ = os.Remove(enteredPath)
	}
}

// noteEnd writes EndMark as the process ends, after a RanMark with code -1
// if the test files may call m.Run() where Ran does not see it (Unseen):
// what such a call read is not known to be in the test log, and the records
// do not pass for whole.
func noteEnd() {
	if enteredOut != nil {
		if unseen.Load() {
			noteEntered(RanMark + " -1\n")
		}
		noteEntered(EndMark + " " + strconv.FormatInt(notes.Load(), 10) + "\n")
	}
}

// unseen is set when the test files may call m.Run() where Ran does not see
// it (Unseen).
var unseen atomic.Bool

// Unseen is called as the binary starts (an init the instrumentation adds
// to a test file) when its test files may call m.Run() where Ran does not
// see the call: through a value, an interface, a struct, a copy of the
// *testing.M, another file's or package's function given it. The reads of
// such a call may be missing from the test log (another *testing.M starts it
// anew, and testing writes its header once), and testing's own count of the
// calls cannot be read while one may run: the records never pass for whole,
// the dry run's say m.Run() ran again (R), a mutant run's have a RanMark of
// code -1 (noteEnd).
func Unseen() { unseen.Store(true) }

// startChild opens the records file of a process the tests started. If it
// cannot, or a write to it fails, the records are lost: what only the process
// reaches looks not reached.
func startChild() {
	f, err := os.OpenFile(os.Getenv("GOMUTATOR_OUT")+".child."+strconv.Itoa(os.Getpid()), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return
	}
	child = f
	for name := range strings.SplitSeq(os.Getenv("GOMUTATOR_CREDIT"), creditSep) {
		_, _ = child.WriteString("T " + name + "\n")
	}
}

// File is the per-file state of an instrumented source file.
type File struct {
	idx     int32
	key     string
	active  int
	seen    []atomic.Uint32
	inf     []atomic.Uint32
	scopes  []atomic.Uint32
	counts  []atomic.Int64
	entered []atomic.Bool // outside the dry run, with GOMUTATOR_ENTERED
}

// Register is called once per instrumented file during package initialization.
func Register(key string, mutants, scopes int) *File {
	f := &File{key: key, active: -1}
	if key == activeFile {
		f.active = activeLocal
	}
	if Dry {
		f.seen = make([]atomic.Uint32, mutants)
		f.inf = make([]atomic.Uint32, mutants)
		f.scopes = make([]atomic.Uint32, scopes)
		f.counts = make([]atomic.Int64, mutants)
		mu.Lock()
		f.idx = int32(len(files))
		files = append(files, f)
		keys = append(keys, key)
		if child != nil {
			_, _ = child.WriteString("F " + strconv.Itoa(int(f.idx)) + " " + key + "\n")
		}
		mu.Unlock()
	} else if enteredOut != nil {
		f.entered = make([]atomic.Bool, scopes)
	}
	return f
}

// V returns 0 when none of the mutants b..b+n-1 is active, and k when mutant
// b+k-1 is. In the dry run it records that the current test reached them.
func (f *File) V(b, n int) int {
	if Dry {
		f.hit(b, n)
	}
	if d := f.active - b; d >= 0 && d < n {
		return act(d + 1)
	}
	return 0
}

// Off reports whether no mutant in lo..hi-1 can be active, so that the
// function holding them runs its uninstrumented copy. Never in the dry run.
func (f *File) Off(lo, hi int) bool {
	return !Dry && !noTwin && (f.active < lo || f.active >= hi)
}

// I records that the current test infected mutant i (its value differs from
// the original's). Only called in the dry run.
func (f *File) I(i int) {
	if !Dry {
		return
	}
	e := epoch.Load()
	if f.inf[i].Load() == e {
		return
	}
	f.inf[i].Store(e)
	add('I', f.idx, i, 1)
}

// S records that the current test entered scope (function) i; outside the
// dry run, with GOMUTATOR_ENTERED, that the process entered it, written at
// once: a process that panics, is killed or has no TestMain (a command the
// tests run) has written what it entered.
func (f *File) S(i int) {
	if !Dry {
		if f.entered != nil && !f.entered[i].Load() && f.entered[i].CompareAndSwap(false, true) {
			noteEntered(f.key + " " + strconv.Itoa(i) + "\n") // one write: the processes append to one file
		}
		return
	}
	e := epoch.Load()
	if f.scopes[i].Load() == e {
		return
	}
	f.scopes[i].Store(e)
	add('S', f.idx, i, 1)
}

func (f *File) hit(b, n int) {
	f.counts[b].Add(1)
	e := epoch.Load()
	if f.seen[b].Load() == e {
		return
	}
	f.seen[b].Store(e)
	add('H', f.idx, b, n)
}

func add(kind byte, file int32, local, n int) {
	e := entry{kind: kind, file: file, local: int32(local), n: int32(n)}
	mu.Lock()
	if child != nil {
		// No flush at the end of a command: write as it happens.
		_, _ = child.WriteString(string(kind) + " " + strconv.Itoa(int(file)) + " " + strconv.Itoa(local) + " " + strconv.Itoa(n) + "\n")
		mu.Unlock()
		return
	}
	if len(credit) == 0 {
		recs[""] = append(recs[""], e)
	}
	for _, name := range credit {
		recs[name] = append(recs[name], e)
	}
	mu.Unlock()
}

func act(k int) int {
	if hitLimit > 0 && actHits.Add(1) > hitLimit {
		_, _ = os.Stderr.WriteString("gomutator: hit limit exceeded\n") // the exit code tells the same
		exit(HitLimitExit)
	}
	return k
}

// Enter marks the start (or the resumption after t.Parallel) of the test t,
// a *testing.T or *testing.F. Hits are attributed to t's top-level test.
func Enter(t any) {
	if !Dry {
		watchFailure(t)
		return
	}
	if child != nil {
		return
	}
	n, ok := t.(interface{ Name() string })
	if !ok {
		return
	}
	full, ok := testName(n)
	if !ok {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	st := states[t]
	if st == nil {
		st = &tstate{name: topName(full), sub: subName(full), top: !strings.Contains(full, "/")}
		st.first = st.sub == full
		states[t] = st
		if st.first {
			hadSub[st.name] = true
		}
		if st.top || st.first {
			st.baseG = runtime.NumGoroutine()
			pruneLeakers(st.baseG)
		}
		if c, ok := t.(interface{ Cleanup(func()) }); ok {
			c.Cleanup(func() { leave(t) })
		}
	}
	if !st.active {
		st.active = true
		st.run(1)
		recompute()
	}
}

// watchFailure has a mutant run note, with FailMark, that test t failed, as
// it ends (its cleanup, which runs after its subtests', and after the other
// cleanups, registered later). Once for each test, not in a process the
// tests started. For a test a panic left (Recover), the cleanup notes
// AbortMark if one of the others skipped it: SkipNow ends the panic. A
// top-level test's, run as go test is about to end at such a panic (the
// cleanups of the test that panicked, then its parents', run first),
// writes the test log out (DyingMark).
func watchFailure(t any) {
	if enteredOut == nil || isChild {
		return
	}
	ft, ok := t.(interface {
		Name() string
		Failed() bool
		Skipped() bool
		Cleanup(func())
	})
	if !ok {
		return
	}
	name, ok := testName(ft)
	if !ok {
		return
	}
	if _, seen := watching.LoadOrStore(t, true); seen {
		return
	}
	ft.Cleanup(func() {
		// The test ends: kept no longer, it goes as without gomutator.
		defer watching.Delete(t)
		defer panicked.Delete(t)
		if _, ok := panicked.Load(t); ok && ft.Skipped() {
			noteEntered(AbortMark + " " + name + "\n")
			dying.Delete(topName(name))
		}
		if ft.Failed() {
			noteEntered(FailMark + " " + name + "\n")
		}
		if _, ok := dying.Load(name); ok && writeTestLog() { // name is a top-level test's
			noteEntered(DyingMark + "\n")
		}
	})
}

// Pause is called right before t.Parallel(): the test stops running until
// the testing package resumes it.
func Pause(t any) {
	if !Dry || child != nil {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	if st := states[t]; st != nil && st.active {
		st.active = false
		st.run(-1)
		recompute()
	}
}

func leave(t any) {
	mu.Lock()
	defer mu.Unlock()
	st := states[t]
	if st == nil {
		return
	}
	if st.active {
		st.active = false
		st.run(-1)
	}
	if (st.top || st.first) && runtime.NumGoroutine() > st.baseG {
		if st.top {
			leakers[st.name] = st.baseG
		} else {
			leakers[st.sub] = st.baseG
		}
	}
	delete(states, t)
	recompute()
}

// pruneLeakers forgets tests whose goroutines are gone, judged by the count.
func pruneLeakers(now int) {
	for name, base := range leakers {
		if now <= base {
			delete(leakers, name)
		}
	}
}

// EnterName is Enter for examples, which have no *testing.T and run one at a
// time after the tests.
func EnterName(name string) {
	if !Dry || child != nil {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	if example != "" {
		move(example, -1)
	}
	example = name
	move(name, 1)
	recompute()
}

func topName(name string) string {
	if before, _, ok := strings.Cut(name, "/"); ok {
		return before
	}
	return name
}

// subName returns "Test/sub" for a subtest at any depth below Test/sub.
func subName(name string) string {
	i := strings.IndexByte(name, '/')
	if i < 0 {
		return ""
	}
	if j := strings.IndexByte(name[i+1:], '/'); j >= 0 {
		return name[:i+1+j]
	}
	return name
}

// recompute sets the tests that hits are credited to; called with mu held.
func recompute() {
	var c []string
	inSub := map[string]bool{}
	for name, n := range running {
		if n > 0 {
			c = append(c, name)
			if before, _, ok := strings.Cut(name, "/"); ok {
				inSub[before] = true
			}
		}
	}
	for name, n := range running {
		if n > 0 && !strings.Contains(name, "/") && !inSub[name] {
			c = append(c, name+"/")
		}
	}
	for name := range leakers {
		if running[name] <= 0 {
			c = append(c, name)
		}
	}
	sort.Strings(c)
	for _, name := range c {
		if _, ok := recs[name]; !ok {
			order = append(order, name)
			recs[name] = nil
		}
	}
	credit = c
	epoch.Add(1)
	// The processes a test starts credit their records to it.
	// Setenv fails only for a NUL, which go test escapes in test names.
	_ = os.Setenv("GOMUTATOR_CREDIT", strings.Join(c, creditSep))
}

// Flush is deferred at the start of TestMain, with Driver's report of
// whether the binary's main called it: when TestMain returns there, it
// writes the dry run's records, with what its code after m.Run() reached.
// A run whose records cannot be written fails. With a test or an example
// still running, m.Run() was called where Ran does not see it (through a
// struct field, an interface): nothing ended the last example, and the
// records stay provisional, as Exiting's. TestMain called by the tests'
// code (TestMain(nil)) returns with the binary going on: nothing is final.
func Flush(fromDriver bool) {
	if !fromDriver {
		return
	}
	noteEnd()
	mu.Lock()
	inTest := len(running) > 0
	mu.Unlock()
	if records(!inTest) != nil {
		exit(1)
	}
}

// Main is called at the start of TestMain (the package's, or the one
// gomutator adds) with its *testing.M and Driver's report, in a mutant's
// run: it keeps testing's test log (the M's deps, testdeps.TestDeps, whose
// methods act on the package's log) for writeTestLog. Not for TestMain
// called by the tests' code.
func Main(m any, fromDriver bool) {
	if !fromDriver || enteredOut == nil || isChild {
		return
	}
	v := reflect.ValueOf(m)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return
	}
	deps := v.Elem().FieldByName("deps")
	if !deps.IsValid() || deps.Kind() != reflect.Interface || deps.IsNil() {
		return
	}
	// A value of its type: one read from an unexported field cannot be
	// called, and the type's methods use no field of it.
	if d, ok := reflect.Zero(deps.Elem().Type()).Interface().(interface {
		StartTestLog(io.Writer)
		StopTestLog() error
	}); ok {
		testLog = d
	}
}

// Driver reports whether the function that calls it was called by the test
// binary's main (main.main, which go test generates), not by the tests'
// code.
//
//go:noinline
func Driver() bool {
	var pc [1]uintptr
	if runtime.Callers(3, pc[:]) == 0 { // past Callers, Driver and its caller
		return false
	}
	f, _ := runtime.CallersFrames(pc[:]).Next()
	return f.Function == "main.main"
}

// Exiting wraps the code of os.Exit in the test files: it writes the dry
// run's records, and returns the code to exit with (1 if they cannot be
// written and code is 0). os.Exit(0) while a test runs is a panic under
// -test.paniconexit0, which the test can recover from and go on: those
// records are provisional, as Ran's; so can an example (a deferred recover
// in it), which ends only with m.Run() (Ran).
func Exiting(code int) int {
	mu.Lock()
	inTest := len(running) > 0
	mu.Unlock()
	if code != 0 || !inTest { // the process ends
		noteEnd()
	}
	if records(code != 0 || !inTest) != nil && code == 0 {
		return 1
	}
	return code
}

// testName returns n.Name(); ok is false for a nil *testing.T (a helper the
// tests call with nil), whose Name panics.
func testName(n interface{ Name() string }) (name string, ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	return n.Name(), true
}

// Recover is deferred at the start of a test and of a function literal
// given to t.Run, with Runner's report of whether testing's runner called
// the function (a helper's caller can recover its panic). In a mutant's run
// (GOMUTATOR_ENTERED, not a process the tests started), a panic leaving the
// function is noted (PanicMark) and goes on, as go test has it: it ends the
// binary before m.Run() returns and testing writes the test log out, unless
// a cleanup of the test skips it (watchFailure notes it, AbortMark), and the
// cleanup the runtime registered on the top-level test writes the test log
// out first (DyingMark). Only for a test whose cleanup watchFailure
// registered.
func Recover(t any, fromRunner bool) {
	if !fromRunner || enteredOut == nil || isChild || !panicking() {
		return
	}
	n, ok := t.(interface{ Name() string })
	if !ok {
		return
	}
	name, ok := testName(n)
	if _, watched := watching.Load(t); !ok || !watched {
		return
	}
	panicked.Store(t, struct{}{})
	dying.Store(topName(name), struct{}{})
	noteEntered(PanicMark + " " + name + "\n")
}

// writeTestLog writes testing's test log out as the binary is about to end
// at a panic (its deps' StopTestLog, which m.Run() calls as it returns), and
// has it go on, appended to its file (StartTestLog): if the binary went on,
// what it reads next is there too, and testing stops it again. It reports
// whether the file holds what the run read so far.
func writeTestLog() bool {
	f := flag.Lookup("test.testlogfile")
	if testLog == nil || f == nil || f.Value.String() == "" {
		return false
	}
	stopped := func() (err error) {
		defer func() { // no test log to stop: tests run outside m.Run()
			if recover() != nil {
				err = errors.New("no test log")
			}
		}()
		return testLog.StopTestLog()
	}()
	if stopped != nil {
		testLog.StartTestLog(io.Discard)
		return false
	}
	out, err := os.OpenFile(f.Value.String(), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		testLog.StartTestLog(io.Discard)
		return false
	}
	testLog.StartTestLog(out)
	return true
}

// panicking reports whether the deferred function that calls it runs as a
// panic leaves its frame (the runtime's panic calls it), not as the function
// returns or as runtime.Goexit ends the goroutine.
//
//go:noinline
func panicking() bool {
	var pc [1]uintptr
	if runtime.Callers(3, pc[:]) == 0 { // past Callers, panicking and its caller
		return false
	}
	f, _ := runtime.CallersFrames(pc[:]).Next()
	return f.Function == "runtime.gopanic"
}

// Runner reports whether the function that calls it was called by testing's
// runner of tests and subtests (testing.tRunner), not by a test's code.
//
//go:noinline
func Runner() bool {
	var pc [1]uintptr
	if runtime.Callers(3, pc[:]) == 0 { // past Callers, Runner and its caller
		return false
	}
	f, _ := runtime.CallersFrames(pc[:]).Next()
	return f.Function == "testing.tRunner"
}

// Ran wraps m.Run() in the test files: it writes the records so far, marked
// provisional, which Flush or Exiting replaces. A TestMain that ends another
// way (a helper outside the test files calling os.Exit) leaves them: what
// its code after m.Run() reached is missing. Outside the dry run, it notes
// the code in GOMUTATOR_ENTERED (RanMark).
func Ran(code int) int {
	mu.Lock()
	endExample()
	runs++
	mu.Unlock()
	_ = records(false) // the process ends as it would; missing records tell
	if enteredOut != nil {
		noteEntered(RanMark + " " + strconv.Itoa(code) + "\n")
	}
	return code
}

// The call of a defer or go statement in the test files takes os.Exit and
// m.Run through these (defer os.Exit(c), go m.Run(), defer
// (*testing.M).Run(m)): the wrapper runs as the function does, later than
// the statement, and no code sees it as a value. They name no type in the
// test file, which can declare its own int.

// ExitFunc wraps os.Exit: the code goes through Exiting.
func ExitFunc(exit func(int)) func(int) {
	return func(code int) { exit(Exiting(code)) }
}

// RunFunc wraps the method value m.Run: its code goes through Ran.
func RunFunc(run func() int) func() int {
	return func() int { return Ran(run()) }
}

// RunMethod wraps the method expression (*testing.M).Run.
func RunMethod[M any](run func(M) int) func(M) int {
	return func(m M) int { return Ran(run(m)) }
}

// endExample ends the last example, which nothing else does: m.Run() has
// returned. Called with mu held.
func endExample() {
	if example != "" {
		move(example, -1)
		example = ""
		recompute()
	}
}

var (
	flushMu  sync.Mutex
	flushed  bool // the final records are written: a TestMain that exits returns no more
	flushErr error
)

// records writes the dry run's records, final or provisional; once final,
// it writes no more. An error is also reported on stderr.
func records(final bool) error {
	flushMu.Lock()
	defer flushMu.Unlock()
	if flushed {
		return flushErr
	}
	flushed = final
	if !Dry || child != nil {
		return nil
	}
	if flushErr = flush(os.Getenv("GOMUTATOR_OUT"), !final); flushErr != nil {
		_, _ = os.Stderr.WriteString("gomutator: " + flushErr.Error() + "\n") // the exit code tells the same
	}
	return flushErr
}

func flush(path string, provisional bool) error {
	if path == "" {
		return errors.New("GOMUTATOR_OUT is not set")
	}
	mu.Lock()
	defer mu.Unlock()
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	// w keeps its first error, which Flush returns.
	w := bufio.NewWriter(out)
	for i, k := range keys {
		_, _ = w.WriteString("F " + strconv.Itoa(i) + " " + k + "\n")
	}
	if runs > 1 || unseen.Load() {
		// m.Run() again, or maybe unseen: the test log may miss a call's reads.
		_, _ = w.WriteString("R\n")
	}
	for _, name := range order {
		if top, ok := strings.CutSuffix(name, "/"); ok && !hadSub[top] {
			continue
		}
		_, _ = w.WriteString("T " + name + "\n")
		for _, e := range recs[name] {
			_ = w.WriteByte(e.kind)
			_, _ = w.WriteString(" " + strconv.Itoa(int(e.file)) + " " + strconv.Itoa(int(e.local)) + " " + strconv.Itoa(int(e.n)) + "\n")
		}
	}
	for i, f := range files {
		for j := range f.counts {
			if c := f.counts[j].Load(); c > 0 {
				_, _ = w.WriteString("C " + strconv.Itoa(i) + " " + strconv.Itoa(j) + " " + strconv.FormatInt(c, 10) + "\n")
			}
		}
	}
	if provisional {
		_, _ = w.WriteString("P\n")
	}
	_, _ = w.WriteString("E\n")
	if err := w.Flush(); err != nil {
		return errors.Join(err, out.Close())
	}
	return out.Close()
}
