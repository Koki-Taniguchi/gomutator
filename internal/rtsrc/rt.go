// Package rtsrc is the runtime that instrumented sources call into.
//
// Its source is embedded (see embed.go) and written into the target module
// through the build overlay as a new package, so that every instrumented
// package and every test file of one binary share a single copy of this
// state.
//
// The package must not change the order in which Go initializes the program
// it is added to. The linker orders the packages that have something to
// initialize by their imports, and by their paths where the imports leave a
// choice: a package that imported one with initialization of its own, or
// with imports that have some, would wait for it, behind packages it came
// before. So this package imports nothing but sync/atomic and unsafe,
// declares no variable that needs code to initialize and has no init
// function: the build has no initialization task for it, and importing it
// changes nothing (TestNoInitTask). What it needs of the system it gets
// another way:
//
//   - the environment the process started with, from the runtime
//     (syscall.runtime_envs, which the runtime provides to package syscall):
//     the mutant to run is known from the first function entered, during
//     package initialization too;
//   - the system calls, from Sys: the instrumentation adds a call of it, with
//     package syscall's functions, to the packages that import syscall
//     already (directly or not), and the host does at the latest. What is
//     entered before is kept and written then;
//   - what follows the tests (their names, their failures, the records of
//     the dry run), from the host (the package in the host directory, which
//     imports os, reflect and more): a test binary imports it from its
//     external test package, which SetHost connects.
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
//	GOMUTATOR_ENGINE=<pid>  the process that started the test binary
//	GOMUTATOR_CREDIT=<tests> in a process the tests start, the tests its hits
//	                        count for
//	GOMUTATOR_CHILD_OUT=<prefix> where such a process writes its records when
//	                        it cannot write beside GOMUTATOR_OUT
//	GOMUTATOR_TESTLOG=<file> the test log (-test.testlogfile) the binary
//	                        started with (TestLog)
//	GOMUTATOR_NOTWIN=1      run no uninstrumented copies of the functions
//
// A process the tests start (a command built with go build or go run under
// the overlay, a test binary run again) is one whose parent is not
// GOMUTATOR_ENGINE: whenever it starts, during the initialization of the
// test binary too, which a variable its parent sets as it starts would be
// too late for. In the dry run it writes its records as they happen to a
// file of its own (GOMUTATOR_OUT.child.<pid>), credited to the tests that
// were running in its parent when it started (GOMUTATOR_CREDIT; all of
// them if none was). Outside it, with GOMUTATOR_ENTERED, such a process
// writes ChildMark there: what it reads is not in its parent's test log
// (-test.testlogfile). A process that links no package with a call of Sys
// (none of its instrumented packages imports syscall, and it is no test
// binary) writes nothing.
//
// A process can be replaced by another program, its number and its parent
// kept (syscall.Exec): what the first program recorded in memory is gone
// with it, and the second looks like the one the engine started. A test
// binary the engine started makes a file as it starts (Live), and one that
// finds it there says so: in the dry run's records (the host's M), or
// with ImageMark. A process the tests started appends to its records,
// which another program of its number wrote to before.
//
// A process built from the instrumented sources that starts without
// GOMUTATOR_ENGINE was given another environment than its parent's (a
// test's cmd.Env): the mutant of the run is not active in it, and nothing
// tells it where to record. It says so in the file the engine named in its
// copy of this source (complaints), and the engine stops.
package rtsrc

import (
	"sync/atomic"
	_ "unsafe" // go:linkname
)

// HitLimitExit is the exit code of a run stopped by the hit limit.
const HitLimitExit = 97

// ChildMark is the line a process the tests started writes to
// GOMUTATOR_ENTERED as it starts.
const ChildMark = "child"

// RanMark starts the line written to GOMUTATOR_ENTERED as m.Run() returns,
// before its code: whether the tests ran, whatever the process exits with
// afterwards.
const RanMark = "ran"

// EndMark starts the line a process writes to GOMUTATOR_ENTERED as it ends
// (TestMain returns to the binary's main, or an os.Exit in the test files),
// before the number of lines it wrote or tried to: with all of them there,
// and no line of another process, the file holds every function the run
// entered.
const EndMark = "end"

