package rtsrc

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeSys is the system Sys is given: its files are kept in memory.
type fakeSys struct {
	parent    int // the process's parent: the engine (enginePid) unless set
	files     map[string]string
	removed   []string
	exits     []int
	failOpen  bool
	failWrite bool
	interrupt int // calls of open and write that a signal interrupts first
}

// enginePid is the GOMUTATOR_ENGINE the tests start with.
const enginePid = 7

var (
	errInterrupted = fmt.Errorf("interrupted")
	errExist       = fmt.Errorf("exist")
	errFake        = fmt.Errorf("failed")
)

const fakeAppend, fakeTrunc, fakeExcl = 0x10, 0x200, 0x400

// give calls Sys as the instrumentation's call does, with functions of the
// shapes of package syscall's (a file is its path).
func (s *fakeSys) give() {
	interrupted := func() bool {
		if s.interrupt > 0 {
			s.interrupt--
			return true
		}
		return false
	}
	Sys(
		func() int { return 42 },
		func() int { return s.parent },
		func(c int) { s.exits = append(s.exits, c) },
		func(p string) error { s.removed = append(s.removed, p); delete(s.files, p); return nil },
		func(p string, flags int, perm uint32) (string, error) {
			switch {
			case interrupted():
				return "", errInterrupted
			case s.failOpen || flags&fakeAppend == 0 || perm != 0o644:
				return "", errFake
			}
			_, exists := s.files[p]
			if flags&fakeExcl != 0 && exists {
				return "", errExist
			}
			if !exists || flags&fakeTrunc != 0 {
				s.files[p] = ""
			}
			return p, nil
		},
		func(p string, b []byte) (int, error) {
			switch {
			case interrupted():
				return 0, errInterrupted
			case s.failWrite:
				return 0, errFake
			}
			s.files[p] += string(b)
			return len(b), nil
		},
		func(string) error { return nil },
		fakeAppend, fakeTrunc, fakeExcl, errInterrupted, errExist,
	)
}

// start sets the runtime up anew, as in a process started with env.
func start(t *testing.T, env ...string) *fakeSys {
	t.Helper()
	Reset(env, []string{"p.test"})
	t.Cleanup(func() { Reset(nil, nil) })
	return &fakeSys{parent: enginePid, files: map[string]string{}}
}

