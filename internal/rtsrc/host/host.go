// Package host is the part of the runtime that follows the tests of a test
// binary: which run, which fail or end at a panic, what the dry run credits
// to each, and the records it writes. The instrumented test files call it
// through the runtime (rtsrc), which it connects itself to (install).
//
// Unlike the runtime, it imports os, reflect and more, so the package that
// imports it waits for their initialization. Its source is embedded and
// written into the target module through the build overlay, in a directory
// of the tested package or beside it, and a test file the engine adds to
// one of the package's test packages imports it. That changes nothing in
// the order Go initializes the other packages in (the engine's placeHost,
// and spec/GomutatorSpec/InitOrder.lean):
//
//   - an external test package is imported by the test binary's main only: a
//     new one, and the host with it, come where they like among the others;
//   - a test package that exists already imports all this package does
//     (TestImports keeps them among fmt's, and among testing's), or the
//     engine refuses;
//   - no package of the binary is between that test package and this one in
//     the linker's order, of the names of their init tasks (the engine
//     picks the directory so, or refuses): once its imports are
//     initialized, this package is taken where the one that waits for it
//     was, and that one right after it.
package host

import (
	"errors"
	"io"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	rt "github.com/Koki-Taniguchi/gomutator/internal/rtsrc"
)

var (
	mu    sync.Mutex
	order []string
	recs  = map[string][]entry{}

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
	// How long each top-level test, first-level subtest and example ran, not
	// paused: the dry run has no -test.v to print them (testing.Verbose()
	// would hold, in the dry run only).
	durs         = map[string]time.Duration{}
	exampleSince time.Time
	// clocks times the top-level tests and the first-level subtests that
	// run: one runs while a test of its tree does, itself or a subtest of
	// it at any depth (timed). Not while paused in t.Parallel, and not from
	// the return of a test's function to the end of the subtests it then
	// waits for (returned): testing runs other tests meanwhile, which have
	// their own time.
	clocks = map[string]*clock{}
	// The top-level tests that failed, as testing has it when they end: the
	// dry run's output can hold lines that look like testing's, printed by
	// a test.
	fails []string

	watching      sync.Map     // the tests whose failure is noted (watchFailure), until they end
	watchingCount atomic.Int64 // number of live entries in watching
	panicked      sync.Map     // the tests a panic left (Recover), until they end
	dying         sync.Map     // top-level test name -> slash depth of a safe panic (Recover)
	// testLog is testing's test log (its deps: Main), which writeTestLog and
	// post-m.Run() logging use.
	testLog interface {
		StartTestLog(io.Writer)
		StopTestLog() error
	}
	testImportPath string         // m.deps.ImportPath() from Main, to tell m.Run()'s tests from testing.RunTests
	testLogPath    string         // fixed at install from GOMUTATOR_TESTLOG or the arguments the process started with, never via flag.Lookup
	mainG          int            // goroutine count at Main (before m.Run())
	seenTestRoot   atomic.Uintptr // root *testing.common of m.Run()'s runTests
	seenFuzzRoot   atomic.Uintptr // root *testing.common of m.Run()'s runFuzzTests
	postMu         sync.Mutex
	postBuf        buffer
	postActive     bool
	postLogFailed  atomic.Bool
	replaced       bool // another program was this process before this one (install)

	exit = os.Exit // a variable for the tests
)

// buffer keeps what testing's test log writes after m.Run().
type buffer struct{ b []byte }

func (w *buffer) Write(p []byte) (int, error) {
	w.b = append(w.b, p...)
	return len(p), nil
}