// PanicMark starts the line written to GOMUTATOR_ENTERED as a panic leaves a
// test or a subtest, before its name: the binary then ends, before m.Run()
// returns.
const PanicMark = "panic"

// AbortMark starts the line written as a test a panic left ends skipped: a
// cleanup of it called SkipNow or FailNow, which ends the panic, and the
// binary goes on.
const AbortMark = "abort"

// DyingMark is the line written once the test log is written out as the
// binary is about to end at a panic that left a test: every cleanup of the
// test that panicked, and of its parents but the last (the top-level
// test's, which the runtime registered first), has run.
const DyingMark = "dying"

// FailMark starts the line written to GOMUTATOR_ENTERED as a test that
// failed ends, before its name: what failed is known from the process, not
// from its output, which a test can write as it likes.
const FailMark = "fail"

// UnseenMark is the line written to GOMUTATOR_ENTERED when the test files
// may call m.Run() where Ran does not see it, or when a second test runner
// root is seen.
const UnseenMark = "unseen"

// ForeignMark is the line written when a panic leaves a test that m.Run()
// did not start (testing.RunTests, testing.Main).
const ForeignMark = "foreign"

// NoLogMark is the line a process writes to GOMUTATOR_ENTERED when flushing
// post-m.Run() test log reads fails (e.g. read-only or removed testlog file),
// so the engine never trusts an incomplete earlier prefix of the test log.
const NoLogMark = "nolog"

// KidsMark is the line a test binary writes to GOMUTATOR_ENTERED as it ends
// when it started a process, waited for or not: one that links
// instrumented packages but none that calls Sys writes no ChildMark, and
// what it read is in no test log.
const KidsMark = "kids"

// ImageMark is the line a test binary the engine started writes to
// GOMUTATOR_ENTERED as it starts when another program was this process
// before it (Live): what that one read is in no test log.
const ImageMark = "image"

// complaints is the file a process that starts without GOMUTATOR_ENGINE
// appends its number and its program's name to (SysWith): none here, the
// engine's in the copy it writes for a run (SourceFor). Its value needs no
// code to initialize.
var complaints = ""

// CreditSep separates the tests of GOMUTATOR_CREDIT.
const CreditSep = "\x1f"

// Err is the error returned by function-value mutants of error results. Its
// value needs no code to initialize.
var Err error = injected{}

type injected struct{}

func (injected) Error() string { return "gomutator: injected error" }

// runtimeEnvs returns the environment the process started with.
//
//go:linkname runtimeEnvs syscall.runtime_envs
func runtimeEnvs() []string

// runtimeArgs returns the arguments the process started with.
//
//go:linkname runtimeArgs os.runtime_args
func runtimeArgs() []string

// envs and args are variables for the tests.
var (
	envs = runtimeEnvs
	args = runtimeArgs
)

// Args returns the arguments the process started with: os.Args as no code
// has changed it.
func Args() []string { return args() }

// Reset sets the runtime up anew, as in a process started with the
// environment env and the arguments arg: for the tests of the packages that
// use it.
func Reset(env, arg []string) {
	mu.Lock()
	defer mu.Unlock()
	envs, args = func() []string { return env }, func() []string { return arg }
	for _, cl := range closers {
		if cl != nil {
			cl()
		}
	}
	closers = nil
	cfg.Store(nil)
	files, backlog, pending, enteredLost = nil, nil, nil, false
	for i := range byKey {
		byKey[i].Store(nil)
	}
	epoch.Store(0)
	actHits.Store(0)
	notes.Store(0)
	sys.Store(nil)
	child.Store(false)
	replaced.Store(false)
	host.Store(nil)
	enteredOut.Store(nil)
	childOut.Store(nil)
	unseen.Store(false)
	unseenNoted.Store(false)
}