// TestConfigure: what the environment the process started with sets up,
// once Sys gave the system calls.
func TestConfigure(t *testing.T) {
	engine := "GOMUTATOR_ENGINE=" + strconv.Itoa(enginePid)
	s := start(t, "OTHER=1", engine, "GOMUTATOR_MODE=dry", "GOMUTATOR_OUT=/out/dry.txt", "GOMUTATOR_ACTIVE=p/a#b.go#7", "GOMUTATOR_HITLIMIT=500", "GOMUTATOR_TESTLOG=/log", "GOMUTATOR_MODE=", "GOMUTATOR_ACTIVE=p/z.go#1")
	if c := conf(); !c.dry || c.engine != enginePid || c.activeFile != "p/a#b.go" || c.activeLocal != 7 || c.hitLimit != 500 || c.out != "/out/dry.txt" || TestLog() != "/log" {
		t.Errorf("dry run: %+v", c)
	}
	s.give()
	s.give() // once
	if !Dry() || DryChild() || IsChild() || Replaced() || TestLog() != "/log" || len(s.files) != 1 || s.files["/out/dry.txt.live"] != "" {
		t.Errorf("dry run: Dry %v, DryChild %v, IsChild %v, Replaced %v, test log %q, files %v", Dry(), DryChild(), IsChild(), Replaced(), TestLog(), s.files)
	}
	// A replacement image in the same PID finds Live() already present in Sys.
	Reset([]string{engine, "GOMUTATOR_MODE=dry", "GOMUTATOR_OUT=/out/dry.txt"}, []string{"p.test"})
	s.give()
	if !Replaced() {
		t.Errorf("replacement image in dry run: Replaced() = false, want true")
	}

	// A process the tests started, known by its parent, which is not the
	// engine: it writes its records as they come, credited to the tests
	// running in its parent, and the test binary's test log is not its.
	s = start(t, engine, "GOMUTATOR_MODE=dry", "GOMUTATOR_OUT=/out/dry.txt", "GOMUTATOR_CREDIT=TestA"+CreditSep+"TestB/", "GOMUTATOR_ACTIVE=p/a.go#x", "GOMUTATOR_TESTLOG=/log")
	s.parent = 99
	if c := conf(); c.activeFile != "" || c.activeLocal != -1 || DryChild() {
		t.Errorf("a process of the dry run, before Sys: %+v, DryChild %v", c, DryChild())
	}
	early := &File{Key: "p/early.go", Mutants: 1, Scopes: 1}
	early.V(0, 1) // before Sys: kept
	s.interrupt = 3
	s.give()
	f := &File{Key: "p/p.go", Mutants: 2, Scopes: 1}
	f.V(1, 1)
	f.V(1, 1)
	f.I(1)
	f.S(0)
	if got, want := s.files["/out/dry.txt.child.42"], "T TestA\nT TestB/\nF 0 p/early.go\nH 0 0 1\nF 1 p/p.go\nH 1 1 1\nI 1 1 1\nS 1 0 1\n"; got != want {
		t.Errorf("records of the process:\n%s\nwant:\n%s", got, want)
	}
	if !DryChild() || TestLog() != "" || s.interrupt != 0 {
		t.Errorf("a process of the dry run: DryChild %v, test log %q, interruptions left %d", DryChild(), TestLog(), s.interrupt)
	}

	// One started while no test ran (a package's initialization, TestMain)
	// credits all the tests: the name that is empty.
	s = start(t, engine, "GOMUTATOR_MODE=dry", "GOMUTATOR_OUT=/out/dry.txt")
	s.parent = 99
	s.give()
	(&File{Key: "p/p.go", Mutants: 1}).V(0, 1)
	if got, want := s.files["/out/dry.txt.child.42"], "T \nF 0 p/p.go\nH 0 0 1\n"; got != want {
		t.Errorf("records of a process started outside the tests:\n%s\nwant:\n%s", got, want)
	}

	// Without a records file, the process runs on and records nothing.
	s = start(t, engine, "GOMUTATOR_MODE=dry", "GOMUTATOR_OUT=/out/dry.txt")
	s.parent = 99
	s.failOpen = true
	s.give()
	(&File{Key: "p/p.go", Mutants: 1}).V(0, 1)
	if len(s.files) != 0 || len(backlog) != 0 {
		t.Errorf("no records file: files %v, kept %v", s.files, backlog)
	}

	// Without GOMUTATOR_ENGINE (a binary someone runs by hand), no process
	// is one the tests started.
	s = start(t, "GOMUTATOR_MODE=dry", "GOMUTATOR_OUT=/out/dry.txt")
	s.parent = 99
	s.give()
	if DryChild() || len(s.files) != 0 {
		t.Errorf("no engine: DryChild %v, files %v", DryChild(), s.files)
	}
}

// TestHitLimitOfChild: the limit of the active mutant's runs ends the test
// binary, not a process its tests started, which has the variable too.
func TestHitLimitOfChild(t *testing.T) {
	for _, c := range []struct {
		parent int
		want   []int
	}{{enginePid, []int{HitLimitExit}}, {99, nil}} {
		s := start(t, "GOMUTATOR_ENGINE="+strconv.Itoa(enginePid), "GOMUTATOR_ACTIVE=p/p.go#0", "GOMUTATOR_HITLIMIT=2")
		s.parent = c.parent
		s.give()
		f := &File{Key: "p/p.go", Mutants: 1}
		for range 3 {
			f.V(0, 1)
		}
		if !slices.Equal(s.exits, c.want) {
			t.Errorf("parent %d: exits %v, want %v", c.parent, s.exits, c.want)
		}
	}
}

// TestSwitching: which mutant a site runs, and when a function runs its
// uninstrumented copy.
func TestSwitching(t *testing.T) {
	start(t, "GOMUTATOR_ACTIVE=p/p.go#5")
	f := &File{Key: "p/p.go", Mutants: 10}
	other := &File{Key: "p/q.go", Mutants: 10}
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
	// Outside the dry run, nothing is recorded.
	f.I(5)
	f.S(0)
	if len(Files()) != 0 || len(backlog) != 0 || len(pending) != 0 {
		t.Errorf("recorded outside the dry run: files %v, %v, %v", Files(), backlog, pending)
	}
	start(t, "GOMUTATOR_ACTIVE=p/p.go#5", "GOMUTATOR_NOTWIN=1")
	if (&File{Key: "p/p.go", Mutants: 10}).Off(0, 1) {
		t.Error("copies off: Off")
	}
	start(t, "GOMUTATOR_ACTIVE=p/p.go#5", "GOMUTATOR_MODE=dry")
	if (&File{Key: "p/p.go", Mutants: 10}).Off(0, 1) {
		t.Error("dry run: Off")
	}
}

