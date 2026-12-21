package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/importer"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/gomutator/internal/gitdiff"
	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
	"github.com/Koki-Taniguchi/gomutator/internal/rtsrc"
)

// fakeModule is a module on disk with a fake go command and fake test
// binaries: a whole run goes through the engine with neither the go command
// nor a process. The sources are real and instrumented for real; what the
// tests do is described: the functions each test calls (it reaches every
// mutant in them, and infects the weak ones), and which tests a mutant
// fails.
type fakeModule struct {
	t    *testing.T
	root string
	std  string              // a directory of os/exec with a file that imports syscall, as the standard library's does
	pkgs map[string]*fakePkg // by directory, relative to the root
	// fails returns the tests, among those run, that fail with mutant m
	// active; nil means none fail.
	fails func(m instrument.Mutant, run []string) []string
	// hangs reports whether mutant m's runs time out.
	hangs func(m instrument.Mutant) bool
	// enters returns the functions mutant m's runs enter besides those the
	// tests run call (a branch it turns).
	enters func(m instrument.Mutant) []string
	// twinBreaks is a test that fails while the uninstrumented copies of
	// the functions (twins) run, with a mutant or without.
	twinBreaks string
	// twinExits: outside the dry run, the binary exits 1 with no test
	// failing while the copies run (its TestMain checks a function's name).
	twinExits bool
	// needs maps a test to one that must run before it (it prepares what
	// the test uses): without it, the test fails, with a mutant or not.
	needs map[string]string
	// breaks maps a test to one that leaves behind what it trips on, and
	// one that cleans it up: run after the first without the second in
	// between, the test fails, with a mutant or not.
	breaks map[string][2]string
	// noRuntime: the mutant runs write nothing of what they entered (the
	// runtime did not start). reads returns the files (relative to the
	// root) mutant m's runs read.
	noRuntime bool
	reads     func(m instrument.Mutant) []string
	dryFails  []string // tests that fail in the dry run
	dryHangs  bool     // the dry run does not end
	dryOpens  []string // files the dry run's test log says the tests opened
	dryKids   []string // tests that start a process in the dry run ("": the binary does, outside them): its records say that it started one
	// kids reports whether mutant m's runs started a process (KidsMark).
	kids func(m instrument.Mutant) bool
	// exits returns the code mutant m's runs exit with in their first test,
	// before m.Run() returns and writes the test log out (2: a panic, 1:
	// os.Exit), or 0 for runs that get there; a panic follows a test that
	// printed PASS, as m.Run() does, and is noted (PanicMark), with the test
	// log written out before the binary ends (DyingMark).
	// spawns reports whether mutant m's runs
	// start an instrumented process (ChildMark). after returns the code that
	// TestMain's code after m.Run() exits with, or 0 for m.Run()'s.
	exits  func(m instrument.Mutant) int
	spawns func(m instrument.Mutant) bool
	after  func(m instrument.Mutant) int
	// strays reports whether mutant m's runs panic in a goroutine their
	// first test started: exit 2, no mark, nothing recovers it.
	strays func(m instrument.Mutant) bool
	// foreignFails are noted failing after a failing run's tests, before
	// m.Run() returns: tests a test that ran beside them in parallel ran
	// itself (testing.RunTests), not the binary's.
	foreignFails []string
	// dryNoStart: the dry run's binary does not start; dryCancel is called
	// as it starts (an interruption); child returns the records a process
	// the tests started writes, if any.
	dryNoStart bool
	dryCancel  context.CancelFunc
	child      func(e *engine) string
	// compileError names a mutant ("Func Mutator Replacement") whose site
	// the compiler rejects, until it is left out. buildFails is what the go
	// command prints when it builds no binary at all ("ROOT" is the root).
	compileError, buildFails string
	// noStart names a mutant ("Func Mutator Replacement") whose runs do not
	// start (a binary that cannot be executed); flaky, one whose first test
	// run fails in each run of the engine, and whose later ones pass
	// (flaked: it failed, under mu).
	noStart, flaky string
	flaked         bool
	// onRun is called before each mutant run, with how many came before;
	// onStart as it starts, with its package (the directory).
	onRun   func(n int)
	onStart func(rel string)
	// evaluations is how many times the dry run evaluates each site reached.
	evaluations int
	ctx         context.Context   // of the runs; Background if nil
	env         map[string]string // what go env reports, besides GOMOD and the others
	listErr     string            // a package error go list reports for the packages given
	// exportErr is what go list -export prints as it fails; else a package
	// outside the module has its export data at "/export/<path>". exports
	// is what the last run's importer got.
	exportErr string
	exports   map[string]string
	changes   *gitdiff.Changes // what git diff reports; an error if nil

	// runTime is how long a mutant run takes; overlap counts the runs of a
	// package going on at once, most the most there were.
	log     *lockedLog // what the last run logged
	runTime time.Duration
	overlap map[string]int
	most    map[string]int

	mu         sync.Mutex
	e          *engine
	runs       []string // "build p q", "dry p", "run p <func> <mutator> <replacement> <filter>", "base p <filter>"
	flags      []string // "build <go test -c arguments>", "test <dir> <test binary arguments>"
	mutantRuns int
}