// config is what the environment the process started with sets up.
type config struct {
	dry         bool
	engine      int64 // GOMUTATOR_ENGINE: the parent of the test binary, not of what its tests start
	noTwin      bool  // no uninstrumented copies of the functions, for tests that see them (GOMUTATOR_NOTWIN)
	activeFile  string
	activeLocal int
	hitLimit    int64
	entered     string // GOMUTATOR_ENTERED, outside the dry run
	out         string
	childOut    string // GOMUTATOR_CHILD_OUT: fallback prefix for dry-run children that cannot write beside out
	credit      string
	testLog     string
}

var cfg atomic.Pointer[config]

func conf() *config {
	if c := cfg.Load(); c != nil {
		return c
	}
	return readConf()
}

func readConf() *config {
	env := envs()
	get := func(name string) string { // the first, as os.Getenv
		for _, e := range env {
			if len(e) > len(name) && e[len(name)] == '=' && e[:len(name)] == name {
				return e[len(name)+1:]
			}
		}
		return ""
	}
	c := &config{activeLocal: -1}
	c.dry = get("GOMUTATOR_MODE") == "dry"
	c.engine, _ = atoi(get("GOMUTATOR_ENGINE"))
	c.noTwin = get("GOMUTATOR_NOTWIN") != ""
	if a := get("GOMUTATOR_ACTIVE"); a != "" {
		for i := len(a) - 1; i >= 0; i-- {
			if a[i] == '#' {
				if n, ok := atoi(a[i+1:]); ok {
					c.activeFile, c.activeLocal = a[:i], int(n)
				}
				break
			}
		}
	}
	c.hitLimit, _ = atoi(get("GOMUTATOR_HITLIMIT")) // not for the processes the tests start (act)
	if !c.dry {
		c.entered = get("GOMUTATOR_ENTERED")
	}
	c.out = get("GOMUTATOR_OUT")
	c.childOut = get("GOMUTATOR_CHILD_OUT")
	c.credit = get("GOMUTATOR_CREDIT")
	c.testLog = get("GOMUTATOR_TESTLOG")
	cfg.CompareAndSwap(nil, c)
	return cfg.Load()
}

// Dry reports whether the process is in the dry run (coverage collection).
func Dry() bool { return conf().dry }

// child is set by Sys in a process the tests started.
var child atomic.Bool

// replaced is set by Sys when the process's Live file already existed: another
// image ran in this PID before syscall.Exec (Codex review 25, 2).
var replaced atomic.Bool

// Replaced reports whether another image already created Live() in this PID.
func Replaced() bool { return replaced.Load() }

// DryChild reports whether the process is one the tests of the dry run
// started: its records go to a file of its own as they happen, or nowhere.
func DryChild() bool { return conf().dry && child.Load() }

// IsChild reports whether, outside the dry run and with GOMUTATOR_ENTERED,
// the tests started the process.
func IsChild() bool { return conf().entered != "" && child.Load() }

// Live returns, after Sys, the file a test binary the engine started makes
// as it starts, beside what it records (the dry run's records, or
// GOMUTATOR_ENTERED): one that finds it there is not the first program of
// its process. None in a process the tests started, nor where nothing is
// recorded.
func Live() string {
	c := conf()
	switch {
	case c.engine == 0 || child.Load():
	case c.dry && c.out != "":
		return c.out + ".live"
	case c.entered != "":
		return c.entered + ".live"
	}
	return ""
}

// TestLog returns GOMUTATOR_TESTLOG as the process started, after Sys: none
// in a process the tests started, which has the variable of its parent.
func TestLog() string {
	if child.Load() {
		return ""
	}
	return conf().testLog
}

// mutex is a lock without package sync: a channel made when first locked.
type mutex struct{ ch atomic.Pointer[chan struct{}] }

func (m *mutex) Lock() {
	c := m.ch.Load()
	if c == nil {
		n := make(chan struct{}, 1)
		m.ch.CompareAndSwap(nil, &n)
		c = m.ch.Load()
	}
	*c <- struct{}{}
}

func (m *mutex) Unlock() { <-*m.ch.Load() }

type entry struct {
	kind  byte
	file  int32
	local int32
	n     int32
}