// TestHitLimit: the active mutant stops the binary once it ran past the
// limit: through the host, or with Sys's exit before there is one.
func TestHitLimit(t *testing.T) {
	s := start(t, "GOMUTATOR_ACTIVE=p/p.go#0", "GOMUTATOR_HITLIMIT=3")
	f := &File{Key: "p/p.go", Mutants: 1}
	for range 4 {
		f.V(0, 1) // no way to exit yet
	}
	s.give()
	f.V(0, 1)
	if !slices.Equal(s.exits, []int{HitLimitExit}) {
		t.Errorf("past the limit: exits %v", s.exits)
	}
	hits := 0
	SetHost(&Host{HitLimit: func() { hits++ }})
	f.V(0, 1)
	if hits != 1 || len(s.exits) != 1 {
		t.Errorf("with the host: %d, exits %v", hits, s.exits)
	}

	s = start(t, "GOMUTATOR_ACTIVE=p/p.go#0")
	s.give()
	f = &File{Key: "p/p.go", Mutants: 1}
	for range 10 {
		f.V(0, 1)
	}
	if len(s.exits) != 0 {
		t.Errorf("exit %v without a limit", s.exits)
	}
}

// TestDryRecords: the dry run records a hit, an infection and a scope once
// for the tests that run (an epoch), and counts the hits. What it records
// before the host is there (the packages initialized first) is kept for it.
func TestDryRecords(t *testing.T) {
	s := start(t, "GOMUTATOR_MODE=dry")
	f := &File{Key: "p/p.go", Mutants: 3, Scopes: 2}
	f.V(0, 2)
	f.V(0, 2)
	s.give() // the system calls alone take nothing
	f.S(1)
	var got []string
	if !SetHost(&Host{Add: func(kind byte, file int32, local, n int) {
		got = append(got, fmt.Sprintf("%c %d %d %d", kind, file, local, n))
	}}) || SetHost(&Host{}) {
		t.Error("the host connects once")
	}
	g := &File{Key: "p/q.go", Mutants: 1, Scopes: 1}
	g.I(0)
	g.I(0)
	f.S(1)
	NextEpoch()
	f.S(1)
	f.V(0, 2)
	if want := []string{"H 0 0 2", "S 0 1 1", "I 1 0 1", "S 0 1 1", "H 0 0 2"}; !slices.Equal(got, want) {
		t.Errorf("records %q, want %q", got, want)
	}
	if fs := Files(); len(fs) != 2 || fs[0] != f || fs[1] != g || f.Count(0) != 3 || f.Count(1) != 0 {
		t.Errorf("files %v, counts %d %d", fs, f.Count(0), f.Count(1))
	}
}

// TestEntered: outside the dry run, with GOMUTATOR_ENTERED, the functions a
// process enters are appended to the file as they are, once each, whatever
// the file names hold. Those entered before Sys gave the system calls (the
// packages initialized first) are written then, after ChildMark in a
// process the tests started.
func TestEntered(t *testing.T) {
	s := start(t, "GOMUTATOR_ENTERED=/e")
	f := &File{Key: "p/a b.go", Mutants: 1, Scopes: 3}
	f.S(1)
	f.S(1)
	if Entered() || len(s.files) != 0 {
		t.Errorf("before Sys: %v, %v", Entered(), s.files)
	}
	s.give()
	if !Entered() || IsChild() || s.files["/e"] != "p/a b.go 1\n" {
		t.Errorf("the test binary: %v, entered %q", Entered(), s.files["/e"])
	}
	f.S(1)
	f.S(2)
	Note("ran 0\n")
	if got := s.files["/e"]; got != "p/a b.go 1\np/a b.go 2\nran 0\n" || Notes() != 3 {
		t.Errorf("entered %q, %d lines", got, Notes())
	}

	// A process the tests started (its parent is not the engine) writes
	// ChildMark first: its reads are not in its parent's test log.
	s = start(t, "GOMUTATOR_ENTERED=/e", "GOMUTATOR_ENGINE="+strconv.Itoa(enginePid))
	s.parent = 99
	(&File{Key: "p/a.go", Scopes: 1}).S(0)
	s.give()
	if got := s.files["/e"]; got != ChildMark+"\np/a.go 0\n" || !IsChild() || Notes() != 2 {
		t.Errorf("a process it started: entered %q, IsChild %v, %d lines", got, IsChild(), Notes())
	}

	// Without GOMUTATOR_ENTERED, nothing.
	s = start(t)
	g := &File{Key: "p/r.go", Scopes: 1}
	g.S(0)
	s.give()
	Note("ran 0\n")
	if g.st.Load().entered != nil || len(s.files) != 0 || len(pending) != 0 {
		t.Errorf("recording without GOMUTATOR_ENTERED: %v", s.files)
	}
}