type fakePkg struct {
	src       map[string]string    // file name -> source, test files too
	variants  bool                 // list test variants too; external tests import testing
	calls     map[string][]string  // test -> functions it calls
	init      []string             // functions the package initialization calls
	links     []string             // other packages (directories) its test binary links
	durations map[string]float64   // dry-run seconds by test
	subs      map[string][]fakeSub // subtests by test
}

// fakeSub is a subtest: the functions it calls.
type fakeSub struct {
	name  string
	calls []string
}

const fakeModPath = "example.com/m"

func newFake(t *testing.T, pkgs map[string]*fakePkg) *fakeModule {
	t.Helper()
	f := &fakeModule{t: t, root: t.TempDir(), std: t.TempDir(), pkgs: pkgs, evaluations: 1}
	if err := os.WriteFile(filepath.Join(f.std, "exec.go"), []byte("package exec\n\nimport _ \"syscall\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.write("go.mod", "module "+fakeModPath+"\n\ngo 1.27\n")
	for dir, p := range pkgs {
		for name, src := range p.src {
			f.write(path.Join(dir, name), src)
		}
	}
	return f
}

// lockedLog keeps what the engine logs, from any goroutine.
type lockedLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (f *fakeModule) write(rel, src string) {
	f.t.Helper()
	p := filepath.Join(f.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// run runs the engine on the module, the configuration changed by mod.
func (f *fakeModule) run(mod func(*Config)) (*Result, error) {
	f.log = &lockedLog{}
	cfg := Config{Dir: f.root, CacheDir: filepath.Join(f.root, ".gomutator"), Jobs: 2, Log: f.log}
	if mod != nil {
		mod(&cfg)
	}
	e := newEngine(cfg)
	e.goRun, e.runBin = f.goRun, f.runBin
	// The standard library from its source: no export data without go.
	e.importer = func(fset *token.FileSet, exports map[string]string) types.Importer {
		f.mu.Lock()
		f.exports = exports
		f.mu.Unlock()
		return importer.ForCompiler(fset, "source", nil)
	}
	e.diff = func(context.Context, string, string) (*gitdiff.Changes, error) {
		if f.changes == nil {
			return nil, errors.New("git diff: not a git repository")
		}
		return f.changes, nil
	}
	f.mu.Lock()
	f.e, f.runs, f.mutantRuns, f.flaked = e, nil, 0, false
	f.mu.Unlock()
	ctx := f.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return e.run(ctx)
}

// mustRun is run, failing the test on an error.
func (f *fakeModule) mustRun(mod func(*Config)) *Result {
	f.t.Helper()
	res, err := f.run(mod)
	if err != nil {
		f.t.Fatal(err)
	}
	return res
}

func (f *fakeModule) record(s string) {
	f.mu.Lock()
	f.runs = append(f.runs, s)
	f.mu.Unlock()
}

// ran returns the runs recorded that start with prefix, sorted.
func (f *fakeModule) recordFlags(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.flags = append(f.flags, s)
}

// normRootArgs replaces root with ROOT and normalizes path separators inside
// arguments that reference root so test assertions stay OS-independent.
func normRootArgs(args []string, root string) string {
	norm := make([]string, len(args))
	for i, a := range args {
		if strings.Contains(a, root) {
			a = filepath.ToSlash(strings.ReplaceAll(a, root, "ROOT"))
		}
		norm[i] = a
	}
	return strings.Join(norm, " ")
}

// flagged returns the arguments recorded that start with prefix, sorted.
func (f *fakeModule) flagged(prefix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.flags {
		if strings.HasPrefix(r, prefix) {
			out = append(out, r)
		}
	}
	sort.Strings(out)
	return out
}

func (f *fakeModule) ran(prefix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.runs {
		if strings.HasPrefix(r, prefix) {
			out = append(out, r)
		}
	}
	sort.Strings(out)
	return out
}

func (f *fakeModule) goRun(_ context.Context, args ...string) (stdout, stderr []byte, err error) {
	switch args[0] {
	case "env":
		env := map[string]string{"GOMOD": filepath.Join(f.root, "go.mod"), "GOVERSION": "go1.27", "GOROOT": "/goroot", "GOMODCACHE": "/modcache"}
		for _, name := range args[2:] { // the others as the environment has them
			// But GOWORK: the module's workspace is its own (f.env, or the
			// go.work found below), whatever go test's environment names.
			if _, ok := env[name]; !ok && name != "GOWORK" {
				env[name] = os.Getenv(name)
			}
			if name == "GOFLAGS" {
				env[name] = testGoFlags()
			}
		}
		if env["GOWORK"] == "" { // as go finds it: the first go.work from the module up
			for d := f.root; ; d = filepath.Dir(d) {
				if _, err := os.Stat(filepath.Join(d, "go.work")); err == nil {
					env["GOWORK"] = filepath.Join(d, "go.work")
					break
				}
				if filepath.Dir(d) == d {
					break
				}
			}
		}
		maps.Copy(env, f.env)
		b, _ := json.Marshal(env)
		return b, nil, nil
	case "list":
		if slices.Contains(args, "-m") { // the modules of the workspace: its own
			b, _ := json.Marshal(&listModule{Path: fakeModPath, Dir: f.root, Main: true})
			return b, nil, nil
		}
		f.recordFlags("list " + strings.Join(args[1:], " "))
		if f.exportErr != "" && slices.Contains(args, "-export") {
			return nil, []byte(f.exportErr), errors.New("exit status 1")
		}
		if i := slices.Index(args, "-tags"); i >= 0 {
			f.record("tags list " + args[i+1])
		}
		return f.list(args[1:]), nil, nil
	case "test":
		if i := slices.Index(args, "-tags"); i >= 0 {
			f.record("tags test " + args[i+1])
		}
		if out := f.build(args[1:]); out != "" {
			err := errors.New("exit status 1")
			if f.buildFails != "" {
				return nil, []byte(out), err
			}
			event, _ := json.Marshal(map[string]string{"Action": "build-output", "ImportPath": fakeModPath, "Output": out})
			return fmt.Appendf(nil, "%s\n{\"Action\":\"build-fail\",\"ImportPath\":%q}\n", event, fakeModPath), nil, err
		}
		return nil, nil, nil
	}
	return nil, []byte("unexpected"), fmt.Errorf("fake go %v", args)
}

// list answers go list -e -deps -test -json=... patterns.
func (f *fakeModule) list(args []string) []byte {
	var patterns []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-tags":
			i++
		case !strings.HasPrefix(a, "-"):
			patterns = append(patterns, a)
		}
	}
	given := map[string]bool{}
	for dir := range f.pkgs {
		for _, p := range patterns {
			if matchPkg(p, fakeModPath+"/"+dir, fakeModPath) {
				given[dir] = true
			}
		}
	}
	var out []byte
	emit := func(p *listPkg) {
		b, _ := json.Marshal(p)
		out = append(out, b...)
	}
	if slices.Contains(args, "-export") {
		for _, p := range patterns {
			if !strings.HasPrefix(p, fakeModPath+"/") {
				emit(&listPkg{ImportPath: p, Export: "/export/" + p})
			}
		}
	}
	main := &listModule{Path: fakeModPath, Main: true}
	for _, dir := range slices.Sorted(maps.Keys(f.pkgs)) {
		p := f.pkgs[dir]
		linked := false
		for g := range given {
			linked = linked || slices.Contains(f.pkgs[g].links, dir)
		}
		if !given[dir] && !linked {
			continue
		}
		lp := &listPkg{ImportPath: fakeModPath + "/" + dir, Name: path.Base(dir), Dir: filepath.Join(f.root, dir), Module: main, DepOnly: !given[dir]}
		if f.listErr != "" && given[dir] {
			lp.Error = &struct{ Err string }{f.listErr}
		}
		for _, name := range slices.Sorted(maps.Keys(p.src)) {
			switch {
			case !strings.HasSuffix(name, "_test.go") && strings.Contains(p.src[name], `import "C"`):
				lp.CgoFiles = append(lp.CgoFiles, name)
			case !strings.HasSuffix(name, "_test.go"):
				lp.GoFiles = append(lp.GoFiles, name)
				if strings.Contains(p.src[name], `"os/exec"`) && !slices.Contains(lp.Imports, "os/exec") {
					lp.Imports = append(lp.Imports, "os/exec")
					lp.Deps = append(lp.Deps, "os/exec", "syscall")
				}
			case strings.Contains(p.src[name], "package "+lp.Name+"_test"):
				lp.XTestGoFiles = append(lp.XTestGoFiles, name)
			default:
				lp.TestGoFiles = append(lp.TestGoFiles, name)
			}
		}
		emit(lp)
		if given[dir] && slices.Contains(args, "-test") {
			if p.variants && len(lp.TestGoFiles) > 0 {
				v := *lp
				v.ForTest, v.ImportPath = lp.ImportPath, lp.ImportPath+" ["+lp.ImportPath+".test]"
				v.GoFiles = slices.Concat(lp.GoFiles, lp.TestGoFiles)
				emit(&v)
			}
			if p.variants && len(lp.XTestGoFiles) > 0 {
				emit(&listPkg{ImportPath: lp.ImportPath + "_test [" + lp.ImportPath + ".test]", ForTest: lp.ImportPath,
					Name: lp.Name + "_test", Dir: lp.Dir, Module: main, GoFiles: lp.XTestGoFiles,
					Deps: slices.Concat(rtsrc.HostImports, []string{"testing"})})
			}
			deps := []string{lp.ImportPath, "testing"}
			for _, l := range p.links {
				deps = append(deps, fakeModPath+"/"+l)
			}
			emit(testMainRow(lp.ImportPath, lp.Dir, main, deps...))
		}
	}
	if !slices.Contains(args, "-export") && !slices.Contains(args, "-find") {
		// What makes the packages that import it depend on syscall in
		// every build (alwaysSys reads its file).
		emit(&listPkg{ImportPath: "os/exec", Name: "exec", Dir: f.std, GoFiles: []string{"exec.go"}, Deps: []string{"syscall"}, Standard: true, DepOnly: true})
	}
	return out
}

// build answers go test -c -o dir/ packages: an empty file per binary, but
// for the package compileError is in, which gets the compiler's errors.
func (f *fakeModule) build(args []string) (stderr string) {
	var dir string
	var pkgs []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-o":
			i++
			dir = args[i]
		case a == "-tags":
			i++
		case !strings.HasPrefix(a, "-"):
			pkgs = append(pkgs, a)
		}
	}
	f.record("build " + strings.Join(pkgs, " "))
	f.recordFlags("build " + normRootArgs(args, f.root))
	if f.buildFails != "" {
		return strings.ReplaceAll(f.buildFails, "ROOT", f.root)
	}
	out, rel := f.rejected()
	for _, ip := range pkgs {
		if out != "" && path.Dir(rel) == strings.TrimPrefix(ip, fakeModPath+"/") {
			continue
		}
		p := filepath.Join(dir, binaryName(ip))
		if !filepath.IsAbs(p) {
			// The go command runs in the module root (execGo), which a
			// broken -o of a mutant run of these tests must not escape
			// into the package directory.
			p = filepath.Join(f.root, p)
		}
		if err := os.WriteFile(p, nil, 0o755); err != nil {
			f.t.Fatal(err)
		}
	}
	return out
}