var (
	mu      mutex
	files   []*File // by index; under mu
	backlog []entry // the dry run's records until the host takes them, or the process's file; under mu
	pending []string
	epoch   atomic.Uint32 // one less than the stamps: zero needs no initialization
	actHits atomic.Int64
	notes   atomic.Int64 // the lines written to GOMUTATOR_ENTERED, or tried
	sys     atomic.Pointer[system]
	host    atomic.Pointer[Host]
	// enteredOut writes to GOMUTATOR_ENTERED, childOut to the records file
	// of a process the tests of the dry run started: set by Sys.
	enteredOut  atomic.Pointer[func([]byte) bool]
	childOut    atomic.Pointer[func([]byte) bool]
	closers     []func() // open file handles closed by Reset; under mu
	enteredLost bool     // GOMUTATOR_ENTERED could not be opened; under mu
	unseen      atomic.Bool
	unseenNoted atomic.Bool
)

// system is what Sys gives.
type system struct {
	exit   func(int)
	unlink func(string) error
}

// Sys gives the runtime the system calls it does not import, as package
// syscall has them: the process's number and its parent's, exit, the removal
// of a file, open and write with the flags to append to a file (created if
// missing) and the one that empties it first, and the error of a call a
// signal interrupted. The call the instrumentation adds names nothing but
// them: any other name there (len, bool, nil) would be the package's, which
// can declare it (in its test files too), and the code would run the
// package's. The first call sets the runtime up, as the environment the
// process started with says; the others do nothing. It returns true: the
// call initializes a variable the instrumentation declares before any other
// of the package.
func Sys[FD any](getpid, getppid func() int, exit func(int), unlink func(string) error,
	open func(string, int, uint32) (FD, error), write func(FD, []byte) (int, error), closeFd func(FD) error,
	flags, trunc, excl int, eintr, eexist error) bool {
	if sys.Load() != nil {
		return true
	}
	return SysWith(getpid, getppid, exit, unlink, func(path string, empty bool) (func([]byte) bool, func(), bool) {
		f := flags
		if empty {
			f |= trunc
		}
		for {
			fd, err := open(path, f, 0o644)
			if err == eintr {
				continue
			}
			if err != nil {
				return nil, nil, false
			}
			return func(b []byte) bool {
				for {
					n, err := write(fd, b)
					if err == eintr {
						continue
					}
					return err == nil && n == len(b)
				}
			}, func() { _ = closeFd(fd) }, true
		}
	}, func(path string) bool {
		for {
			fd, err := open(path, flags|excl, 0o644)
			if err == eintr {
				continue
			}
			if err == nil {
				_ = closeFd(fd)
				return false
			}
			return err == eexist
		}
	})
}

