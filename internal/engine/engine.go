// Package engine runs mutation testing on a Go module: it instruments the
// target packages once, builds one test binary per package, records per-test
// coverage in a dry run, and runs each mutant against the tests that reach it,
// reusing earlier verdicts for unchanged code.
package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Koki-Taniguchi/gomutator/internal/gitdiff"
	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
	"github.com/Koki-Taniguchi/gomutator/internal/rtsrc"
)

// Version is the tool version.
const Version = "0.1.1"

// cacheRev is in the environment key (envHash): a snapshot made with another
// starts over. Bump it with every change to the instrumentation, the runtime,
// the dry run's records, what a mutant's run records, or the fingerprints.
// Until 6, a second revision for the instrumentation and the dry run kept the
// verdicts of mutant runs across its changes, to be reused where the new
// coverage and fingerprints supported them; but changes to what a run
// records or runs (stat reads, m.Run() again, function copies) went under it
// too, and old verdicts were reused that the new version would not have made.
const cacheRev = "37" // 1 ("0.1.0"): the version in the cache key until 0.1.0; 2: verdicts hold the functions their runs entered; 3: as they are entered, and what the runs read; 4: mutants that shared a key, function hashes with semicolons; 5: complete runs known from m.Run()'s code, not from PASS/FAIL; 6: one revision for all (the instrumentation's went from 2 to 26); 7: directories read by their entries' kinds and whether they can be read, special files in testdata by their kind; 8: the files besides Go of every package, cgo files of the uninstrumented ones; 9: files with directives by their bytes, alike keys with roles, m.Run and os.Exit wrapped however called, operands on their lines, TestMain(*testing.T) a test, names by their scope, Flush provisional in a test; 10: comparable in type sets, readers named in tests, function copies in scope hashes; 11: the end mark's line break, runs with no test log blind, the killer among the selected tests, the last; 12: panics in tests recovered; 13: failures to read by their kind (errno), cgo's and the runtime's settings in the key; 14: recover by its type, strict comparability as go/types, no sites around line directives, operand roles apart from replacements; 15: //go:build lines hashed, wrappers in the runtime, m.Run counted by testing.M, tests used as helpers in the support hash; 16: failures from the runtime's records, test logs checked whole, temporary directories by worker, reads through a link and .. as named; 17: panics in tests as go test has them, recovered in a run for the records only, marks apart from file keys; 18: GOFLAGS, go.work, GOROOT and the zone as go and the tests have them, a link's stat error, tests by their declarations' files, one for a name, //go:linkname, bodies hidden by locals, Recover in parenthesized literals; 19: m.Run() unseen decided from the test files (Unseen), not testing.M's count, os.Exit and m.Run values as they are, records final only as main.main gets TestMain's return; 20: runs without -test.failfast once TestMain may have hidden a failure, tests forgotten as they end; 21: no copies of functions that call function values or methods through interfaces, nor of their callers; line directives as the compiler has them; replacements that apply; 22: no run for the records of a panic, the test log written out as go test is about to end at it (DyingMark); 23: reads of .. paths as named, chdir as stat, TMP and TEMP kept, logs go test's cache rejects not whole; killers of the selected tests from the records before m.Run() returned, examples run alone, tests run whole; 24: UnseenMark/ForeignMark/fromMainRun, post-m.Run() testlog, opaque TestMain whole without failfast, range-over-func twins, non-test //go:linkname, GOWORK path & quoted GOFLAGS, raw lineDirective, replacement typing/precedence/uses; 25: panic runs blind, omit -test.run when all tests selected, flag/os.Args/RunTests opaque, vendor content hash, shared-state & coverage-drop whole dry run, Example predecessor WholePkgs, CR/BOM linkname, deterministic temp overlay env:GOFLAGS, Windows env readHash/workerTemp; 26: ForTest test-only mutable dep hashing & scanning, explicit --worker-env=GOFLAGS read tracking & worker-dependent GOFLAGS Blind, no-space quoted GOFLAGS; 27: Main/workspace ForTest mutable dep tracking, -j 1 to -j 2 worker GOFLAGS target check, lastWorkerGoFlags override, absolute build-cache path in hashLocalDeps; 28: initialization order kept: the files' variables need no code and are declared first in the package, the runtime imports nothing (the system calls from Sys, what follows the tests in a host the external test package imports), the files a binary links from its build; 29: the signatures of functions and the order of initialization in a package's declarations, go test's main package told from one named .test by its row, the mark of several workers a field of its own, commands that cannot say they ran (no call of Sys) known from the test log, the dry run without -test.v (testing.Verbose() as in the mutant runs) with the tests' durations in its records; 30: the files' variables in a file of their own, first in every build of the package (a build for another system under the overlay); 31: the call of Sys names only what the runtime and package syscall export, in a file of its own that a build for Plan 9 leaves out and that is a command's first; a process the tests started is known by its parent (GOMUTATOR_ENGINE), the tests that started one by the host's records (K, kids): their verdicts are not reused, and they run for the mutants of the packages without the call; the files that name StartProcess are marked in the hashes; 32: the host is where the names of the init tasks keep the order, imported by the package's own tests where no external test package can; the declaration hash has the order of the package with its test files; a test's time leaves out the wait for its parallel subtests, and the records name the tests that failed (X); the declarations that use a name of the universe a test file declares are not mutated; 33: binary-wide Kids with waitid un-waited child check, same-PID exec (.live/M/ImageMark), noenv child check, test-variant Differs & Taken & IgnoredGoFiles hidden names, declsName in hashInputs, per-binary TestInitHash, unconditional syscall chain alwaysSys, go/build header fileConstraint, wide embed & host collision checks, -overlay reject, flag.Int -parallel & readsFlags dry run, no default -vet=off, t.Parallel method-value/expr ParFunc/ParMethod, whole dry baseline failures with Examples; 34: cross-package ForTest DiffersIn & typeMemo, pre-host Live() in SysWith, read-only -mod collision check including gomutatorrt, UTF-8 BOM fileHeader, same-module/stdlib alwaysSys, tag-gated ignored embed scan, direct-call-only t.Parallel wrappers, other-Unix hasChildren fallback, Unix Wait4(-1) reaper, separate unconfirmed Example baseline candidates; 35: inline zero-init File.Bind for package main single-file builds (go run main.go), workspace/vendor modules.txt mode match; 36: package main uses var-free rt.FileFor + inline Sys for exact InitOrder & single-file reachability, standalone-file Differs for multi-file main, revert broad main Kids fallback; 37: main-only standalone Differs, bounded dryName + GOMUTATOR_CHILD_OUT fallback, sharded FileFor, SysWith handle close, ReasonUnobserved for partial/kids survivors