// rejected returns the compiler's error for the site of compileError while
// its overlay renders it ("<overlay file>:line:col: ..."), and the file.
func (f *fakeModule) rejected() (out, rel string) {
	if f.compileError == "" {
		return "", ""
	}
	f.mu.Lock()
	e := f.e
	f.mu.Unlock()
	for _, fs := range e.fileByRel {
		for _, m := range fs.Mutants {
			if m.Func+" "+m.Mutator+" "+m.Replacement != f.compileError || m.CompileError {
				continue
			}
			out := e.overlay[filepath.Join(f.root, filepath.FromSlash(fs.Rel))]
			b, err := os.ReadFile(out)
			if err != nil {
				f.t.Fatal(err)
			}
			i := strings.Index(string(b), fmt.Sprintf(".V(%d, ", m.Local))
			if i < 0 {
				return "", ""
			}
			line := strings.Count(string(b[:i]), "\n") + 1
			col := i - strings.LastIndexByte(string(b[:i]), '\n')
			pos := fmt.Sprintf("%s:%d:%d: ", out, line, col)
			return "# " + fakeModPath + "\n" + pos + "cannot use x (untyped string constant) as int value\n" + pos + "another error\n", fs.Rel
		}
	}
	return "", ""
}

var fakeTestFunc = regexp.MustCompile(`(?m)^func ((?:Test|Example|Fuzz)\w*)\(`)