// SysWith is Sys with open as a function that returns one that appends to
// the file at path (created, and first emptied if empty) and reports whether
// it wrote all it was given, a close function for that handle, and excl which
// atomically creates path and reports whether it already existed: for the
// host, which has package os.
func SysWith(getpid, getppid func() int, exit func(int), unlink func(string) error,
	open func(path string, empty bool) (func([]byte) bool, func(), bool), excl func(path string) bool) bool {
	if sys.Load() != nil {
		return true
	}
	mu.Lock()
	defer mu.Unlock()
	if sys.Load() != nil {
		return true
	}
	c := conf()
	if c.engine == 0 && complaints != "" {
		// No process of a run, which all have the variable: started with
		// another environment than its parent's. If the file cannot be
		// written (another system's, a container's), nothing tells.
		if w, cl, ok := open(complaints, false); ok {
			name := ""
			if a := args(); len(a) > 0 {
				name = a[0]
			}
			w([]byte(itoa(int64(getpid())) + " " + name + "\n"))
			if cl != nil {
				cl()
			}
		}
	}
	// The tests started the process unless the engine did: the variables
	// for the test binary alone (the hit limit, the test log) are not its.
	started := c.engine != 0 && int64(getppid()) != c.engine
	child.Store(started)
	// Create or check the live marker as early as the first Sys call so an
	// init() that calls syscall.Exec before host.install() still leaves the
	// marker for the replacement image (Codex review 25, 2).
	if p := Live(); p != "" && excl != nil && excl(p) {
		replaced.Store(true)
	}
	sys.Store(&system{exit: exit, unlink: unlink}) // before the writers, whose users do not take mu
	switch {
	case c.dry && started:
		// If the file cannot be opened, or a write to it fails, the records
		// are lost: what only the process reaches looks not reached. Not
		// emptied first: another program of this process may have written
		// there (syscall.Exec), and the engine removes the files of earlier
		// runs. Fall back to GOMUTATOR_CHILD_OUT when c.out's directory is
		// not writable by this process (e.g. a dropped-UID child).
		pid := itoa(int64(getpid()))
		w, cl, ok := open(c.out+".child."+pid, false)
		if !ok && c.childOut != "" {
			w, cl, ok = open(c.childOut+".child."+pid, false)
		}
		if ok {
			closers = append(closers, cl)
			for _, name := range split(c.credit, CreditSep) { // one empty name if none: all the tests
				w([]byte("T " + name + "\n"))
			}
			for _, f := range files {
				w([]byte("F " + itoa(int64(f.st.Load().idx)) + " " + f.Key + "\n"))
			}
			for _, e := range backlog {
				w(e.line())
			}
			childOut.Store(&w)
		}
		backlog = nil
	case c.dry:
	case c.entered != "":
		// Created here: that it is missing tells the engine the process
		// did not get to record what it entered.
		w, cl, ok := open(c.entered, false)
		if !ok {
			_ = unlink(c.entered) // made by the process that started this one
			enteredLost = true
			break
		}
		closers = append(closers, cl)
		if started {
			pending = append([]string{ChildMark + "\n"}, pending...)
		}
		if replaced.Load() {
			pending = append([]string{ImageMark + "\n"}, pending...)
		}
		for _, s := range pending {
			notes.Add(1)
			if !w([]byte(s)) {
				_ = unlink(c.entered)
			}
		}
		enteredOut.Store(&w)
	}
	pending = nil
	return true
}

// Entered reports whether the process writes what it enters to
// GOMUTATOR_ENTERED.
func Entered() bool { return enteredOut.Load() != nil }

// Notes returns the number of lines written to GOMUTATOR_ENTERED, or tried.
func Notes() int64 { return notes.Load() }

// Note appends s to GOMUTATOR_ENTERED, in one write: the processes append
// to one file. If it cannot, it removes the file, which the engine then
// takes for records it lacks: they are not whole. Before Sys, the line is
// kept for it.
func Note(s string) {
	w := enteredOut.Load()
	if w == nil {
		if conf().entered == "" {
			return
		}
		mu.Lock()
		if w = enteredOut.Load(); w == nil {
			if sys.Load() == nil && !enteredLost {
				pending = append(pending, s)
			}
			mu.Unlock()
			return
		}
		mu.Unlock()
	}
	notes.Add(1)
	if !(*w)([]byte(s)) {
		_ = sys.Load().unlink(conf().entered)
	}
}

// Unseen is called as the binary starts (an init the instrumentation adds
// to a test file) when its test files may call m.Run() where Ran does not
// see the call: through a value, an interface, a struct, a copy of the
// *testing.M, another file's or package's function given it. The reads of
// such a call may be missing from the test log (another *testing.M starts it
// anew, and testing writes its header once), and testing's own count of the
// calls cannot be read while one may run: the records never pass for whole,
// the dry run's say m.Run() ran again (R), and a mutant run notes UnseenMark
// immediately so even a panic path records it. The host calls it too, when
// it sees a second test runner root.
func Unseen() {
	unseen.Store(true)
	NoteUnseen()
}

// IsUnseen reports whether Unseen was called.
func IsUnseen() bool { return unseen.Load() }

// NoteUnseen writes UnseenMark once, if Unseen was called.
func NoteUnseen() {
	if unseen.Load() && conf().entered != "" && unseenNoted.CompareAndSwap(false, true) {
		Note(UnseenMark + "\n")
	}
}