// Config is the configuration of a run.
type Config struct {
	Dir      string   // directory inside the module (default: current)
	Patterns []string // package patterns (default: ./...)
	Jobs     int      // parallel mutant runs (default: GOMAXPROCS)
	// TestCPU is the GOMAXPROCS of each test process, the dry run's too
	// (-test.cpu), 0 for all CPUs: with Jobs, at most Jobs × TestCPU busy.
	TestCPU int
	Since   string // git ref: run and report only mutants in git diff <ref>
	// Shard and Shards split the mutants into Shards parts by their key, to
	// run and report part Shard (1..Shards) only: one CI job each.
	Shard, Shards int
	Only          []string // mutant ids (or unique prefixes) to run and report
	CacheDir      string   // default: <module root>/.gomutator
	Serial        []string // test binaries (import path patterns, "all") never run twice at once
	// SerialOn: packages (import path patterns) whose callers share a
	// resource. They are not mutated, only probed; a test binary never runs
	// two mutants at once whose tests called into them.
	SerialOn []string
	// WorkerEnv: NAME=VALUE variables for every test binary run; {worker} in
	// VALUE is replaced by the number of the worker (0..Jobs-1), so that runs
	// at the same time can name their resources apart.
	WorkerEnv []string
	Tags      string
	// Short runs the tests with -test.short: what they skip under
	// go test -short (slow, end-to-end tests) kills no mutant.
	Short           bool
	AridCallees     []string
	ExcludeMutators []string
	// MutateNoise mutates what is left out as noise by default (see
	// instrument.Options.MutateNoise).
	MutateNoise bool
	NoCache     bool
	// CacheKey is mixed into the cache key: pass what the tests depend on
	// besides the files (environment variables, services).
	CacheKey string
	Log      io.Writer
	// Report, if set, is called with the result while the run still holds
	// its cache, so that what it writes there (mutation.json) is this run's;
	// its error is the run's.
	Report func(*Result) error
}

// ErrBaseline is returned when tests fail without mutants.
var ErrBaseline = errors.New("tests fail without mutants")

// Status values follow mutation-testing-elements.
const (
	Killed       = "Killed"
	Survived     = "Survived"
	NoCoverage   = "NoCoverage"
	Timeout      = "Timeout"
	CompileError = "CompileError"
	Pending      = "Pending"
	Ignored      = "Ignored" // accepted as equivalent (AcceptedFile)
)

// ReasonNotInfected marks survivors no test reached with a value they change.
const ReasonNotInfected = "not infected"

// ReasonUnobserved marks survivors whose reach could not be observed in the
// dry run (a package without a Sys call run via child-spawning tests, or a
// partial dry run) so reports do not misclassify them as "not reached".
const ReasonUnobserved = "reach not observed"

// The reasons of a timeout: the runs went past the time limit twice, or the
// mutant ran 100 times more often than in the whole dry run.
const (
	ReasonTimeLimit = "time limit"
	ReasonHitLimit  = "hit limit"
)

// Result is the outcome of a run.
type Result struct {
	Root    string
	Module  string
	Mutants []*MutantResult
	Tests   map[string]*TestState
	Scopes  map[string]instrument.Scope
	Since   string
	Only    bool
	Shard   string // "k/n" with --shard
	Reused  int    // in-scope verdicts reused from the cache
	Ran     int    // mutants executed
	Decided int    // mutants decided from coverage without running
	// Processes is how many times a test binary was started: dry runs,
	// mutant runs and their checks.
	Processes int
	Timing    Timing
	Warnings  []string
}

// MutantResult is a mutant with its verdict.
type MutantResult struct {
	instrument.Mutant
	Status    string
	Reason    string
	KilledBy  []string
	CoveredBy []string
	InScope   bool
	Reused    bool
	Duration  float64
}

// Timing records where the time went.
type Timing struct {
	Total, List, Instrument, Build, DryRun, Mutants time.Duration
}

type pkgData struct {
	list       *listPkg
	target     bool
	probeOnly  bool // instrumented with entry probes only, not mutated
	shared     bool // a --serial-on package
	mutantless bool // its test binary links no package with mutants
	commands   bool // code its test binary links (but the standard library's) may start a process (startsProcess)
	sys        bool // it can give the runtime the system calls (givesSys): its files get the call of Sys
	files      []*FileState
	testFiles  []*instrument.TestFileResult
	tests      []*TestState
	inputHash  string
	declsName  string // the file of the files' variables (declsName)
	declHash   string
	initHash   string // instrument.InitOrderHash
	// testInitHash: the same of the package as its own test binary has it,
	// with its test files (testVariant).
	testInitHash string
	testHash     string     // of what testInitHash, hidden, taken and differs are read from
	hidden       []string   // the names of the universe that the files a build adds to its block declare (blockNames)
	hiddenUsed   []string   // those its code uses
	taken        []string   // the identifiers of those files that start as gomutator's names do (blockNames)
	differs      []string   // its declarations that mean another thing with its test files (testVariant)
	host         *hostPlace // where its host goes (placeHosts)
	// lineBreak: a file's name (from the module root) holds a line break,
	// which the runtime's records, lines naming files, cannot hold: the
	// package is left as it is.
	lineBreak bool
	// opaqueMain: TestMain is not simply os.Exit(m.Run()), m.Run() may be
	// called unseen, or the package may observe -test.run / -test.failfast or
	// run inner tests via testing.RunTests, so runs go without -test.failfast
	// and without -test.run (all tests).
	opaqueMain bool
	// noFailfast: tests or TestMain may inspect failfast, or opaqueMain is set.
	noFailfast bool
	// readsFlags: a test file of the binary, or a file of the module it
	// links, may read the test flags (instrument.ObservesTestFlags): the dry
	// run does not set -test.parallel=1 for it.
	readsFlags bool
	// sharedState: package or test files declare a package-level var or import
	// os/io/fs/syscall, so incremental dry runs run the whole binary to avoid
	// missing state set by earlier tests.
	sharedState bool
	// hasPkgVar: package or test files declare a non-blank package-level var,
	// so tests in the binary may depend on earlier tests' in-process state and
	// mutant runs execute the package's tests together in source order.
	hasPkgVar bool
}

