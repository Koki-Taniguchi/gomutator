// Package engine runs mutation testing on a Go module: it instruments the
// target packages once, builds one test binary per package, records per-test
// coverage in a dry run, and runs each mutant against the tests that reach it,
// reusing earlier verdicts for unchanged code.
package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Koki-Taniguchi/gomutator/internal/gitdiff"
	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
	"github.com/Koki-Taniguchi/gomutator/internal/rtsrc"
)

// Version is the tool version; it is part of the cache key.
const Version = "0.1.0"

// Config is the configuration of a run.
type Config struct {
	Dir      string   // directory inside the module (default: current)
	Patterns []string // package patterns (default: ./...)
	Jobs     int      // parallel mutant runs (default: GOMAXPROCS)
	Since    string   // git ref: run and report only mutants in git diff <ref>
	Only     []string // mutant ids (or unique prefixes) to run and report
	CacheDir string   // default: <module root>/.gomutator
	Serial   []string // test binaries (import path patterns, "all") never run twice at once
	// SerialOn: packages (import path patterns) whose callers share a
	// resource. They are not mutated, only probed; a test binary never runs
	// two mutants at once whose tests called into them.
	SerialOn []string
	// WorkerEnv: NAME=VALUE variables for every test binary run; {worker} in
	// VALUE is replaced by the number of the worker (0..Jobs-1), so that runs
	// at the same time can name their resources apart.
	WorkerEnv       []string
	Tags            string
	AridCallees     []string
	ExcludeMutators []string
	NoCache         bool
	// CacheKey is mixed into the cache key: pass what the tests depend on
	// besides the files (environment variables, services).
	CacheKey string
	Log      io.Writer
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
)

// ReasonNotInfected marks survivors no test reached with a value they change.
const ReasonNotInfected = "not infected"

// Result is the outcome of a run.
type Result struct {
	Root     string
	Module   string
	Mutants  []*MutantResult
	Tests    map[string]*TestState
	Scopes   map[string]instrument.Scope
	Since    string
	Only     bool
	Reused   int // in-scope verdicts reused from the cache
	Ran      int // mutants executed
	Decided  int // mutants decided from coverage without running
	Timing   Timing
	Warnings []string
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
	list      *listPkg
	target    bool
	probeOnly bool
	files     []*FileState
	testFiles []*instrument.TestFileResult
	tests     []*TestState
	inputHash string
	declHash  string
	tpkg      *instrument.Package
}

type engine struct {
	cfg       Config
	root      string
	modPath   string
	goVersion string
	modGo     string
	env       []string
	cache     string
	envHash   string
	rtImport  string
	snap      *Snapshot
	next      *Snapshot
	pkgs      map[string]*pkgData // main-module packages by import path
	order     []string            // sorted import paths of pkgs
	external  []string            // main-module packages that are neither targets nor tested
	disabled  map[string]bool     // mutant keys that failed to compile
	overlay   map[string]string
	result    *Result
	log       io.Writer
	scopeHash map[string]string // scope key -> hash
	scopes    map[string]instrument.Scope
	testWords map[string]map[string]bool // import path -> identifiers in its test files
	fileByRel map[string]*FileState
	affected  map[string]bool   // test ids whose coverage was re-collected
	bins      map[string]string // import path -> test binary
	hits      map[string]int64  // mutant key -> dry run evaluations

	reusedSet, ranSet, decidedSet map[string]bool
	serialAll                     map[string]bool // binaries whose mutants never overlap
	mu                            sync.Mutex
	scopeKillers                  map[string]map[string]bool // scope key -> tests that killed its mutants
	sharedDirs                    map[string]bool            // package dirs of SerialOn packages
	hashesChanged                 bool
	baselines                     map[string]*baselineRun // package and filter -> run without a mutant
	narrowed                      atomic.Int64            // runs narrowed down to subtests
	slowdowns                     []float64               // sorted slowdowns of passing runs against the dry run
	killed                        []bool                  // by worker: its last process was killed on timeout
	procErr                       error                   // a test binary that did not start; stops the run
}