// tests returns the tests of package dir, in the order go test runs them.
func (f *fakeModule) tests(dir string) []string {
	p := f.pkgs[dir]
	var out []string
	for _, name := range slices.Sorted(maps.Keys(p.src)) {
		if strings.HasSuffix(name, "_test.go") {
			for _, m := range fakeTestFunc.FindAllStringSubmatch(p.src[name], -1) {
				out = append(out, m[1])
			}
		}
	}
	return out
}

// runBin runs a fake test binary of the package in dir: a dry run writes the
// records the runtime would, a mutant run fails the tests fails says.
func (f *fakeModule) runBin(ctx context.Context, bin string, args []string, dir string, env []string, timeout time.Duration) *procResult {
	if _, err := os.Stat(bin); bin == "" || err != nil {
		f.t.Errorf("no test binary %q for %s", bin, dir)
	}
	f.mu.Lock()
	e := f.e
	f.mu.Unlock()
	rel, err := filepath.Rel(f.root, dir)
	if err != nil {
		f.t.Error(err)
	}
	rel = filepath.ToSlash(rel)
	f.recordFlags("test " + rel + " " + normRootArgs(args, f.root))
	f.recordFlags(fmt.Sprintf("timeout %s %s %s", rel, strings.Join(slices.DeleteFunc(slices.Clone(args), func(a string) bool { return !strings.HasPrefix(a, "-test.run=") }), " "), timeout.Round(time.Millisecond)))
	filter, full, short := ".*", "", false
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, "-test.run="); ok {
			full = v
			filter, _, _ = strings.Cut(v, "$/") // the top-level part of a subtest filter
			if !strings.HasSuffix(filter, "$") {
				filter += "$"
			}
		}
		short = short || a == "-test.short"
		if n, ok := strings.CutPrefix(a, "-test.cpu="); ok {
			f.record("cpu " + rel + " " + n)
		}
	}
	if short {
		f.record("short " + rel)
	}
	re := regexp.MustCompile(filter)
	var run []string
	for _, t := range f.tests(rel) {
		if re.MatchString(t) {
			run = append(run, t)
		}
	}
	getenv := func(name string) string {
		for _, kv := range slices.Backward(env) {
			if v, ok := strings.CutPrefix(kv, name+"="); ok {
				return v
			}
		}
		return ""
	}
	res := &procResult{}
	w := &lineWriter{res: res}
	switch {
	case getenv("GOMUTATOR_MODE") == "dry" && f.dryHangs:
		f.record(fmt.Sprintf("dry %s hangs, killed after %s", rel, timeout))
		return &procResult{exit: -1, timedOut: true}
	case getenv("GOMUTATOR_MODE") == "dry" && (f.dryNoStart || f.dryCancel != nil):
		err := errors.New("exec format error")
		if f.dryCancel != nil {
			f.dryCancel()
			err = ctx.Err()
		}
		return &procResult{exit: -1, err: err}
	case getenv("GOMUTATOR_MODE") == "dry":
		f.record("dry " + rel)
		var opened strings.Builder
		for _, p := range f.dryOpens {
			opened.WriteString("open " + filepath.Join(f.root, p) + "\n")
		}
		f.testLog(args, opened.String())
		if err := f.dry(e, rel, run, getenv("GOMUTATOR_OUT")); err != nil {
			f.t.Error(err)
		}
		if f.child != nil {
			if err := os.WriteFile(getenv("GOMUTATOR_OUT")+".child.1", []byte(f.child(e)), 0o644); err != nil {
				f.t.Error(err)
			}
		}
		for _, t := range run {
			if slices.Contains(f.dryFails, t) {
				_, _ = fmt.Fprintf(w, "--- FAIL: %s (0.00s)\n", t)
				res.exit = 1
			}
		}
	case getenv("GOMUTATOR_ACTIVE") != "":
		file, local, _ := strings.Cut(getenv("GOMUTATOR_ACTIVE"), "#")
		l, _ := strconv.Atoi(local)
		var m instrument.Mutant
		for _, x := range e.fileByRel[file].Mutants {
			if x.Local == l {
				m = x
			}
		}
		f.record(fmt.Sprintf("run %s %s %s %s %s", rel, m.Func, m.Mutator, m.Replacement, full))
		f.record(fmt.Sprintf("limit %s %s %s %s", m.Func, m.Mutator, m.Replacement, getenv("GOMUTATOR_HITLIMIT")))
		f.mu.Lock()
		n := f.mutantRuns
		f.mutantRuns++
		if f.overlap == nil {
			f.overlap, f.most = map[string]int{}, map[string]int{}
		}
		f.overlap[rel]++
		f.most[rel] = max(f.most[rel], f.overlap[rel])
		f.mu.Unlock()
		defer func() {
			f.mu.Lock()
			f.overlap[rel]--
			f.mu.Unlock()
		}()
		if f.onStart != nil {
			f.onStart(rel)
		}
		time.Sleep(f.runTime)
		if f.onRun != nil {
			f.onRun(n)
		}
		if ctx.Err() != nil {
			return &procResult{exit: -1, err: ctx.Err()}
		}
		id := m.Func + " " + m.Mutator + " " + m.Replacement
		if id == f.noStart {
			return &procResult{exit: -1, err: errors.New("exec format error")}
		}
		if id == f.flaky && len(run) > 0 {
			// Not by the last of f.runs: another worker's run records there
			// between this run's record and here.
			f.mu.Lock()
			first := !f.flaked
			f.flaked = true
			f.mu.Unlock()
			if first {
				if entered := getenv("GOMUTATOR_ENTERED"); entered != "" && !f.noRuntime {
					f.writeEntered(e, rel, m, run, entered)
					f.note(entered, rtsrc.FailMark+" "+run[0])
				}
				_, _ = fmt.Fprintf(w, "--- FAIL: %s (0.00s)\nFAIL\n", run[0])
				res.exit = 1
				return res
			}
		}
		entered := getenv("GOMUTATOR_ENTERED")
		if entered != "" && !f.noRuntime {
			f.writeEntered(e, rel, m, run, entered)
		}
		if f.hangs != nil && f.hangs(m) {
			return &procResult{exit: -1, timedOut: true} // what it entered is written
		}
		if f.strays != nil && f.strays(m) && len(run) > 0 {
			_, _ = fmt.Fprintf(w, "panic: boom\n\ngoroutine 7 [running]:\n")
			res.exit = 2
			return res
		}
		var log strings.Builder // written out as m.Run() returns, as testing does
		if f.reads != nil {
			for _, p := range f.reads(m) {
				log.WriteString("open " + filepath.Join(f.root, p) + "\n")
			}
		}
		if f.exits != nil && f.exits(m) != 0 && len(run) > 0 {
			if res.exit = f.exits(m); res.exit == 2 {
				// The runtime notes the panic, and writes the test log out
				// as the top-level test's cleanups end (rt.watchFailure).
				if entered != "" && !f.noRuntime {
					f.note(entered, rtsrc.PanicMark+" "+run[0])
					f.testLog(args, log.String())
					f.note(entered, rtsrc.DyingMark)
				}
				_, _ = fmt.Fprintf(w, "PASS\n--- FAIL: %s (0.00s)\npanic: boom\n", run[0])
			}
			return res
		}
		f.testLog(args, log.String())
		var failing []string
		if f.fails != nil {
			failing = f.fails(m, run)
		}
		if getenv("GOMUTATOR_NOTWIN") == "" {
			failing = append(failing, f.twinBreaks)
		}
		failing = append(failing, f.unprepared(run)...)
		for _, t := range run {
			if slices.Contains(failing, t) {
				noteFail := func(name string) { // as the test's cleanup does (watchFailure); no example has one
					if entered != "" && !f.noRuntime && !strings.HasPrefix(name, "Example") {
						f.note(entered, rtsrc.FailMark+" "+name)
					}
				}
				if subs := f.pkgs[rel].subs[t]; len(subs) > 0 {
					noteFail(t + "/" + subs[0].name)
					_, _ = fmt.Fprintf(w, "    --- FAIL: %s/%s (0.00s)\n", t, subs[0].name)
				}
				noteFail(t)
				_, _ = fmt.Fprintf(w, "--- FAIL: %s (0.00s)\n", t)
				res.exit = 1
				break // -test.failfast
			}
			_, _ = fmt.Fprintf(w, "--- PASS: %s (0.00s)\n", t)
		}
		if res.exit != 0 && entered != "" && !f.noRuntime {
			for _, name := range f.foreignFails {
				f.note(entered, rtsrc.FailMark+" "+name)
			}
		}
		_, _ = fmt.Fprintln(w, map[int]string{0: "PASS", 1: "FAIL"}[res.exit]) // m.Run() returns
		if entered != "" && !f.noRuntime {
			f.note(entered, fmt.Sprintf("%s %d", rtsrc.RanMark, res.exit))
		}
		if f.twinExits && getenv("GOMUTATOR_NOTWIN") == "" {
			res.exit = 1
		}
		if f.after != nil && f.after(m) != 0 {
			res.exit = f.after(m)
		}
		if entered != "" && !f.noRuntime { // TestMain's os.Exit
			if f.kids != nil && f.kids(m) {
				f.note(entered, rtsrc.KidsMark)
			}
			b, _ := os.ReadFile(entered)
			f.note(entered, fmt.Sprintf("%s %d", rtsrc.EndMark, strings.Count(string(b), "\n")))
		}
	default:
		twins := getenv("GOMUTATOR_NOTWIN") == ""
		f.record(fmt.Sprintf("base %s %s twins %v", rel, full, twins))
		for _, t := range run {
			if t == f.twinBreaks && twins || slices.Contains(f.unprepared(run), t) {
				_, _ = fmt.Fprintf(w, "--- FAIL: %s (0.00s)\n", t)
				res.exit = 1
				break
			}
			_, _ = fmt.Fprintf(w, "--- PASS: %s (0.00s)\n", t)
		}
		if f.twinExits && twins {
			res.exit = 1
		}
	}
	return res
}