type engine struct {
	// quiet: a target package cannot give the runtime the system calls
	// (givesSys), so a process the tests start that links instrumented
	// packages, but none that can, records nothing and does not say that it
	// ran. The module's commands are given the call (sysCommands); for the
	// others, the tests of a binary that started a process run for the
	// mutants of those packages (TestState.Kids, partialTests).
	quiet          bool
	listed         map[string]*listPkg // the packages go list named, as built for themselves (not for a test), by import path
	sysChain       map[string]bool     // import path -> the package depends on syscall in every build (alwaysSys)
	cfg            Config
	root           string
	modPath        string
	goVersion      string
	buildEnv       []string // NAME=value of buildEnv and runtimeEnv, for envHash
	goFlags        string   // GOFLAGS as go env has it: the environment's, or its configuration file's
	goTestArgs     []string // what its flags of go test give every run of a test binary (setGoTestArgs)
	modGo          string
	env            []string
	cache          string
	cacheLock      *os.File // held while the run uses cache (lockFile)
	envHash        string
	rtImport       string
	snap           *Snapshot
	next           *Snapshot
	pkgs           map[string]*pkgData // main-module packages by import path
	order          []string            // sorted import paths of pkgs
	disabled       map[string]bool     // mutant keys that failed to compile
	accepted       map[string]string   // mutant key -> why it is accepted as equivalent
	overlay        map[string]string
	result         *Result
	log            io.Writer
	scopeHash      map[string]string // scope key -> hash
	scopes         map[string]instrument.Scope
	testWords      map[string]map[string]bool // import path -> identifiers in its test files
	modOf          map[string]string          // import path of a non-main package -> its module (moduleOf)
	localDeps      []*listPkg                 // packages of modules replaced by a directory
	nonStdDeps     []*listPkg                 // all linked non-standard non-main packages (including vendor & module cache)
	goFlagsOverlay string                     // temp quoteable overlay path for GOFLAGS when cache path cannot be quoted
	testDeps       map[string][]string        // import path -> the packages linked into its test binary
	execs          map[string]bool            // the packages, as go list names them, whose code may start a process
	mayStart       [][2]string                // the module's packages that do not import os/exec, each with a file of its own: findStarts reads them
	variantDeps    map[string][]string        // a test package as go list names it ("p [p.test]", "p_test [p.test]") -> the packages it imports, directly or not
	variants       map[string]*listPkg        // the same -> its row
	extTests       map[string]bool            // the rows of go list that are external test packages ("p_test [p.test]"), built from p's test files: no package of import path p_test
	goWork         string                     // the go.work the go command uses, "" for none
	goroot         string
	modCache       string
	fileByRel      map[string]*FileState
	affected       map[string]bool   // test ids whose coverage was re-collected
	bins           map[string]string // import path -> test binary
	hits           map[string]int64  // mutant key -> dry run evaluations
	processes      atomic.Int64      // test binaries started

	reusedSet, ranSet, decidedSet  map[string]bool
	serialAll                      map[string]bool // binaries whose mutants never overlap
	mu                             sync.Mutex
	hashMu                         sync.Mutex                 // next.Hashes and hashesChanged (fileHash)
	readDirsOnce                   sync.Once                  // setReadDirs
	readRoots, readSkip, readInner []string                   // testLogReads
	readTemp                       [][]string                 // by worker, as the tests have them (setReadDirs)
	scopeKillers                   map[string]map[string]bool // scope key -> tests that killed its mutants
	sharedDirs                     map[string]bool            // package dirs of SerialOn packages
	hashesChanged                  bool
	baselines                      map[string]*baselineRun // package and filter -> run without a mutant
	twinChecks                     map[string]*twinCheck   // package and test -> did the copies fail it
	noTwin                         map[string]bool         // binaries that run without the copies
	noFailfast                     map[string]bool         // binaries whose tests observe -test.failfast
	unconfirmed                    atomic.Int64            // failing runs that passed when run again
	flaky                          map[string]bool         // the tests that failed in them (under mu)
	slowdowns                      []float64               // sorted slowdowns of passing runs against the dry run
	killed                         []bool                  // by worker: its last process was killed on timeout
	procErr                        error                   // a test binary that did not start; stops the run

	// What the engine runs outside its process: the go command in the
	// module root (execGo), test binaries (runProcess), git (gitdiff.Diff).
	// The tests pass fakes.
	goRun  func(ctx context.Context, args ...string) (stdout, stderr []byte, err error)
	runBin func(ctx context.Context, bin string, args []string, dir string, env []string, timeout time.Duration) *procResult
	diff   func(ctx context.Context, dir, ref string) (*gitdiff.Changes, error) // gitdiff.Diff
	// importer imports the packages that the packages type-checked import,
	// given the export data files go list -export named (gcImporter).
	importer func(fset *token.FileSet, exports map[string]string) types.Importer
}

// Run runs mutation testing.
func Run(ctx context.Context, cfg Config) (*Result, error) {
	return newEngine(cfg).run(ctx)
}

// newEngine returns an engine for cfg that runs the real go command and
// test binaries.
func newEngine(cfg Config) *engine {
	if cfg.Jobs <= 0 {
		cfg.Jobs = runtime.GOMAXPROCS(0)
	}
	if len(cfg.Patterns) == 0 {
		cfg.Patterns = []string{"./..."}
	}
	if cfg.Log == nil {
		cfg.Log = io.Discard
	}
	// The runtime's variables are set for each run; inherited ones (gomutator
	// run by a test under gomutator) would reach every test binary.
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return IsReservedWorkerEnv(name)
	})
	e := &engine{cfg: cfg, log: cfg.Log, env: env, overlay: map[string]string{}, disabled: map[string]bool{},
		bins: map[string]string{}, hits: map[string]int64{}, affected: map[string]bool{}, serialAll: map[string]bool{},
		noFailfast: map[string]bool{},
		runBin:     runProcess, diff: gitdiff.Diff, importer: gcImporter}
	e.goRun = e.execGo
	return e
}

func (e *engine) logf(format string, args ...any) {
	_, _ = fmt.Fprintf(e.log, "gomutator: "+format+"\n", args...) // progress only
}

// run decides the mutants and has them reported (Config.Report) while it
// holds the cache.
func (e *engine) run(ctx context.Context) (*Result, error) {
	start := time.Now()
	defer func() {
		if e.goFlagsOverlay != "" {
			_ = os.Remove(e.goFlagsOverlay)
		}
		_ = e.cacheLock.Close() // lets go of the lock (nil: none taken)
	}()
	res, err := e.decide(ctx)
	if err != nil {
		return nil, err
	}
	res.Timing.Total = time.Since(start)
	if e.cfg.Report != nil {
		err = e.cfg.Report(res)
	}
	return res, err
}