// Run runs mutation testing.
func Run(ctx context.Context, cfg Config) (*Result, error) {
	start := time.Now()
	if cfg.Jobs <= 0 {
		cfg.Jobs = runtime.GOMAXPROCS(0)
	}
	if len(cfg.Patterns) == 0 {
		cfg.Patterns = []string{"./..."}
	}
	if cfg.Log == nil {
		cfg.Log = io.Discard
	}
	e := &engine{cfg: cfg, log: cfg.Log, env: os.Environ(), overlay: map[string]string{}, disabled: map[string]bool{},
		bins: map[string]string{}, hits: map[string]int64{}, affected: map[string]bool{}, serialAll: map[string]bool{}}
	res, err := e.run(ctx)
	if res != nil {
		res.Timing.Total = time.Since(start)
	}
	return res, err
}

func (e *engine) logf(format string, args ...any) {
	fmt.Fprintf(e.log, "gomutator: "+format+"\n", args...)
}

func (e *engine) run(ctx context.Context) (*Result, error) {
	t := time.Now()
	if err := e.discover(ctx); err != nil {
		return nil, err
	}
	e.result = &Result{Root: e.root, Module: e.modPath, Since: e.cfg.Since, Only: len(e.cfg.Only) > 0}
	inputs, err := e.hashInputs()
	if err != nil {
		return nil, err
	}
	e.result.Timing.List = time.Since(t)

	var changes *gitdiff.Changes
	if e.cfg.Since != "" {
		changes, err = gitdiff.Diff(ctx, e.root, e.cfg.Since)
		if err != nil {
			return nil, err
		}
	}

	// Nothing changed since the last run: report the cached verdicts.
	if !e.cfg.NoCache && e.snap.Inputs == inputs && len(e.cfg.Only) == 0 && len(e.snap.Packages) > 0 {
		hashes := e.next.Hashes
		e.next = e.snap
		e.restoreFromSnapshot()
		if e.cachedVerdicts(changes) {
			e.logf("no changes since the last run")
			e.collectResults(changes, nil)
			if e.hashesChanged {
				e.next.Hashes = hashes
				if err := e.next.save(filepath.Join(e.cache, "snapshot.json")); err != nil {
					return nil, err
				}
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
	if err := e.dryRun(ctx, affected); err != nil {
		return nil, err
	}
	if err := e.execute(ctx, changes); err != nil {
		if ctx.Err() != nil {
			// Keep the verdicts reached so far; the next run does the rest.
			_ = e.next.save(filepath.Join(e.cache, "snapshot.json"))
		}
		return nil, err
	}
	if err := e.next.save(filepath.Join(e.cache, "snapshot.json")); err != nil {
		return nil, err
	}
	return e.result, nil
}

// discover finds the module and the packages to mutate and test.
func (e *engine) discover(ctx context.Context) error {
	dir := e.cfg.Dir
	if dir == "" {
		dir = "."
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	e.root = abs
	gomod, err := e.goOutput(ctx, "env", "GOMOD")
	if err != nil {
		return err
	}
	if gomod == "" || gomod == os.DevNull {
		return fmt.Errorf("%s is not inside a Go module", abs)
	}
	e.root = filepath.Dir(gomod)
	b, err := os.ReadFile(gomod)
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[0] == "module" {
			e.modPath = strings.Trim(f[1], `"`)
		}
		if len(f) >= 2 && f[0] == "go" && e.modGo == "" {
			e.modGo = f[1]
		}
	}
	if e.modPath == "" {
		return fmt.Errorf("no module path in %s", gomod)
	}
	e.rtImport = e.modPath + "/" + rtsrc.PackageName
	if _, err := os.Stat(filepath.Join(e.root, rtsrc.PackageName)); err == nil {
		return fmt.Errorf("%s already exists in the module; gomutator needs that directory name for its runtime", rtsrc.PackageName)
	}
	if e.goVersion, err = e.goOutput(ctx, "env", "GOVERSION"); err != nil {
		return err
	}
	e.cache = e.cfg.CacheDir
	if e.cache == "" {
		e.cache = filepath.Join(e.root, ".gomutator")
	}
	if e.cache, err = filepath.Abs(e.cache); err != nil {
		return err
	}

	args := []string{"-deps", "-test", "-json=ImportPath,Name,Dir,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,EmbedFiles,TestEmbedFiles,XTestEmbedFiles,Imports,ImportMap,Deps,Standard,DepOnly,ForTest,Module,Error"}
	if e.cfg.Tags != "" {
		args = append(args, "-tags", e.cfg.Tags)
	}
	list, err := e.goList(ctx, append(args, e.cfg.Patterns...)...)
	if err != nil {
		return err
	}
	e.pkgs = map[string]*pkgData{}
	for _, p := range list {
		if !p.main() {
			continue
		}
		if _, ok := e.pkgs[p.ImportPath]; ok {
			continue
		}
		d := &pkgData{list: p}
		ok := p.Error == nil && len(p.GoFiles) > 0 && len(p.CgoFiles) == 0
		if !p.DepOnly && ok {
			d.target = true
		}
		for _, pat := range e.cfg.SerialOn {
			if ok && !d.target && matchPkg(pat, p.ImportPath, e.modPath) {
				d.target, d.probeOnly = true, true
			}
		}
		e.pkgs[p.ImportPath] = d
		e.order = append(e.order, p.ImportPath)
	}
	sort.Strings(e.order)
	for _, ip := range e.order {
		d := e.pkgs[ip]
		if !d.target && !d.tested() {
			e.external = append(e.external, ip)
		}
	}

	h := sha256.New()
	for _, s := range []string{Version, e.goVersion, runtime.GOOS, runtime.GOARCH, os.Getenv("GOFLAGS"), e.cfg.Tags, e.cfg.CacheKey, strings.Join(e.cfg.SerialOn, ","),
		strings.Join(e.cfg.AridCallees, ","), strings.Join(e.cfg.ExcludeMutators, ","), strings.Join(e.cfg.Patterns, ",")} {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	for _, f := range []string{"go.mod", "go.sum", "go.work", "go.work.sum"} {
		if b, err := os.ReadFile(filepath.Join(e.root, f)); err == nil {
			h.Write(b)
		}
		h.Write([]byte{0})
	}
	e.envHash = hex.EncodeToString(h.Sum(nil)[:8])

	e.snap = newSnapshot()
	if !e.cfg.NoCache {
		e.snap = loadSnapshot(filepath.Join(e.cache, "snapshot.json"))
		if e.snap.Env != e.envHash {
			e.snap = newSnapshot()
		}
	}
	e.next = newSnapshot()
	e.next.Env = e.envHash
	return nil
}

func (d *pkgData) tested() bool {
	return !d.list.DepOnly && (len(d.list.TestGoFiles) > 0 || len(d.list.XTestGoFiles) > 0)
}

func (e *engine) rel(abs string) string {
	r, err := filepath.Rel(e.root, abs)
	if err != nil {
		return filepath.ToSlash(abs)
	}
	return filepath.ToSlash(r)
}

// hashInputs hashes every file a run depends on.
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
		for _, names := range [][]string{p.GoFiles, p.CgoFiles, p.TestGoFiles, p.XTestGoFiles, p.EmbedFiles, p.TestEmbedFiles, p.XTestEmbedFiles} {
			for _, n := range names {
				if err := add(filepath.Join(p.Dir, n)); err != nil {
					return "", err
				}
			}
		}
		if d.tested() {
			td := filepath.Join(p.Dir, "testdata")
			_ = filepath.WalkDir(td, func(path string, de os.DirEntry, err error) error {
				if err != nil || de.IsDir() {
					return nil
				}
				return add(path)
			})
		}
	}
	sort.Strings(lines)
	h := sha256.New()
	h.Write([]byte(e.envHash))
	for _, l := range lines {
		h.Write([]byte(l))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil)[:8]), nil
}

func (e *engine) fileHash(path string) (string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	rel := e.rel(path)
	if old, ok := e.snap.Hashes[rel]; ok && old.Size == st.Size() && old.ModTime == st.ModTime().UnixNano() {
		e.next.Hashes[rel] = old
		return old.Hash, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	e.hashesChanged = true
	sum := sha256.Sum256(b)
	fh := FileHash{Size: st.Size(), ModTime: st.ModTime().UnixNano(), Hash: hex.EncodeToString(sum[:8])}
	e.next.Hashes[rel] = fh
	return fh.Hash, nil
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