// testLog writes the test log of a run with args, if it asks for one: the
// header testing writes, then log.
func (f *fakeModule) testLog(args []string, log string) {
	for _, a := range args {
		if path, ok := strings.CutPrefix(a, "-test.testlogfile="); ok {
			if err := os.WriteFile(path, []byte("# test log\n"+log), 0o644); err != nil {
				f.t.Error(err)
			}
		}
	}
}

// writeEntered writes what the runtime would to GOMUTATOR_ENTERED for a run
// of the tests run of package rel with mutant m: the scopes of the functions
// they call, the initialization calls and m's runs enter.
func (f *fakeModule) writeEntered(e *engine, rel string, m instrument.Mutant, run []string, out string) {
	fns := slices.Clone(f.pkgs[rel].init)
	for _, t := range run {
		fns = append(fns, f.pkgs[rel].calls[t]...)
	}
	if f.enters != nil {
		fns = append(fns, f.enters(m)...)
	}
	var b strings.Builder
	if f.spawns != nil && f.spawns(m) {
		b.WriteString(rtsrc.ChildMark + "\n")
	}
	for _, fs := range e.fileByRel {
		for _, sc := range fs.Scopes {
			if sc.Probe >= 0 && slices.Contains(fns, sc.Name) {
				fmt.Fprintf(&b, "%s %d\n", fs.Rel, sc.Probe)
			}
		}
	}
	if err := os.WriteFile(out, []byte(b.String()), 0o644); err != nil {
		f.t.Error(err)
	}
}