// install gives the runtime the system calls, if no instrumented package
// did, and connects the host to it: once in a binary.
func install() {
	rt.SysWith(os.Getpid, os.Getppid, os.Exit, os.Remove, func(path string, trunc bool) (func([]byte) bool, bool) {
		flag := os.O_CREATE | os.O_WRONLY | os.O_APPEND
		if trunc {
			flag |= os.O_TRUNC
		}
		f, err := os.OpenFile(path, flag, 0o644)
		if err != nil {
			return nil, false
		}
		return func(b []byte) bool { _, err := f.Write(b); return err == nil }, true
	})
	if p := rt.TestLog(); p != "" {
		testLogPath = p
	} else if a := rt.Args(); len(a) > 0 { // a process can be started with none
		testLogPath = testLogFromArgs(a[1:])
	}
	// The first program of a process the engine started makes the file;
	// one that finds it there took the place of another (syscall.Exec, of
	// this binary too), whose records and test log went with it.
	if p := rt.Live(); p != "" {
		if f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644); err == nil {
			_ = f.Close() // made: nothing is written to it
		} else if os.IsExist(err) {
			replaced = true
			rt.Note(rt.ImageMark + "\n") // outside the dry run, whose records say it (flush)
		}
	}
	if rt.Dry() {
		order = append(order, "")
		recs[""] = nil
	}
	rt.SetHost(&rt.Host{
		Add: add, HitLimit: hitLimit,
		Enter: Enter, Pause: Pause, EnterName: EnterName,
		Main: Main, Driver: Driver, Runner: Runner,
		Flush: Flush, Exiting: Exiting, Ran: Ran,
		Panicking: Panicking, Panicked: Panicked,
	})
}

// add credits a hit of the dry run to the tests that run.
func add(kind byte, file int32, local, n int) {
	e := entry{kind: kind, file: file, local: int32(local), n: int32(n)}
	mu.Lock()
	if len(credit) == 0 {
		recs[""] = append(recs[""], e)
	}
	for _, name := range credit {
		recs[name] = append(recs[name], e)
	}
	mu.Unlock()
}

// hitLimit ends a run whose active mutant ran more than the limit.
func hitLimit() {
	_, _ = os.Stderr.WriteString("gomutator: hit limit exceeded\n") // the exit code tells the same
	exit(rt.HitLimitExit)
}

func indexByte(s string, c byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			return i
		}
	}
	return -1
}

func cutSlash(s string) (before, after string, ok bool) {
	if i := indexByte(s, '/'); i >= 0 {
		return s[:i], s[i+1:], true
	}
	return s, "", false
}

func hasPrefix(s, prefix string) bool { return len(s) >= len(prefix) && s[:len(prefix)] == prefix }

func cutPrefix(s, prefix string) (string, bool) {
	if hasPrefix(s, prefix) {
		return s[len(prefix):], true
	}
	return s, false
}

func join(elems []string, sep string) string {
	var b []byte
	for i, e := range elems {
		if i > 0 {
			b = append(b, sep...)
		}
		b = append(b, e...)
	}
	return string(b)
}

type tstate struct {
	name   string
	sub    string // the first-level subtest t belongs to, "" for a top-level test
	full   string // t's name
	top    bool
	first  bool // t is a first-level subtest
	active bool
	paused bool // in t.Parallel, until testing resumes it
	timing bool // t counts in its test's time (timed)
	ended  bool // its function returned, and it waits for subtests of it (returned)
	baseG  int
}

type clock struct {
	n     int       // tests of the tree that run
	since time.Time // since when one does
}

// timed has st count, or count no more, as running in its top-level test's
// time and in its first-level subtest's. Called with mu held.
func (st *tstate) timed(on bool) {
	if st.timing == on {
		return
	}
	st.timing = on
	for _, name := range [2]string{st.name, st.sub} {
		if name == "" {
			continue
		}
		c := clocks[name]
		if c == nil {
			c = &clock{}
			clocks[name] = c
		}
		if on {
			if c.n++; c.n == 1 {
				c.since = time.Now()
			}
		} else if c.n--; c.n == 0 {
			durs[name] += time.Since(c.since)
			delete(clocks, name)
		}
	}
}