// TestEnteredLost: a process that cannot open GOMUTATOR_ENTERED (made by the
// process that started it) or write to it removes it: the engine takes a
// missing file for records it lacks.
func TestEnteredLost(t *testing.T) {
	s := start(t, "GOMUTATOR_ENTERED=/e", "GOMUTATOR_ENGINE="+strconv.Itoa(enginePid))
	s.parent = 99
	s.failOpen = true
	(&File{Key: "p/a.go", Scopes: 2}).S(0)
	s.give()
	(&File{Key: "p/a.go", Scopes: 2}).S(1)
	Note("ran 0\n")
	if Entered() || !slices.Equal(s.removed, []string{"/e"}) || len(s.files) != 0 || len(pending) != 0 {
		t.Errorf("cannot open: Entered %v, removed %v, files %v, kept %v", Entered(), s.removed, s.files, pending)
	}

	s = start(t, "GOMUTATOR_ENTERED=/e")
	s.give()
	s.failWrite = true
	(&File{Key: "p/b.go", Scopes: 1}).S(0)
	if _, ok := s.files["/e"]; ok || !slices.Equal(s.removed, []string{"/e"}) {
		t.Errorf("cannot write: files %v, removed %v", s.files, s.removed)
	}
}

// TestUnseen: Unseen is noted in GOMUTATOR_ENTERED at once, and once.
func TestUnseen(t *testing.T) {
	s := start(t, "GOMUTATOR_ENTERED=/e")
	Unseen() // an init of a test file: before Sys
	s.give()
	Unseen()
	NoteUnseen()
	if got := s.files["/e"]; got != UnseenMark+"\n" || !IsUnseen() {
		t.Errorf("entered %q, IsUnseen %v", got, IsUnseen())
	}
	s = start(t, "GOMUTATOR_ENTERED=/e")
	s.give()
	NoteUnseen()
	if got := s.files["/e"]; got != "" || IsUnseen() {
		t.Errorf("not unseen: entered %q", got)
	}
}

// TestWithoutHost: the functions the test files call do nothing before the
// host is connected.
func TestWithoutHost(t *testing.T) {
	start(t)
	Enter(t)
	Pause(t)
	EnterName("ExampleA")
	Main(nil, true)
	Flush(true)
	func() { defer Recover(t, true) }()
	if Driver() || Runner() || Exiting(3) != 3 || Ran(4) != 4 {
		t.Error("without the host")
	}
	var codes []int
	SetHost(&Host{Exiting: func(c int) int { return c + 1 }, Ran: func(c int) int { return c + 10 }})
	ExitFunc(func(c int) { codes = append(codes, c) })(1)
	codes = append(codes, RunFunc(func() int { return 2 })(), RunMethod(func(m int) int { return m })(3))
	if !slices.Equal(codes, []int{2, 12, 13}) {
		t.Errorf("wrapped calls: %v", codes)
	}
}

// TestParWrappers: ParFunc and ParMethod pause and enter the test around the
// t.Parallel they wrap, as the instrumentation does around the statement
// t.Parallel(); a value that is no func() comes back as it is.
func TestParWrappers(t *testing.T) {
	start(t)
	var got []string
	note := func(what string) func(any) {
		return func(x any) { got = append(got, fmt.Sprint(what, " ", x)) }
	}
	SetHost(&Host{Pause: note("pause"), Enter: note("enter")})
	ParFunc(func() { got = append(got, "parallel") }, "t1")()
	ParMethod(func(x string) { got = append(got, "parallel "+x) })("t2")
	type named func()
	n := ParFunc(named(func() { got = append(got, "named") }), "t3")
	n()
	if v := ParFunc(true, "t4"); !v {
		t.Error("a bool came back changed")
	}
	if want := []string{"pause t1", "parallel", "enter t1", "pause t2", "parallel t2", "enter t2", "named"}; !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
}