// note appends a line the runtime writes to GOMUTATOR_ENTERED: as m.Run()
// returns (RanMark), as the process ends (EndMark).
func (f *fakeModule) note(out, line string) {
	file, err := os.OpenFile(out, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		f.t.Error(err)
		return
	}
	defer func() { _ = file.Close() }()
	if _, err := fmt.Fprintln(file, line); err != nil {
		f.t.Error(err)
	}
}

// unprepared returns the tests of run that fail for want of the test they
// need before them, or after one that breaks them.
func (f *fakeModule) unprepared(run []string) []string {
	var out []string
	for i, t := range run {
		if n, ok := f.needs[t]; ok && !slices.Contains(run[:i], n) {
			out = append(out, t)
		}
		if b, ok := f.breaks[t]; ok {
			if j := slices.Index(run[:i], b[0]); j >= 0 && !slices.Contains(run[j:i], b[1]) {
				out = append(out, t)
			}
		}
	}
	return out
}

// dry writes the records of a dry run of the tests run of package rel to
// out: each test reaches the mutants of the functions it calls, and infects
// the weak ones; initialization, those of the functions init calls.
func (f *fakeModule) dry(e *engine, rel string, run []string, out string) error {
	p := f.pkgs[rel]
	var files []*FileState
	for _, dir := range append([]string{rel}, p.links...) {
		files = append(files, e.pkgs[fakeModPath+"/"+dir].files...)
	}
	var b strings.Builder
	for i, fs := range files {
		fmt.Fprintf(&b, "F %d %s\n", i, fs.Rel)
	}
	calls := func(fns []string) {
		for i, fs := range files {
			for _, st := range fakeSites(fs.Mutants) {
				if !slices.Contains(fns, st[0].Func) {
					continue
				}
				// As the runtime does: the site's mutants reached at once.
				fmt.Fprintf(&b, "H %d %d %d\n", i, st[0].Local, len(st))
				for _, m := range st {
					if m.Weak {
						fmt.Fprintf(&b, "I %d %d 1\n", i, m.Local)
					}
				}
			}
			for _, s := range fs.Scopes {
				if s.Probe >= 0 && slices.Contains(fns, s.Name) {
					fmt.Fprintf(&b, "S %d %d 1\n", i, s.Probe)
				}
			}
		}
	}
	calls(p.init)
	for _, t := range run {
		// As the runtime credits them: the test with everything its
		// subtests did.
		all := slices.Clone(p.calls[t])
		for _, sub := range p.subs[t] {
			all = append(all, sub.calls...)
		}
		fmt.Fprintf(&b, "T %s\n", t)
		calls(all)
	}
	if slices.ContainsFunc(f.dryKids, func(t string) bool { return t == "" || slices.Contains(run, t) }) {
		b.WriteString("K\n")
	}
	// How long they ran, as the host times them.
	for _, t := range run {
		fmt.Fprintf(&b, "D %d %s\n", time.Duration(p.durations[t]*float64(time.Second)), t)
	}
	// As the runtime does: a site's evaluations counted at its first mutant.
	for i, fs := range files {
		for _, st := range fakeSites(fs.Mutants) {
			fmt.Fprintf(&b, "C %d %d %d\n", i, st[0].Local, f.evaluations)
		}
	}
	for _, t := range run {
		if slices.Contains(f.dryFails, t) && !strings.HasPrefix(t, "Example") {
			fmt.Fprintf(&b, "X %s\n", t)
		}
	}
	b.WriteString("E\n")
	w, err := os.Create(out)
	if err != nil {
		return err
	}
	bw := bufio.NewWriter(w)
	_, _ = bw.WriteString(b.String())
	if err := bw.Flush(); err != nil {
		return err
	}
	return w.Close()
}