// parent returns the state of the test st's is a subtest of: the one with
// the longest name that st's goes on from, after a slash. Called with mu
// held.
func parent(st *tstate) *tstate {
	var p *tstate
	for _, q := range states {
		if q != st && hasPrefix(st.full, q.full+"/") && (p == nil || len(q.full) > len(p.full)) {
			p = q
		}
	}
	return p
}

// waits reports whether subtests of st's test are yet to end. Called with mu
// held.
func waits(st *tstate) bool {
	for _, q := range states {
		if q != st && hasPrefix(q.full, st.full+"/") {
			return true
		}
	}
	return false
}

// returned is called as the function of the test t returns to testing's
// runner (Panicking), in the dry run. With subtests of it yet to end (they
// called t.Parallel, and testing resumes them after this), t waits for
// them, and testing can run other tests first: its time stops here, until
// the last of them ends and its cleanups run (leave).
func returned(t any) {
	mu.Lock()
	defer mu.Unlock()
	if st := states[t]; st != nil && !st.ended && waits(st) {
		st.ended = true
		st.timed(false)
	}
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

// testLogFromArgs parses -test.testlogfile from raw argv without invoking
// flag.Lookup (which could call a user-wrapped flag.Value.String()).
func testLogFromArgs(args []string) string {
	var path string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if v, ok := cutPrefix(a, "--"); ok {
			a = v
		} else if v, ok := cutPrefix(a, "-"); ok {
			a = v
		}
		if a == "test.testlogfile" && i+1 < len(args) {
			path = args[i+1]
			i++
		} else if v, ok := cutPrefix(a, "test.testlogfile="); ok {
			path = v
		}
	}
	return path
}

// noteEnd flushes any post-m.Run() test log reads and writes EndMark as the
// process ends.
func noteEnd() {
	ok := flushPostLog()
	if !ok {
		postLogFailed.Store(true)
	}
	if rt.Entered() {
		if !ok {
			rt.Note(rt.NoLogMark + "\n")
		}
		rt.NoteUnseen()
		if startedKids() {
			rt.Note(rt.KidsMark + "\n")
		}
		rt.Note(rt.EndMark + " " + strconv.FormatInt(rt.Notes(), 10) + "\n")
	}
}