// File is the per-file state of an instrumented source file: a variable the
// instrumentation declares with the file's key and its numbers of mutants
// and of scopes, which needs no code to initialize. The rest is made as the
// file's code first runs.
type File struct {
	Key     string
	Mutants int
	Scopes  int
	st      atomic.Pointer[fileState]
}

type fileState struct {
	idx     int32
	active  int
	dry     bool
	twin    bool // the functions run their uninstrumented copies where no mutant of theirs is active
	seen    []atomic.Uint32
	inf     []atomic.Uint32
	scopes  []atomic.Uint32
	counts  []atomic.Int64
	entered []atomic.Bool // outside the dry run, with GOMUTATOR_ENTERED
}

func (f *File) state() *fileState {
	if s := f.st.Load(); s != nil {
		return s
	}
	return f.start()
}

const keyShards = 64

var byKey [keyShards]atomic.Pointer[map[string]*File]

func keyShard(key string) int {
	var h uint32 = 2166136261
	for i := 0; i < len(key); i++ {
		h ^= uint32(key[i])
		h *= 16777619
	}
	return int(h & (keyShards - 1))
}

// FileFor returns the per-file state for key, creating and initializing it
// once. Used by package main so instrumented main files declare no
// package-level variables at all (preserving InitOrder while allowing
// single-file `go run main.go` builds; Codex review 27, 1). Sharded so
// first-time registration across many files avoids quadratic map copies.
func FileFor(key string, mutants, scopes int) *File {
	shard := &byKey[keyShard(key)]
	if m := shard.Load(); m != nil {
		if f := (*m)[key]; f != nil {
			return f
		}
	}
	mu.Lock()
	defer mu.Unlock()
	var old map[string]*File
	if m := shard.Load(); m != nil {
		old = *m
		if f := old[key]; f != nil {
			return f
		}
	}
	f := &File{Key: key, Mutants: mutants, Scopes: scopes}
	f.startLocked()
	next := make(map[string]*File, len(old)+1)
	for k, v := range old {
		next[k] = v
	}
	next[key] = f
	shard.Store(&next)
	return f
}

func (f *File) start() *fileState {
	mu.Lock()
	defer mu.Unlock()
	if s := f.st.Load(); s != nil {
		return s
	}
	return f.startLocked()
}

func (f *File) startLocked() *fileState {
	c := conf()
	s := &fileState{active: -1, dry: c.dry, twin: !c.dry && !c.noTwin}
	if f.Key == c.activeFile {
		s.active = c.activeLocal
	}
	if c.dry {
		s.seen = make([]atomic.Uint32, f.Mutants)
		s.inf = make([]atomic.Uint32, f.Mutants)
		s.scopes = make([]atomic.Uint32, f.Scopes)
		s.counts = make([]atomic.Int64, f.Mutants)
		s.idx = int32(len(files))
		files = append(files, f)
		if w := childOut.Load(); w != nil {
			(*w)([]byte("F " + itoa(int64(s.idx)) + " " + f.Key + "\n"))
		}
	} else if c.entered != "" {
		s.entered = make([]atomic.Bool, f.Scopes)
	}
	f.st.Store(s)
	return s
}

// Files returns the files whose code ran in the dry run, by index.
func Files() []*File {
	mu.Lock()
	defer mu.Unlock()
	return append([]*File(nil), files...)
}

// Count returns how many times the dry run reached the site of mutant j.
func (f *File) Count(j int) int64 { return f.st.Load().counts[j].Load() }

// V returns 0 when none of the mutants b..b+n-1 is active, and k when mutant
// b+k-1 is. In the dry run it records that the current test reached them.
func (f *File) V(b, n int) int {
	s := f.state()
	if s.dry {
		s.hit(b, n)
	}
	if d := s.active - b; d >= 0 && d < n {
		return act(d + 1)
	}
	return 0
}

// Off reports whether no mutant in lo..hi-1 can be active, so that the
// function holding them runs its uninstrumented copy. Never in the dry run.
func (f *File) Off(lo, hi int) bool {
	s := f.state()
	return s.twin && (s.active < lo || s.active >= hi)
}