// fakeSites groups the mutants of a file that are left in by site: mutants
// of one site have consecutive indices and the same position.
func fakeSites(ms []instrument.Mutant) [][]instrument.Mutant {
	var live []instrument.Mutant
	for _, m := range ms {
		if m.Local >= 0 {
			live = append(live, m)
		}
	}
	slices.SortFunc(live, func(a, b instrument.Mutant) int { return a.Local - b.Local })
	var out [][]instrument.Mutant
	for _, m := range live {
		if n := len(out); n > 0 {
			last := out[n-1][len(out[n-1])-1]
			if last.Local+1 == m.Local && last.Line == m.Line && last.Col == m.Col && last.EndLine == m.EndLine && last.EndCol == m.EndCol {
				out[n-1] = append(out[n-1], m)
				continue
			}
		}
		out = append(out, []instrument.Mutant{m})
	}
	return out
}

// calc is a package Add and Pos with tests that call both.
func calc() *fakePkg {
	return &fakePkg{
		src: map[string]string{
			"calc.go":      "package calc\n\nfunc Add(a, b int) int { return a + b }\n\nfunc Pos(a int) bool { return a > 0 }\n",
			"calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {}\n\nfunc TestPos(t *testing.T) {}\n",
		},
		calls:     map[string][]string{"TestAdd": {"Add"}, "TestPos": {"Pos"}},
		durations: map[string]float64{"TestAdd": 0.01, "TestPos": 0.02},
	}
}