// Enter marks the start (or the resumption after t.Parallel) of the test t,
// a *testing.T or *testing.F. Hits are attributed to t's top-level test.
func Enter(t any) {
	if !rt.Dry() {
		watchFailure(t)
		return
	}
	if rt.DryChild() {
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
	if own, root, isFuzz, _ := fromMainRun(t); own {
		noteRoot(root, isFuzz)
	}
	mu.Lock()
	defer mu.Unlock()
	st := states[t]
	if st == nil {
		st = &tstate{name: topName(full), sub: subName(full), full: full, top: indexByte(full, '/') < 0}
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
	if st.paused {
		// testing resumes it once its parent's function has returned: if
		// nothing said so (a function that is no test's or t.Run's
		// literal has no Recover), the parent waits from here at least.
		st.paused = false
		if p := parent(st); p != nil && !p.ended {
			p.ended = true
			p.timed(false)
		}
	}
	st.timed(true)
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
	if !rt.Entered() || rt.IsChild() {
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
	own, root, isFuzz, _ := fromMainRun(t)
	if !own {
		return
	}
	noteRoot(root, isFuzz)
	if _, seen := watching.LoadOrStore(t, true); seen {
		return
	}
	watchingCount.Add(1)
	ft.Cleanup(func() {
		// The test ends: kept no longer, it goes as without gomutator.
		if _, loaded := watching.LoadAndDelete(t); loaded {
			watchingCount.Add(-1)
		}
		_, wasPanicked := panicked.LoadAndDelete(t)
		if wasPanicked && ft.Skipped() {
			rt.Note(rt.AbortMark + " " + name + "\n")
			dying.Delete(topName(name))
		} else if ft.Skipped() {
			dying.Delete(topName(name))
		}
		if ft.Failed() {
			rt.Note(rt.FailMark + " " + name + "\n")
		}
		if depth, ok := dying.Load(name); ok && !ft.Skipped() && !inCleanupPanic() && !rt.IsUnseen() && watchingCount.Load() == 0 && mainG == 1 && runtime.NumGoroutine() <= 2+depth.(int) && writeTestLog() { // name is a top-level test's
			rt.Note(rt.DyingMark + "\n")
		}
	})
}

// fromMainRun reports whether t is a test or fuzz target launched by m.Run()
// (rather than by user code calling testing.RunTests or testing.Main), along
// with the address of its runTests/runFuzzTests root common struct, whether
// it belongs to a fuzz target, and its exact subtest nesting depth (counting
// common.parent hops rather than '/' in Name(), since t.Run("a/b", ...) has
// a slash in a single subtest level).
func fromMainRun(t any) (own bool, root uintptr, isFuzz bool, depth int) {
	v := reflect.ValueOf(t)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return true, 0, false, 0
	}
	s := v.Elem()
	if s.FieldByName("fstate").IsValid() { // *testing.F
		isFuzz = true
	}
	c := s.FieldByName("common")
	if !c.IsValid() || c.Kind() != reflect.Struct {
		return true, 0, false, 0 // a test fake
	}
	hops := 0
	for {
		if f := c.FieldByName("inFuzzFn"); f.IsValid() && f.Kind() == reflect.Bool && f.Bool() {
			isFuzz = true
		}
		p := c.FieldByName("parent")
		if !p.IsValid() || p.Kind() != reflect.Pointer || p.IsNil() {
			break
		}
		hops++
		c = p.Elem()
	}
	if hops > 1 {
		depth = hops - 1
	}
	if c.CanAddr() {
		root = c.Addr().Pointer()
	}
	if isFuzz || testImportPath == "" {
		return true, root, isFuzz, depth
	}
	ip := c.FieldByName("importPath")
	if !ip.IsValid() || ip.Kind() != reflect.String {
		return true, root, false, depth
	}
	return ip.String() == testImportPath, root, false, depth
}

// noteRoot records the root common struct of a test run; seeing a second
// distinct root means runTests (or runFuzzTests) ran more than once (an
// unseen second m.Run() or testing.MainStart().Run()).
func noteRoot(root uintptr, isFuzz bool) {
	if root == 0 {
		return
	}
	slot := &seenTestRoot
	if isFuzz {
		slot = &seenFuzzRoot
	}
	if slot.Load() == 0 {
		slot.CompareAndSwap(0, root)
	}
	if slot.Load() != root {
		rt.Unseen()
	}
}

// Pause is called right before t.Parallel(): the test stops running until
// the testing package resumes it.
func Pause(t any) {
	if !rt.Dry() || rt.DryChild() {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	if st := states[t]; st != nil && st.active {
		st.active = false
		st.paused = true
		st.timed(false)
		st.run(-1)
		recompute()
	}
}

func leave(t any) {
	f, ok := t.(interface{ Failed() bool })
	failed := ok && f.Failed() // a subtest's failure is its test's too
	mu.Lock()
	st := states[t]
	if st == nil {
		mu.Unlock()
		return
	}
	if st.active {
		st.active = false
		st.run(-1)
	}
	st.timed(false)
	if st.top && failed {
		fails = append(fails, st.name)
	}
	if (st.top || st.first) && runtime.NumGoroutine() > st.baseG {
		if st.top {
			leakers[st.name] = st.baseG
		} else {
			leakers[st.sub] = st.baseG
		}
	}
	delete(states, t)
	// The parent that waited for its subtests goes on after the last of
	// them: its cleanups run, in its time.
	if p := parent(st); p != nil && p.ended && !waits(p) {
		p.ended = false
		p.timed(true)
	}
	recompute()
	flushUnseen := st.top && rt.IsUnseen()
	mu.Unlock()
	if flushUnseen && os.Getenv("GOMUTATOR_OUT") != "" {
		_ = records(false)
	}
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
	if !rt.Dry() || rt.DryChild() {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	if example != "" {
		durs[example] += time.Since(exampleSince)
		move(example, -1)
	}
	example, exampleSince = name, time.Now()
	move(name, 1)
	recompute()
}

func topName(name string) string {
	if before, _, ok := cutSlash(name); ok {
		return before
	}
	return name
}

// subName returns "Test/sub" for a subtest at any depth below Test/sub.
func subName(name string) string {
	i := indexByte(name, '/')
	if i < 0 {
		return ""
	}
	if j := indexByte(name[i+1:], '/'); j >= 0 {
		return name[:i+1+j]
	}
	return name
}

// startedKids reports whether this process started another: one that ended
// and was waited for (childUsage), or one that was not, ended or still
// running (hasChildren). Such a process says nothing itself if it links
// instrumented packages but none that calls the runtime's Sys, and what it
// read is in no test log. Which test started it is not told: the system
// tells of a process as it is waited for, by a test that need not be the
// one that started it, nor the one that read what it wrote.
func startedKids() bool { return childUsage() != (usage{}) || hasChildren() }

// recompute sets the tests that hits are credited to; called with mu held.
func recompute() {
	var c []string
	inSub := map[string]bool{}
	for name, n := range running {
		if n > 0 {
			c = append(c, name)
			if before, _, ok := cutSlash(name); ok {
				inSub[before] = true
			}
		}
	}
	for name, n := range running {
		if n > 0 && indexByte(name, '/') < 0 && !inSub[name] {
			c = append(c, name+"/")
		}
	}
	for name := range leakers {
		if running[name] <= 0 {
			c = append(c, name)
		}
	}
	slices.Sort(c)
	for _, name := range c {
		if _, ok := recs[name]; !ok {
			order = append(order, name)
			recs[name] = nil
		}
	}
	credit = c
	rt.NextEpoch()
	// The processes a test starts credit their records to it.
	// Setenv fails only for a NUL, which go test escapes in test names.
	_ = os.Setenv("GOMUTATOR_CREDIT", join(c, rt.CreditSep))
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
// gomutator adds) with its *testing.M and Driver's report: it keeps testing's
// test log (the M's deps, testdeps.TestDeps, whose methods act on the
// package's log) for writeTestLog and post-m.Run() logging, and its import
// path to tell m.Run()'s tests from testing.RunTests. Not for TestMain called
// by the tests' code.
func Main(m any, fromDriver bool) {
	if !fromDriver || (!rt.Dry() && !rt.Entered()) || rt.IsChild() {
		return
	}
	mainG = runtime.NumGoroutine()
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
	z := reflect.Zero(deps.Elem().Type()).Interface()
	if d, ok := z.(interface {
		StartTestLog(io.Writer)
		StopTestLog() error
	}); ok {
		testLog = d
	}
	if d, ok := z.(interface{ ImportPath() string }); ok {
		if ip := d.ImportPath(); ip != "" {
			testImportPath = ip
		}
	}
}

// Driver reports whether the function that calls it was called by the test
// binary's main (main.main, which go test generates), not by the tests'
// code.
//
//go:noinline
func Driver() bool {
	var pc [1]uintptr
	if runtime.Callers(4, pc[:]) == 0 { // past Callers, Driver, the runtime's Driver and its caller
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

// Panicking is called by the runtime's Recover, which is deferred at the
// start of a test and of a function literal given to t.Run where testing's
// runner called the function (a helper's caller can recover its panic), as
// the function ends. In a mutant's run (GOMUTATOR_ENTERED, not a process the
// tests started), it returns what Panicked needs if a panic leaves the
// function, which Recover then recovers and raises again, as go test has
// it: it ends the binary before m.Run() returns and testing writes the test
// log out, unless a cleanup of the test skips it (watchFailure notes it,
// AbortMark), and the cleanup the host registered on the top-level test
// writes the test log out first (DyingMark). Only for a test whose cleanup
// watchFailure registered. In the dry run, which recovers nothing, it only
// has the host know that the function ended (returned).
//
//go:noinline
func Panicking(t any) any {
	if rt.Dry() {
		// The dry run recovers no panic; the test's function ends here.
		if !rt.DryChild() {
			returned(t)
		}
		return nil
	}
	if !rt.Entered() || rt.IsChild() || !panicking() {
		return nil
	}
	own, _, _, depth := fromMainRun(t)
	if !own {
		rt.Note(rt.ForeignMark + "\n")
		return nil
	}
	n, ok := t.(interface{ Name() string })
	if !ok {
		return nil
	}
	name, ok := testName(n)
	if _, watched := watching.Load(t); !ok || !watched {
		return nil
	}
	return &panicState{t: t, name: name, depth: depth, single: singlePanic()}
}

// panicState is what Panicking found of the panic that Recover recovers.
type panicState struct {
	t      any
	name   string
	depth  int
	single bool
}

// Panicked notes the panic Panicking reported, with its value v.
func Panicked(p, v any) {
	ps := p.(*panicState)
	panicked.Store(ps.t, struct{}{})
	if ps.single && safePanicValue(v) {
		dying.Store(topName(ps.name), ps.depth)
	}
	rt.Note(rt.PanicMark + " " + ps.name + "\n")
}

// allCallers returns all program counters on the current goroutine's stack
// starting skip frames above allCallers, without truncating at a fixed depth.
func allCallers(skip int) []uintptr {
	n := 64
	for {
		pcs := make([]uintptr, n)
		got := runtime.Callers(skip+1, pcs)
		if got < n {
			return pcs[:got]
		}
		n *= 2
	}
}

// singlePanic reports whether only one runtime.gopanic frame is active on the
// current goroutine's stack (ruling out chained panics where an earlier panic
// value's Error()/String() would still run after DyingMark).
//
//go:noinline
func singlePanic() bool {
	frames := runtime.CallersFrames(allCallers(2))
	count := 0
	for {
		f, more := frames.Next()
		if f.Function == "runtime.gopanic" {
			count++
			if count > 1 {
				return false
			}
		}
		if !more {
			return count == 1
		}
	}
}

// safePanicValue reports whether Go's runtime printing v after DyingMark
// cannot invoke user code (Error or String methods outside package runtime).
func safePanicValue(v any) bool {
	if v == nil {
		return true
	}
	_, isErr := v.(error)
	_, isStr := v.(interface{ String() string })
	if !isErr && !isStr {
		return true
	}
	ty := reflect.TypeOf(v)
	return ty.PkgPath() == "runtime" || ty.Kind() == reflect.Pointer && ty.Elem().PkgPath() == "runtime"
}

// inCleanupPanic reports whether a cleanup function itself panicked on the way
// to watchFailure (i.e. runtime.gopanic appears on the stack above
// testing.tRunner), so testing will format the cleanup panic value after
// watchFailure returns.
//
//go:noinline
func inCleanupPanic() bool {
	frames := runtime.CallersFrames(allCallers(2))
	for {
		f, more := frames.Next()
		if f.Function == "runtime.gopanic" {
			return true
		}
		if hasPrefix(f.Function, "testing.tRunner") {
			return false
		}
		if !more {
			return false
		}
	}
}

// writeTestLog writes testing's test log out as the binary is about to end
// at a panic (its deps' StopTestLog, which m.Run() calls as it returns), and
// has it go on, appended to its file (StartTestLog): if the binary went on,
// what it reads next is there too, and testing stops it again. It reports
// whether the file holds what the run read so far.
func writeTestLog() bool {
	if testLog == nil || testLogPath == "" {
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
	out, err := os.OpenFile(testLogPath, os.O_WRONLY|os.O_APPEND, 0)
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
	if runtime.Callers(4, pc[:]) == 0 { // past Callers, panicking, Panicking and the runtime's Recover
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
	if runtime.Callers(4, pc[:]) == 0 { // past Callers, Runner, the runtime's Runner and its caller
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
	first := runs == 1
	mu.Unlock()
	_ = records(false) // the process ends as it would; missing records tell
	if rt.Entered() {
		rt.Note(rt.RanMark + " " + strconv.Itoa(code) + "\n")
	}
	if first && !rt.IsChild() && testLog != nil && testLogPath != "" {
		postMu.Lock()
		postBuf.b = nil
		testLog.StartTestLog(&postBuf)
		postActive = true
		postMu.Unlock()
	}
	return code
}

// flushPostLog stops post-m.Run() test logging and appends its lines to the
// startup testLogPath, only if the log file still exists and ends with a
// newline. Returns false if stopping or appending failed so the caller marks
// the run's test log incomplete (NoLogMark / R).
func flushPostLog() bool {
	postMu.Lock()
	if !postActive {
		postMu.Unlock()
		return true
	}
	postActive = false
	stopOK := true
	func() {
		defer func() {
			if recover() != nil {
				stopOK = false
			}
		}()
		if err := testLog.StopTestLog(); err != nil {
			stopOK = false
		}
	}()
	data := postBuf.b
	postBuf.b = nil
	postMu.Unlock()
	if !stopOK {
		return false
	}
	if len(data) == 0 {
		return true
	}
	if testLogPath == "" {
		return false
	}
	out, err := os.OpenFile(testLogPath, os.O_RDWR, 0)
	if err != nil {
		return false
	}
	sz, err := out.Seek(0, io.SeekEnd)
	if err != nil || sz == 0 {
		_ = out.Close()
		return false
	}
	var last [1]byte
	if _, err := out.ReadAt(last[:], sz-1); err != nil || last[0] != '\n' {
		_ = out.Close()
		return false
	}
	_, werr := out.Write(data)
	cerr := out.Close()
	return werr == nil && cerr == nil
}

// endExample ends the last example, which nothing else does: m.Run() has
// returned. Called with mu held.
func endExample() {
	if example != "" {
		durs[example] += time.Since(exampleSince)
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
	if !rt.Dry() || rt.DryChild() {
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
	var w []byte
	fs := rt.Files()
	for i, f := range fs {
		w = append(w, "F "+strconv.Itoa(i)+" "+f.Key+"\n"...)
	}
	if runs > 1 || rt.IsUnseen() || postLogFailed.Load() {
		// m.Run() again, unseen, or post-m.Run() test log append failed: the
		// test log may miss reads.
		w = append(w, "R\n"...)
	}
	if replaced {
		// The records of the program before this one are gone, and its
		// test log with them.
		w = append(w, "M\n"...)
	}
	for _, name := range order {
		if n := len(name); n > 0 && name[n-1] == '/' && !hadSub[name[:n-1]] {
			continue
		}
		w = append(w, "T "+name+"\n"...)
		for _, e := range recs[name] {
			w = append(w, e.kind)
			w = append(w, " "+strconv.Itoa(int(e.file))+" "+strconv.Itoa(int(e.local))+" "+strconv.Itoa(int(e.n))+"\n"...)
		}
	}
	for i, f := range fs {
		for j := range f.Mutants {
			if c := f.Count(j); c > 0 {
				w = append(w, "C "+strconv.Itoa(i)+" "+strconv.Itoa(j)+" "+strconv.FormatInt(c, 10)+"\n"...)
			}
		}
	}
	if startedKids() {
		w = append(w, "K\n"...)
	}
	var timed []string
	for name := range durs {
		timed = append(timed, name)
	}
	slices.Sort(timed)
	for _, name := range timed {
		w = append(w, "D "+strconv.FormatInt(int64(durs[name]), 10)+" "+name+"\n"...)
	}
	for _, name := range fails {
		w = append(w, "X "+name+"\n"...)
	}
	if provisional {
		w = append(w, "P\n"...)
	}
	w = append(w, "E\n"...)
	if _, err := out.Write(w); err != nil {
		return errors.Join(err, out.Close())
	}
	return out.Close()
}