// TestRecover: Recover recovers the panic the host says is to be noted,
// gives it its value and raises it again; any other goes on untouched.
func TestRecover(t *testing.T) {
	start(t)
	var noted []any
	note := true
	SetHost(&Host{
		Panicking: func(t any) any {
			if !note {
				return nil
			}
			return t
		},
		Panicked: func(p, v any) { noted = append(noted, p, v) },
	})
	panics := func(fromRunner bool) (r any) {
		defer func() { r = recover() }()
		defer Recover("TestA", fromRunner)
		panic("boom")
	}
	if got := panics(true); got != "boom" || !slices.Equal(noted, []any{"TestA", "boom"}) {
		t.Errorf("the panic went on as %v, noted %v", got, noted)
	}
	noted = nil
	if got := panics(false); got != "boom" || noted != nil {
		t.Errorf("a helper's panic: %v, noted %v", got, noted)
	}
	note = false
	if got := panics(true); got != "boom" || noted != nil {
		t.Errorf("a panic not to be noted: %v, noted %v", got, noted)
	}
}

func TestNumbers(t *testing.T) {
	for _, n := range []int64{0, 7, -7, 1234567890123, -9223372036854775808, 9223372036854775807} {
		if got := itoa(n); got != strconv.FormatInt(n, 10) {
			t.Errorf("itoa(%d) = %q", n, got)
		}
	}
	for _, s := range []string{"0", "7", "-7", "+7", "007", "", "-", "x", "7x", " 7", "1234567890123"} {
		want, err := strconv.ParseInt(s, 10, 64)
		if got, ok := atoi(s); ok != (err == nil) || got != want {
			t.Errorf("atoi(%q) = %d, %v; want %d, %v", s, got, ok, want, err)
		}
	}
	for _, s := range []string{"", "a", "a\x1fb", "\x1f", "a\x1f\x1fb\x1f"} {
		if got, want := split(s, CreditSep), strings.Split(s, CreditSep); !slices.Equal(got, want) {
			t.Errorf("split(%q) = %q, want %q", s, got, want)
		}
	}
}