// I records that the current test infected mutant i (its value differs from
// the original's). Only called in the dry run.
func (f *File) I(i int) {
	s := f.state()
	if !s.dry {
		return
	}
	e := epoch.Load() + 1
	if s.inf[i].Load() == e {
		return
	}
	s.inf[i].Store(e)
	add('I', s.idx, i, 1)
}

// S records that the current test entered scope (function) i; outside the
// dry run, with GOMUTATOR_ENTERED, that the process entered it, written at
// once: a process that panics, is killed or has no TestMain (a command the
// tests run) has written what it entered.
func (f *File) S(i int) {
	s := f.state()
	if !s.dry {
		if s.entered != nil && !s.entered[i].Load() && s.entered[i].CompareAndSwap(false, true) {
			Note(f.Key + " " + itoa(int64(i)) + "\n")
		}
		return
	}
	e := epoch.Load() + 1
	if s.scopes[i].Load() == e {
		return
	}
	s.scopes[i].Store(e)
	add('S', s.idx, i, 1)
}

func (s *fileState) hit(b, n int) {
	s.counts[b].Add(1)
	e := epoch.Load() + 1
	if s.seen[b].Load() == e {
		return
	}
	s.seen[b].Store(e)
	add('H', s.idx, b, n)
}

func (e entry) line() []byte {
	return []byte(string(e.kind) + " " + itoa(int64(e.file)) + " " + itoa(int64(e.local)) + " " + itoa(int64(e.n)) + "\n")
}

// add records a hit of the dry run: in a process the tests started, in its
// file as it happens (no flush at the end of a command); else with the
// host, which credits it to the tests that run. Before either is there (the
// packages initialized first), it is kept.
func add(kind byte, file int32, local, n int) {
	e := entry{kind: kind, file: file, local: int32(local), n: int32(n)}
	mu.Lock()
	if w := childOut.Load(); w != nil {
		(*w)(e.line())
		mu.Unlock()
		return
	}
	h := host.Load()
	if h == nil {
		if !child.Load() || sys.Load() == nil {
			backlog = append(backlog, e)
		}
		mu.Unlock()
		return
	}
	mu.Unlock()
	h.Add(kind, file, local, n)
}

// NextEpoch has the dry run record again what the tests reach: the tests
// that run changed.
func NextEpoch() { epoch.Add(1) }

func act(k int) int {
	// The dry run does not count what the processes the tests start run:
	// they run without the limit.
	if lim := conf().hitLimit; lim > 0 && actHits.Add(1) > lim && !child.Load() {
		if h := host.Load(); h != nil {
			h.HitLimit()
		} else if s := sys.Load(); s != nil {
			s.exit(HitLimitExit)
		}
	}
	return k
}

// Host is what the host package does for the test files: see its functions
// of the same names.
type Host struct {
	Add       func(kind byte, file int32, local, n int)
	HitLimit  func()
	Enter     func(t any)
	Pause     func(t any)
	EnterName func(name string)
	Main      func(m any, fromDriver bool)
	Driver    func() bool
	Runner    func() bool
	Flush     func(fromDriver bool)
	Exiting   func(code int) int
	Ran       func(code int) int
	// Panicking is called by Recover as a function ends, before it recovers:
	// it returns nil unless a panic that is to be noted leaves the function.
	// Panicked then gets what it returned and the panic's value.
	Panicking func(t any) any
	Panicked  func(p, v any)
}

// SetHost connects the host, which gets the dry run's records kept so far
// (credited to no test: the packages initialized before it). The first call
// counts; it reports whether it was.
func SetHost(h *Host) bool {
	mu.Lock()
	if host.Load() != nil {
		mu.Unlock()
		return false
	}
	host.Store(h)
	kept := backlog
	backlog = nil
	mu.Unlock()
	for _, e := range kept {
		h.Add(e.kind, e.file, int(e.local), int(e.n))
	}
	return true
}

// The functions the instrumented test files call: the host's, once it is
// connected (a test binary's is before its tests run).