// TestFakeRun: a cold run of a module through the fake go command and test
// binaries: the dry run's coverage, and each mutant killed by the tests that
// fail it.
func TestFakeRun(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.fails = func(m instrument.Mutant, run []string) []string {
		if m.Func == "Add" && m.Mutator == "ArithmeticOperator" {
			return []string{"TestAdd"}
		}
		return nil
	}
	res := f.mustRun(nil)
	got := map[string]string{}
	for _, m := range res.Mutants {
		got[m.Func+" "+m.Mutator+" "+m.Replacement] = m.Status + " " + strings.Join(m.KilledBy, ",") + " " + strings.Join(m.CoveredBy, ",")
	}
	for k, want := range map[string]string{
		"Add ArithmeticOperator a - b": "Killed example.com/m/calc#TestAdd example.com/m/calc#TestAdd",
		"Add FnValue return 0":         "Survived  example.com/m/calc#TestAdd",
		"Pos EqualityOperator a >= 0":  "Survived  example.com/m/calc#TestPos",
	} {
		if got[k] != want {
			t.Errorf("%s: %q, want %q", k, got[k], want)
		}
	}
	if fmt.Sprint(f.ran("build")) != "[build example.com/m/calc]" || fmt.Sprint(f.ran("dry")) != "[dry calc]" {
		t.Errorf("runs %v", f.runs)
	}
	// Without the mutant, the killer alone, once (with the copies): no
	// selection of more tests to check.
	if got := fmt.Sprint(f.ran("base ")); got != "[base calc ^(TestAdd)$ twins true]" {
		t.Errorf("runs without a mutant %s", got)
	}
	// One run per mutant, and one more to confirm a kill.
	if res.Ran == 0 || res.Ran+1 != len(f.ran("run ")) {
		t.Errorf("ran %d mutants, %d runs", res.Ran, len(f.ran("run ")))
	}
	// Every process counts: the dry run, the mutant runs, the checks without
	// a mutant.
	if n := len(f.ran("dry")) + len(f.ran("run ")) + len(f.ran("base ")); res.Processes != n {
		t.Errorf("%d processes, %d runs", res.Processes, n)
	}
	// A cold run goes through every phase, and reports the time of each.
	if tm := res.Timing; tm.List <= 0 || tm.Instrument <= 0 || tm.Build <= 0 || tm.DryRun <= 0 || tm.Mutants <= 0 {
		t.Errorf("timing %+v", tm)
	}
}