// TestImports: the runtime imports nothing that has, or whose imports
// have, something to initialize, and the host what HostImports says: the
// engine has the package that imports it import them already.
func TestImports(t *testing.T) {
	imports := func(src string) []string {
		f, err := parser.ParseFile(token.NewFileSet(), "", src, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		var paths []string
		for _, s := range f.Imports {
			p, _ := strconv.Unquote(s.Path.Value)
			paths = append(paths, p)
		}
		slices.Sort(paths)
		return paths
	}
	if got := imports(Source()); !slices.Equal(got, []string{"sync/atomic", "unsafe"}) {
		t.Errorf("the runtime imports %q", got)
	}
	want := append(slices.Clone(HostImports), "m/"+PackageName)
	slices.Sort(want)
	var got []string
	for _, src := range HostFiles("m/" + PackageName) { // on any system
		got = append(got, imports(src)...)
	}
	slices.Sort(got)
	if got = slices.Compact(got); !slices.Equal(got, want) {
		t.Errorf("the host imports %q, HostImports is %q", got, HostImports)
	}
	// A test package that imports fmt or testing imports them all: the
	// engine refuses the ones that do not.
	for _, of := range []string{"fmt", "testing"} {
		out, err := exec.Command("go", "list", "-deps", of).Output()
		if err != nil {
			t.Fatal(err)
		}
		deps := strings.Fields(string(out))
		for _, p := range HostImports {
			if !slices.Contains(deps, p) {
				t.Errorf("%s does not import %s, which the host imports", of, p)
			}
		}
	}
}

// TestNoInitTask: the build has nothing to initialize for the runtime, nor
// for a package that only declares a file's variable and calls the
// runtime: importing the runtime, and being instrumented, adds no package
// to the ones the linker orders the initialization of. With the call of Sys
// a package has something to initialize: only one that imports syscall
// already gets it, which has anyway.
func TestNoInitTask(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a program")
	}
	dir := t.TempDir()
	write := func(name, src string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module m\n\ngo 1.27\n")
	write(PackageName+"/rt.go", Source())
	write("p/p.go", `package p

import rt "m/`+PackageName+`"

var f = rt.File{Key: "p/p.go", Mutants: 1, Scopes: 1}

func F() error {
	f.S(0)
	if rt.Dry() || f.Off(0, 1) || f.V(0, 1) == 1 {
		return rt.Err
	}
	f.I(0)
	return nil
}
`)
	write("main.go", `package main

import "m/p"

func main() {
	if p.F() == nil {
		panic("the mutant GOMUTATOR_ACTIVE names is not active")
	}
}
`)
	bin := filepath.Join(dir, "m.bin")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = dir
	build.Env = append(os.Environ(), "GOFLAGS=", "GOWORK=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	out, err := exec.Command("go", "tool", "nm", bin).Output()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), " runtime..inittask") {
		t.Fatalf("no runtime..inittask among the symbols: is that still their name?")
	}
	for _, pkg := range []string{"m/" + PackageName, "m/p"} {
		if strings.Contains(string(out), " "+pkg+"..inittask") {
			t.Errorf("%s has something to initialize", pkg)
		}
	}
	// The mutant is known from the environment the process started with,
	// in a program that imports neither os nor syscall.
	run := exec.Command(bin)
	run.Env = append(os.Environ(), "GOMUTATOR_MODE=", "GOMUTATOR_ACTIVE=p/p.go#0", "GOMUTATOR_NOTWIN=1")
	if out, err := run.CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestFileForConcurrent(t *testing.T) {
	start(t, "GOMUTATOR_MODE=dry", "GOMUTATOR_OUT=/out/dry.txt")
	const workers = 32
	got := make([]*File, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := range workers {
		go func(i int) {
			defer wg.Done()
			got[i] = FileFor("cmd/tool/main.go", 4, 2)
		}(i)
	}
	wg.Wait()
	if got[0] == nil || got[0].Key != "cmd/tool/main.go" || got[0].Mutants != 4 || got[0].Scopes != 2 {
		t.Fatalf("unexpected File: %+v", got[0])
	}
	for i := 1; i < workers; i++ {
		if got[i] != got[0] {
			t.Fatalf("worker %d got distinct *File", i)
		}
	}
}

func TestFileForManyKeysAndChildOutFallback(t *testing.T) {
	// Sharded FileFor across 1024 distinct keys stays consistent and unique.
	start(t, "GOMUTATOR_MODE=dry", "GOMUTATOR_OUT=/out/dry.txt")
	want := make([]*File, 1024)
	for i := range want {
		k := "cmd/tool/f" + strconv.Itoa(i) + ".go"
		want[i] = FileFor(k, 2, 1)
	}
	for i, w := range want {
		k := "cmd/tool/f" + strconv.Itoa(i) + ".go"
		if got := FileFor(k, 2, 1); got != w {
			t.Fatalf("key %s: got %p, want %p", k, got, w)
		}
	}

	// Dropped-UID child fallback: when GOMUTATOR_OUT.child.<pid> cannot be
	// opened, SysWith falls back to GOMUTATOR_CHILD_OUT.child.<pid> and
	// Reset closes the open handle.
	closed := 0
	Reset([]string{
		"GOMUTATOR_ENGINE=" + strconv.Itoa(enginePid),
		"GOMUTATOR_MODE=dry",
		"GOMUTATOR_OUT=/ro/dry.txt",
		"GOMUTATOR_CHILD_OUT=/tmp/dry/c",
		"GOMUTATOR_CREDIT=TestA",
	}, []string{"tool"})
	t.Cleanup(func() { Reset(nil, nil) })
	written := map[string]string{}
	SysWith(
		func() int { return 99 },
		func() int { return enginePid + 1 },
		func(int) {},
		func(string) error { return nil },
		func(path string, _ bool) (func([]byte) bool, func(), bool) {
			if strings.HasPrefix(path, "/ro/") {
				return nil, nil, false
			}
			return func(b []byte) bool { written[path] += string(b); return true }, func() { closed++ }, true
		},
		func(string) bool { return false },
	)
	f := FileFor("cmd/tool/main.go", 1, 1)
	f.V(0, 1)
	if got := written["/tmp/dry/c.child.99"]; !strings.Contains(got, "T TestA\n") || !strings.Contains(got, "F 0 cmd/tool/main.go\n") || !strings.Contains(got, "H 0 0 1\n") {
		t.Errorf("fallback child records = %q", got)
	}
	Reset(nil, nil)
	if closed != 1 {
		t.Errorf("closed = %d, want 1", closed)
	}
}