// Enter marks the start (or the resumption after t.Parallel) of the test t,
// a *testing.T or *testing.F.
func Enter(t any) {
	if h := host.Load(); h != nil {
		h.Enter(t)
	}
}

// Pause is called right before t.Parallel().
func Pause(t any) {
	if h := host.Load(); h != nil {
		h.Pause(t)
	}
}

// EnterName is Enter for examples.
func EnterName(name string) {
	if h := host.Load(); h != nil {
		h.EnterName(name)
	}
}

// Main is called at the start of TestMain with its *testing.M and Driver's
// report.
func Main(m any, fromDriver bool) {
	if h := host.Load(); h != nil {
		h.Main(m, fromDriver)
	}
}

// Driver reports whether the function that calls it was called by the test
// binary's main (main.main, which go test generates), not by the tests'
// code.
//
//go:noinline
func Driver() bool {
	h := host.Load()
	return h != nil && h.Driver()
}

// Runner reports whether the function that calls it was called by testing's
// runner of tests and subtests (testing.tRunner), not by a test's code.
//
//go:noinline
func Runner() bool {
	h := host.Load()
	return h != nil && h.Runner()
}

// Flush is deferred at the start of TestMain, with Driver's report.
func Flush(fromDriver bool) {
	if h := host.Load(); h != nil {
		h.Flush(fromDriver)
	}
}

// Exiting wraps the code of os.Exit in the test files.
func Exiting(code int) int {
	if h := host.Load(); h != nil {
		return h.Exiting(code)
	}
	return code
}

// Ran wraps m.Run() in the test files.
func Ran(code int) int {
	if h := host.Load(); h != nil {
		return h.Ran(code)
	}
	return code
}

// Recover is deferred at the start of a test and of a function literal
// given to t.Run, with Runner's report of whether testing's runner called
// the function (a helper's caller can recover its panic). A panic leaving
// the function is noted by the host and goes on, as go test has it. It
// recovers here: only the deferred function itself can.
//
//go:noinline
func Recover(t any, fromRunner bool) {
	h := host.Load()
	if h == nil || !fromRunner {
		return
	}
	p := h.Panicking(t)
	if p == nil {
		return
	}
	v := recover()
	defer panic(v)
	h.Panicked(p, v)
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

// ParFunc wraps the method value t.Parallel where the test files do not
// call it in a statement of its own (pause := t.Parallel; defer
// t.Parallel()): the wrapper pauses and enters the test around the call, as
// the instrumentation does around t.Parallel(). A value that is no func()
// (the name is another's in the file) is given back as it is.
func ParFunc[F any](par F, t any) F {
	f, ok := any(par).(func())
	if !ok {
		return par
	}
	w, _ := any(func() { Pause(t); f(); Enter(t) }).(F)
	return w
}

// ParMethod wraps the method expression (*testing.T).Parallel.
func ParMethod[T any](par func(T)) func(T) {
	return func(t T) { Pause(t); par(t); Enter(t) }
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	var b [20]byte
	i := len(b)
	for ; n != 0; n /= 10 {
		i--
		d := n % 10
		if d < 0 {
			d = -d
		}
		b[i] = byte('0' + d)
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// atoi parses a decimal number, with a sign or not, as strconv.ParseInt
// does but for overflow, which no value the engine sets has.
func atoi(s string) (int64, bool) {
	neg := false
	if s != "" && (s[0] == '-' || s[0] == '+') {
		neg = s[0] == '-'
		s = s[1:]
	}
	if s == "" {
		return 0, false
	}
	var n int64
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		n = n*10 + int64(s[i]-'0')
	}
	if neg {
		n = -n
	}
	return n, true
}

// split is strings.Split for a separator that is not empty.
func split(s, sep string) []string {
	var out []string
	for {
		i := 0
		for ; i+len(sep) <= len(s) && s[i:i+len(sep)] != sep; i++ {
		}
		if i+len(sep) > len(s) {
			return append(out, s)
		}
		out = append(out, s[:i])
		s = s[i+len(sep):]
	}
}