func (e *engine) decide(ctx context.Context) (*Result, error) {
	t := time.Now()
	if err := e.discover(ctx); err != nil {
		return nil, err
	}
	// Before any verdict is reused: a place of a host taken since the last
	// run stops this one as it stops the first.
	if err := e.placeHosts(ctx); err != nil {
		return nil, err
	}
	e.result = &Result{Root: e.root, Module: e.modPath, Since: e.cfg.Since, Only: len(e.cfg.Only) > 0}
	for _, ip := range e.order {
		if e.pkgs[ip].lineBreak {
			e.result.Warnings = append(e.result.Warnings, ip+": not mutated: a file name holds a line break")
		}
	}
	if e.cfg.Shards > 1 {
		e.result.Shard = fmt.Sprintf("%d/%d", e.cfg.Shard, e.cfg.Shards)
	}
	inputs, err := e.hashInputs()
	if err != nil {
		return nil, err
	}
	e.result.Timing.List = time.Since(t)

	var changes *gitdiff.Changes
	var sinceBins map[string]bool // with --since, the binaries that can reach a mutant in scope
	if e.cfg.Since != "" {
		changes, err = e.diff(ctx, e.root, e.cfg.Since)
		if err != nil {
			return nil, err
		}
		var any bool
		if sinceBins, any = e.sinceBinaries(changes); !any && len(e.cfg.Only) == 0 {
			e.logf("no Go file of the packages given changed since %s", e.cfg.Since)
			return e.result, nil
		}
	}

	// Nothing changed since the last run: report the cached verdicts.
	if e.unchanged(inputs) {
		hashes := e.next.Hashes
		e.next = e.snap
		e.restoreFromSnapshot()
		if e.cachedVerdicts(changes) {
			e.logf("no changes since the last run")
			e.collectResults(changes, nil)
			if e.hashesChanged {
				e.next.Hashes = hashes
				e.saveSnapshot()
			}
			return e.result, nil
		}
		e.next = newSnapshot()
		e.next.Env, e.next.Hashes = e.envHash, hashes
	}
	e.next.Inputs = inputs

	t = time.Now()
	if err := e.instrument(ctx); err != nil {
		return nil, err
	}
	e.result.Timing.Instrument = time.Since(t)

	affected := e.affectedTests()
	if sinceBins != nil && len(e.cfg.Only) == 0 {
		// The other binaries' tests cannot reach a mutant in scope: they
		// collect their coverage in a later run (not carried over, they are
		// new to it), which this run's inputs do not answer.
		for id := range affected {
			if pkg, _, _ := strings.Cut(id, "#"); !sinceBins[pkg] {
				delete(affected, id)
				delete(e.snap.Tests, id)
				e.next.Inputs = ""
			}
		}
	}
	if err := os.Remove(e.noenvPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err := e.dryRun(ctx, affected); err != nil {
		return nil, err
	}
	if err := e.checkNoEnv(); err != nil {
		return nil, err
	}
	e.carryOver()
	if err := e.execute(ctx, changes); err != nil {
		if ctx.Err() != nil {
			// Keep the verdicts reached so far; the next run does the rest.
			_ = e.next.save(filepath.Join(e.cache, "snapshot.json"))
		}
		return nil, err
	}
	if err := e.checkNoEnv(); err != nil {
		return nil, err
	}
	e.saveSnapshot()
	e.result.Processes = int(e.processes.Load())
	return e.result, nil
}

// noenvPath is the file where an instrumented child process started without
// GOMUTATOR_ENGINE appends a line (rt.go, complaints). Stable across runs of
// the same cache so rt.go does not rebuild.
func (e *engine) noenvPath() string {
	return filepath.Join(e.cache, "noenv")
}

// checkNoEnv stops the run if a child process built from the instrumented
// sources ran without gomutator's environment variables (e.g. a test set
// cmd.Env without inheriting GOMUTATOR_*).
func (e *engine) checkNoEnv() error {
	b, err := os.ReadFile(e.noenvPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_ = os.Remove(e.noenvPath())
	first := strings.TrimSpace(string(b))
	if i := strings.IndexByte(first, '\n'); i >= 0 {
		first = strings.TrimSpace(first[:i])
	}
	if first == "" {
		return nil
	}
	return fmt.Errorf("a process built from the instrumented sources ran without GOMUTATOR_* environment variables (%s): pass the GOMUTATOR_* variables through (e.g. keep them in cmd.Env) so the active mutant and coverage reach child processes", first)
}

// sinceBinaries returns the test binaries that link a mutated package with a
// file in changes, or can run a command that does (commands), and whether
// there is such a package: only their tests can reach a mutant in scope,
// and without one no mutant is in scope.
func (e *engine) sinceBinaries(changes *gitdiff.Changes) (map[string]bool, bool) {
	changed := map[string]bool{}
	for _, ip := range e.order {
		d := e.pkgs[ip]
		if d.target && !d.probeOnly && slices.ContainsFunc(d.list.GoFiles, func(n string) bool {
			rel := e.rel(filepath.Join(d.list.Dir, n))
			return changes.Whole[rel] || len(changes.Ranges[rel]) > 0
		}) {
			changed[ip] = true
		}
	}
	bins := map[string]bool{}
	for _, ip := range e.order {
		b := e.snap.Binaries[ip] // its tests started processes that may have reached anything (collectsAgain)
		if e.pkgs[ip].commands || b != nil && b.Kids || slices.ContainsFunc(append([]string{ip}, e.testDeps[ip]...), func(dep string) bool {
			return changed[e.rowPkg(dep)]
		}) {
			bins[ip] = true
		}
	}
	return bins, len(changed) > 0
}

// unchanged reports whether the snapshot was made from the same inputs
// (hashInputs), so that its verdicts may be reported without instrumenting
// anything: not with --no-cache or --only (which runs its mutants), nor from
// a snapshot without packages (none, or of another environment) or with a
// binary whose records stop at m.Run() or miss what processes its tests
// started read (collectsAgain: collected on every run).
func (e *engine) unchanged(inputs string) bool {
	for _, b := range e.snap.Binaries {
		if collectsAgain(b) {
			return false
		}
	}
	return !e.cfg.NoCache && e.snap.Inputs == inputs && len(e.cfg.Only) == 0 && len(e.snap.Packages) > 0
}

// saveSnapshot writes the cache. One that cannot be written (a full disk)
// costs the next run its reuse, not this run its verdicts: a warning.
func (e *engine) saveSnapshot() {
	if err := e.next.save(filepath.Join(e.cache, "snapshot.json")); err != nil {
		e.result.Warnings = append(e.result.Warnings, fmt.Sprintf("the cache was not saved, the next run starts over: %v", err))
	}
}

// IsReservedWorkerEnv reports whether name is a reserved GOMUTATOR_* variable
// (matched case-insensitively on Windows, where environment lookup folds case).
func IsReservedWorkerEnv(name string) bool {
	return isReservedWorkerEnv(name, runtime.GOOS == "windows")
}

func isReservedWorkerEnv(name string, caseInsensitive bool) bool {
	if caseInsensitive {
		return len(name) >= len("GOMUTATOR_") && strings.EqualFold(name[:len("GOMUTATOR_")], "GOMUTATOR_")
	}
	return strings.HasPrefix(name, "GOMUTATOR_")
}

func envNameEqual(a, b string, caseInsensitive bool) bool {
	if caseInsensitive {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// discover finds the module and the packages to mutate and test.
func (e *engine) discover(ctx context.Context) error {
	for _, kv := range e.cfg.WorkerEnv {
		name, _, ok := strings.Cut(kv, "=")
		if !ok || name == "" {
			return fmt.Errorf("worker-env %q: want NAME=VALUE", kv)
		}
		if IsReservedWorkerEnv(name) {
			return fmt.Errorf("worker-env %q: GOMUTATOR_* variables are reserved for gomutator", kv)
		}
	}
	abs, err := filepath.Abs(e.cfg.Dir) // "": the working directory
	if err != nil {
		return err
	}
	e.root = abs
	// One go command for all: each costs tens of milliseconds.
	out, err := e.goOutput(ctx, append([]string{"env", "-json", "GOMOD", "GOVERSION", "GOROOT", "GOMODCACHE", "GOWORK"}, buildEnv...)...)
	if err != nil {
		return err
	}
	var goEnv map[string]string
	if err := json.Unmarshal([]byte(out), &goEnv); err != nil {
		return fmt.Errorf("go env: %v", err)
	}
	gomod := goEnv["GOMOD"]
	e.goVersion, e.goroot, e.modCache, e.goFlags = goEnv["GOVERSION"], goEnv["GOROOT"], goEnv["GOMODCACHE"], goEnv["GOFLAGS"]
	if err := e.setGoTestArgs(); err != nil {
		return err
	}
	e.buildEnv = nil
	for _, name := range buildEnv {
		e.buildEnv = append(e.buildEnv, name+"="+goEnv[name])
	}
	// What runtime.GOROOT gives the tests: the environment's GOROOT, which go
	// env has as it is, else the go command's, built into the binary.
	// GOWORK's effective path is hashed along with its content (goWork below),
	// so tests that inspect go env GOWORK see workspace path changes.
	e.buildEnv = append(e.buildEnv, "GOROOT="+e.goroot, "GOWORK="+goEnv["GOWORK"])
	if w := goEnv["GOWORK"]; w != "off" {
		e.goWork = w
	}
	for _, name := range runtimeEnv {
		if v, ok := os.LookupEnv(name); ok {
			e.buildEnv = append(e.buildEnv, name+"="+v)
		} else {
			e.buildEnv = append(e.buildEnv, name) // unset: TZ="" is UTC, no TZ the system's zone
		}
	}
	if gomod == "" || gomod == os.DevNull {
		return fmt.Errorf("%s is not inside a Go module", abs)
	}
	e.root = filepath.Dir(gomod)
	b, err := os.ReadFile(gomod)
	if err != nil {
		return err
	}
	e.modPath, e.modGo = parseGoMod(b)
	if e.modPath == "" {
		return fmt.Errorf("no module path in %s", gomod)
	}
	e.rtImport = e.modPath + "/" + rtsrc.PackageName
	if e.accepted, err = readAccepted(filepath.Join(e.root, AcceptedFile)); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(e.root, rtsrc.PackageName)); err == nil {
		return fmt.Errorf("%s already exists in the module; gomutator needs that directory name for its runtime", rtsrc.PackageName)
	}
	e.cache = e.cfg.CacheDir
	if e.cache == "" {
		e.cache = filepath.Join(e.root, ".gomutator")
	}
	if e.cache, err = filepath.Abs(e.cache); err != nil {
		return err
	}
	// One run at a time uses a cache: another would replace the binaries
	// and the overlay under it. That includes a run that a test of the
	// target starts on the module itself under a mutant (gomutator's own
	// tests, if a mutant makes them miss their fixture): it stops here,
	// and its test fails.
	if err := os.MkdirAll(e.cache, 0o755); err != nil {
		return err
	}
	if e.cacheLock, err = os.OpenFile(filepath.Join(e.cache, "lock"), os.O_CREATE|os.O_RDWR, 0o644); err != nil {
		return err
	}
	if err := lockFile(e.cacheLock); err != nil {
		return fmt.Errorf("%s is in use by another gomutator run: %w", e.cache, err)
	}

	args := []string{"-deps", "-test", "-json=ImportPath,Name,Dir,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,IgnoredGoFiles,EmbedFiles,TestEmbedFiles,XTestEmbedFiles," + otherFields + ",Imports,ImportMap,Deps,Standard,DepOnly,ForTest,Module,Error"}
	if e.cfg.Tags != "" {
		args = append(args, "-tags", e.cfg.Tags)
	}
	list, err := e.goList(ctx, append(args, e.cfg.Patterns...)...)
	if err != nil {
		return err
	}
	if err := e.readPackages(list); err != nil {
		return err
	}

	// The workspace go uses (go env GOWORK: found above the module, or
	// named), not a go.work it does not ("" or "off"): hashed as empty.
	var goWork []byte
	if w := goEnv["GOWORK"]; w != "" && w != "off" {
		goWork, _ = os.ReadFile(w)
	}
	workerGoFlagsScope := ""
	if val, ok := lastWorkerGoFlags(e.cfg.WorkerEnv, runtime.GOOS == "windows"); ok && strings.Contains(val, "{worker}") && e.cfg.Jobs > 1 {
		workerGoFlagsScope = "multi-worker-goflags"
	}
	e.envHash = envHash([]string{e.goVersion, runtime.GOOS, runtime.GOARCH, strings.Join(e.buildEnv, "\x00"), e.cfg.Tags, e.cfg.CacheKey, strings.Join(e.cfg.WorkerEnv, "\x00"), workerGoFlagsScope, strconv.Itoa(e.cfg.TestCPU)}, e.cfg.Short, b, goWork)
	e.snap = newSnapshot()
	if !e.cfg.NoCache {
		e.snap = cachedSnapshot(loadSnapshot(filepath.Join(e.cache, "snapshot.json")), e.envHash)
	}
	e.next = newSnapshot()
	e.next.Env = e.envHash
	if err := e.hashLocalDeps(); err != nil {
		return err
	}
	return e.findStarts()
}

// isMutableDep reports whether a non-main dependency package lives in a
// mutable directory outside the read-only module cache (a local replace, a
// vendored package, or a sibling workspace module), so its files must be
// hashed into modOf for both hashInputs and per-binary fingerprints.
func (e *engine) isMutableDep(p *listPkg) bool {
	if p.Module != nil && p.Module.Replace != nil && p.Module.Replace.Version == "" {
		return true
	}
	if p.Dir == "" {
		return false
	}
	if withinDir(p.Dir, filepath.Join(e.root, "vendor")) {
		return true
	}
	return e.modCache != "" && !withinDir(p.Dir, e.modCache)
}

func withinDir(path, dir string) bool {
	if path == "" || dir == "" {
		return false
	}
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		dir = r
	}
	if r, err := filepath.EvalSymlinks(path); err == nil {
		path = r
	}
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// hashLocalDeps adds to the module of each mutable dependency package (local
// replace, vendored package, or sibling workspace module) the hash of its
// files: it has no immutable version that changes with edits. Every file of
// its directory counts (assembly, C, headers, files of other build tags), and
// the files it embeds.
func (e *engine) hashLocalDeps() error {
	for _, p := range e.localDeps {
		if p.Dir == "" {
			continue
		}
		ents, err := os.ReadDir(p.Dir)
		if err != nil {
			return err
		}
		buildInput := map[string]bool{}
		var names []string
		for _, n := range slices.Concat(p.GoFiles, p.CgoFiles, p.EmbedFiles, p.otherFiles()) {
			buildInput[n] = true
			names = append(names, n)
		}
		for _, de := range ents {
			// A symbolic link counts by the file it links to (os.Stat
			// follows it); directories and broken links are no input.
			if st, err := os.Stat(filepath.Join(p.Dir, de.Name())); err == nil && st.Mode().IsRegular() {
				names = append(names, de.Name())
			}
		}
		slices.Sort(names)
		var parts []string
		for _, n := range slices.Compact(names) {
			fp := n
			if !filepath.IsAbs(n) {
				fp = filepath.Join(p.Dir, n)
			}
			h, err := e.fileHash(fp)
			if err != nil {
				if !buildInput[n] {
					parts = append(parts, n, "unreadable "+errHash(err))
					continue
				}
				return err
			}
			parts = append(parts, n, h)
		}
		e.modOf[p.ImportPath] += " " + hashStrings(parts...)
	}
	return nil
}

// parseGoMod returns the module path and the go version of a go.mod file.
func parseGoMod(b []byte) (modPath, goVersion string) {
	for line := range strings.SplitSeq(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[0] == "module" {
			modPath = strings.Trim(f[1], `"`)
		}
		if len(f) >= 2 && f[0] == "go" {
			goVersion = f[1]
		}
	}
	return modPath, goVersion
}

// readPackages sets, from the packages go list gave, the module's packages
// to mutate and test (pkgs, order), the module of every other package, and
// the packages linked into each test binary.
func (e *engine) readPackages(list []*listPkg) error {
	// A Go file that is embedded must keep its content: the overlay would
	// change what is embedded too. Its package is left as it is, like a cgo
	// package.
	embedded := map[string]bool{}
	for _, p := range list {
		for _, names := range [][]string{p.EmbedFiles, p.TestEmbedFiles, p.XTestEmbedFiles} {
			for _, n := range names {
				embedded[filepath.Join(p.Dir, n)] = true
			}
		}
	}
	e.pkgs = map[string]*pkgData{}
	e.modOf, e.testDeps, e.variantDeps = map[string]string{}, map[string][]string{}, map[string][]string{}
	e.variants, e.extTests = map[string]*listPkg{}, map[string]bool{}
	dirOf := map[string]string{}
	e.listed, e.sysChain = map[string]*listPkg{}, nil
	for _, p := range list {
		if p.ForTest == "" && !p.testMain() { // not the main of a's tests, which has the path of a package in a.test
			dirOf[p.ImportPath] = p.Dir
			e.listed[p.ImportPath] = p
		}
	}
	for _, p := range list {
		if p.ForTest != "" {
			e.variantDeps[p.ImportPath] = p.Deps
			e.variants[p.ImportPath] = p
			// The external test package of p, in p's directory: a package
			// whose import path is p_test, built for p's tests, is in its own.
			e.extTests[p.ImportPath] = p.ImportPath == p.ForTest+"_test ["+p.ForTest+".test]" && p.Dir == dirOf[p.ForTest]
		}
	}
	e.localDeps, e.nonStdDeps = nil, nil
	for _, p := range list {
		if p.Error != nil && !p.DepOnly && p.ForTest == "" {
			return fmt.Errorf("%s: %s", p.ImportPath, p.Error.Err) // as go test fails
		}
		if p.testMain() && p.Module != nil && p.Module.Main {
			e.testDeps[strings.TrimSuffix(p.ImportPath, ".test")] = p.Deps
		}
		if !p.main() {
			continue
		}
		if _, ok := e.pkgs[p.ImportPath]; ok {
			continue
		}
		d := &pkgData{list: p}
		d.lineBreak = slices.ContainsFunc(p.GoFiles, func(n string) bool { return strings.Contains(e.rel(filepath.Join(p.Dir, n)), "\n") })
		ok := p.Error == nil && len(p.GoFiles) > 0 && len(p.CgoFiles) == 0 && !d.lineBreak &&
			!slices.ContainsFunc(p.GoFiles, func(n string) bool { return embedded[filepath.Join(p.Dir, n)] })
		// A package of the module that is only a dependency of the packages
		// given is probed, not mutated: the fingerprints of the tests that
		// run it hash its functions, whichever packages a run was given.
		d.target, d.probeOnly = ok, ok && p.DepOnly
		for _, pat := range e.cfg.SerialOn {
			if ok && matchPkg(pat, p.ImportPath, e.modPath) {
				d.probeOnly, d.shared = true, true
			}
		}
		e.pkgs[p.ImportPath] = d
		e.order = append(e.order, p.ImportPath)
	}
	linkedDeps := map[string]bool{}
	for ip, d := range e.pkgs {
		for _, dep := range d.list.Deps {
			linkedDeps[dep] = true
		}
		for _, dep := range e.testDeps[ip] {
			linkedDeps[dep] = true
		}
	}
	for _, p := range list {
		if p.Standard || p.main() || p.testMain() {
			continue
		}
		if m := moduleOf(p); m != "" {
			e.modOf[p.ImportPath] = m
			e.nonStdDeps = append(e.nonStdDeps, p)
			// Skip hashing unlinked external ForTest packages (e.g. a
			// synthetic dep_test [dep.test] when a replaced dep was passed on
			// the command line alongside ./...).
			if e.isMutableDep(p) && (p.ForTest == "" || linkedDeps[p.ImportPath]) {
				e.localDeps = append(e.localDeps, p)
			}
			continue
		}
		// A Main-module or go.work sibling-module package listed only as a
		// ForTest build variant (e.g. `internal/bridge [p.test]` under `./p`,
		// `testdata/bridge [p.test]`, or a workspace sibling's ForTest build)
		// has neither e.pkgs[base] nor moduleOf(p): track its directory as a
		// mutable dependency when linked by a tested package.
		if p.Module != nil && p.Module.Main && p.ForTest != "" && linkedDeps[p.ImportPath] {
			base, _, _ := strings.Cut(p.ImportPath, " ")
			if e.pkgs[base] == nil && base != p.ForTest && base != p.ForTest+"_test" {
				e.modOf[p.ImportPath] = "workspace:" + base
				e.nonStdDeps = append(e.nonStdDeps, p)
				if p.Dir != "" {
					e.localDeps = append(e.localDeps, p)
				}
			}
		}
	}
	sort.Strings(e.order)
	// A test binary that links no package with mutants cannot detect one,
	// and is not run (the tests of gomutator's own runtime would see the
	// variables meant for the copy in the overlay), unless code in it
	// outside the standard library may start a process, the module's or a
	// dependency's (a test helper that runs go run): its tests can run a
	// command built with them. Code that imports os/exec may; so may the
	// module's code that names what os/exec itself starts one with
	// (startsProcess: os.StartProcess, syscall.ForkExec). A dependency of
	// another module that does so without os/exec is not seen.
	e.execs, e.mayStart = map[string]bool{}, nil
	for _, p := range list {
		if p.Standard {
			continue
		}
		if slices.Contains(p.Imports, "os/exec") {
			e.execs[p.ImportPath] = true
			continue
		}
		base, _, _ := strings.Cut(p.ImportPath, " ") // "p [p.test]": p with its tests' files
		if d := e.pkgs[base]; d == nil || d.list.Dir != p.Dir {
			continue
		}
		for _, n := range slices.Concat(p.GoFiles, p.CgoFiles, p.TestGoFiles, p.XTestGoFiles) {
			e.mayStart = append(e.mayStart, [2]string{p.ImportPath, filepath.Join(p.Dir, n)})
		}
	}
	// A command the tests start says that it ran, and records what it
	// reaches, through the system calls an instrumented package gives the
	// runtime (rt.go, Sys; givesSys). One that links only instrumented
	// packages without the call says nothing: where there is such a package,
	// the tests whose process started one are taken to reach its mutants
	// (partialTests), and what their runs read is not known whole.
	e.quiet = false
	for _, d := range e.pkgs {
		d.sys = e.givesSys(d.list)
		e.quiet = e.quiet || d.target && !d.sys
	}
	e.setCommands()
	return nil
}

// setCommands tells, of each package, whether its test binary may start a
// command (execs), and whether it cannot reach a mutant.
func (e *engine) setCommands() {
	for _, ip := range e.order {
		d := e.pkgs[ip]
		deps := append([]string{ip}, e.testDeps[ip]...)
		d.commands = slices.ContainsFunc(deps, func(dep string) bool { return e.execs[dep] })
		d.mutantless = !d.commands && !slices.ContainsFunc(deps, func(dep string) bool {
			p := e.pkgs[e.rowPkg(dep)] // "p [q.test]"
			return p != nil && p.target && !p.probeOnly
		})
	}
}

// findStarts adds, to the packages that may start a process, the module's
// that name a function to do so in a file (startsProcess), once the hashes
// of the last run are there to tell the files that did not change.
func (e *engine) findStarts() error {
	for _, f := range e.mayStart {
		if starts, err := e.startsProcess(f[1]); err != nil {
			return err
		} else if starts {
			e.execs[f[0]] = true
		}
	}
	e.setCommands()
	return nil
}

// rowPkg returns the import path of the package that dep, a row of a test
// binary's dependencies as go list names them, is built from: dep itself, or
// p for "p [q.test]" (p built for the tests of q). It is "" for the external
// test package of q, "q_test [q.test]": built from q's test files, it is no
// build of the package whose import path is q_test (a directory beside q
// can be named so), which the binary need not link.
func (e *engine) rowPkg(dep string) string {
	if e.extTests[dep] {
		return ""
	}
	return rowBase(dep)
}

// buildEnv are the go command's settings (go env, which takes its
// configuration file into account) that change what a test binary is built
// into beyond its files: GOFLAGS, the target and its architecture level,
// experiments and FIPS mode, GODEBUG, cgo's toolchain and flags. A header a
// C file includes that go list does not name is not among them.
var buildEnv = []string{"GOFLAGS", "GOOS", "GOARCH", "GO386", "GOAMD64", "GOARM", "GOARM64", "GOLOONG64", "GOMIPS", "GOMIPS64", "GOPPC64", "GORISCV64", "GOWASM",
	"GOEXPERIMENT", "GOFIPS140", "GODEBUG", "CGO_ENABLED", "CC", "CXX", "AR", "PKG_CONFIG", "CGO_CFLAGS", "CGO_CPPFLAGS", "CGO_CXXFLAGS", "CGO_FFLAGS", "CGO_LDFLAGS"}

// runtimeEnv are the variables the standard library of a test binary reads
// itself (the runtime's environment, syscall.Getenv), which the test log
// (os.Getenv) does not record: the runtime's (GODEBUG is in buildEnv, the
// GOROOT of runtime.GOROOT is go env's), the race detector's, and the time
// package's zone (TZ on Unix, ZONEINFO for LoadLocation). As of Go 1.27 no
// other package of the standard library reads one so on these systems.
var runtimeEnv = []string{"GOGC", "GOMEMLIMIT", "GOMAXPROCS", "GOTRACEBACK", "GORACE", "TZ", "ZONEINFO"}

// envHash hashes what every verdict depends on: gomutator's cacheRev,
// then fields (the Go version and platform, buildEnv, GOROOT and runtimeEnv,
// the build tags, the cache key, the variables of --worker-env), --short,
// go.mod without its requirements (they count by binary, inputs.go) and the
// go.work go uses. The packages given and the
// instrumentation options are not here: they change which mutants there
// are, not what a mutant does in a test.
func envHash(fields []string, short bool, goMod, goWork []byte) string {
	h := sha256.New()
	for _, s := range append([]string{cacheRev}, fields...) {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	if short {
		h.Write([]byte("short")) // only then, so that the other caches stay
	}
	h.Write([]byte(goModHeader(goMod)))
	h.Write([]byte{0})
	h.Write(goWork)
	h.Write([]byte{0})
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// cachedSnapshot returns the snapshot loaded if it was made in the
// environment env (and so with this cacheRev), else an empty one.
func cachedSnapshot(loaded *Snapshot, env string) *Snapshot {
	if loaded.Env != env {
		return newSnapshot()
	}
	return loaded
}

// AcceptedFile, at the module root, lists the mutants accepted as
// equivalent: a JSON object from mutant key to the reason. They are not run,
// and count neither for the score nor for the gate.
const AcceptedFile = "gomutator.accepted.json"

func readAccepted(path string) (map[string]string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var acc map[string]string
	if err := json.Unmarshal(b, &acc); err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	return acc, nil
}

func (d *pkgData) tested() bool {
	return !d.list.DepOnly && !d.mutantless && (len(d.list.TestGoFiles) > 0 || len(d.list.XTestGoFiles) > 0)
}

func (e *engine) rel(abs string) string {
	r, err := filepath.Rel(e.root, abs)
	if err != nil {
		return filepath.ToSlash(abs)
	}
	return filepath.ToSlash(r)
}

// hashInputs hashes every file a run depends on, and the options that
// change which mutants there are.
func (e *engine) hashInputs() (string, error) {
	var lines []string
	add := func(path string) error {
		h, err := e.fileHash(path)
		if err != nil {
			return err
		}
		lines = append(lines, e.rel(path)+" "+h)
		return nil
	}
	for _, ip := range e.order {
		d := e.pkgs[ip]
		p := d.list
		// With the Go files this build leaves out (another system's,
		// another tag's): a name one declares counts in how the package is
		// instrumented (blockNames), for the builds of the processes the
		// tests start.
		for _, names := range [][]string{p.GoFiles, p.CgoFiles, p.TestGoFiles, p.XTestGoFiles, p.IgnoredGoFiles, p.EmbedFiles, p.TestEmbedFiles, p.XTestEmbedFiles, p.otherFiles()} {
			for _, n := range names {
				if err := add(filepath.Join(p.Dir, n)); err != nil {
					return "", err
				}
			}
		}
		lines = append(lines, "modules "+ip+" "+e.modulesHash(p.Deps))
		if d.target {
			// The name of the file gomutator adds for the files'
			// variables, which every Go file of the directory has a say
			// in, one that no build here has too (it is no input above):
			// with another name, the package is instrumented again, and
			// what embeds the file is seen (ownEmbedded).
			name, err := declsName(p.Dir)
			if err != nil {
				return "", err
			}
			lines = append(lines, "decls "+ip+" "+name)
		}
		// What the patterns make of it: mutated, or only probed.
		lines = append(lines, fmt.Sprintf("role %s %t %t %t", ip, d.target, d.probeOnly, d.shared))
		if d.tested() {
			lines = append(lines, "binary modules "+ip+" "+e.binModules(ip))
			if b := e.snap.Binaries[ip]; b != nil {
				for k := range b.Reads {
					lines = append(lines, "read "+ip+" "+k+" "+e.readHash(k))
				}
			}
			td := filepath.Join(p.Dir, "testdata")
			_ = filepath.WalkDir(td, func(path string, de os.DirEntry, err error) error {
				if err != nil || de.IsDir() {
					return nil
				}
				if add(path) != nil { // a link to nothing: the walk goes on
					lines = append(lines, e.rel(path)+" unreadable")
				}
				return nil
			})
		}
	}
	// What changes which mutants there are, beyond the files.
	lines = append(lines, "options "+hashStrings("arid", strings.Join(e.cfg.AridCallees, ","),
		"exclude", strings.Join(e.cfg.ExcludeMutators, ","), "serial-on", strings.Join(e.cfg.SerialOn, ","),
		"noise", strconv.FormatBool(e.cfg.MutateNoise)))
	sort.Strings(lines)
	return hashStrings(append([]string{e.envHash}, lines...)...), nil
}

// fileHash hashes the file's content, or takes the hash of this run or the
// last one while its size, modification time and change time are the same.
// What is not a regular file (a directory a link names, a named pipe, a
// device) is hashed by its kind: it holds no content to read, and reading a
// pipe blocks until someone writes. A path with ".." is kept by its name:
// rel would Clean it to another file's (readKey).
func (e *engine) fileHash(path string) (string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	rel := e.rel(path)
	if dotDot(path) {
		rel = filepath.ToSlash(path)
	}
	fh := FileHash{Size: st.Size(), ModTime: st.ModTime().UnixNano(), CTime: changeTime(st)}
	// The workers hash what their mutant runs read at once (runJob): they
	// share the table, not the reading.
	e.hashMu.Lock()
	for _, hashes := range []map[string]FileHash{e.next.Hashes, e.snap.Hashes} {
		if old, ok := hashes[rel]; ok && old.Size == fh.Size && old.ModTime == fh.ModTime && old.CTime == fh.CTime {
			e.next.Hashes[rel] = old
			e.hashMu.Unlock()
			return old.Hash, nil
		}
	}
	e.hashMu.Unlock()
	if st.Mode().IsRegular() {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		sum := sha256.Sum256(b)
		fh.Hash = hex.EncodeToString(sum[:8])
		if strings.HasSuffix(path, ".go") {
			fh.Starts = bytes.Contains(b, []byte("StartProcess")) || bytes.Contains(b, []byte("ForkExec")) || bytes.Contains(b, []byte("CreateProcess"))
		}
	} else {
		fh.Hash = hashStrings("special", st.Mode().String())
	}
	e.hashMu.Lock()
	e.hashesChanged = true
	e.next.Hashes[rel] = fh
	e.hashMu.Unlock()
	return fh.Hash, nil
}

// startsProcess reports whether the Go file at path names a function that
// starts a process without package os/exec: os.StartProcess, which os/exec
// calls, syscall.StartProcess and ForkExec below it, CreateProcess on
// Windows. By the name anywhere in the file: kept with its hash.
func (e *engine) startsProcess(path string) (bool, error) {
	if _, err := e.fileHash(path); err != nil {
		return false, err
	}
	e.hashMu.Lock()
	defer e.hashMu.Unlock()
	return e.next.Hashes[e.rel(path)].Starts, nil
}

func hashStrings(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

func testID(pkg, name string) string { return pkg + "#" + name }
