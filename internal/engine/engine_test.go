package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
)

// shop copies the fixture module into a temporary git repository.
func shop(t *testing.T) string {
	t.Helper()
	return fixture(t, "shop")
}

// fixture copies the module testdata/name into a temporary git repository.
func fixture(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../testdata/"+name)); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "init", "-q")
	git(t, dir, "add", "-A")
	git(t, dir, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-qm", "init")
	return dir
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func run(t *testing.T, dir string, mod func(*Config)) *Result {
	t.Helper()
	cfg := Config{Dir: dir, CacheDir: filepath.Join(dir, ".gomutator"), Jobs: 4}
	if mod != nil {
		mod(&cfg)
	}
	res, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func edit(t *testing.T, path, old, new string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), old) {
		t.Fatalf("%s does not contain %q", path, old)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(b), old, new, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// find returns the verdict of the mutant of fn by mutator with the replacement.
func find(t *testing.T, r *Result, fn, mutator, replacement string) *MutantResult {
	t.Helper()
	for _, m := range r.Mutants {
		if m.Func == fn && m.Mutator == mutator && m.Replacement == replacement {
			return m
		}
	}
	t.Fatalf("no %s mutant %q in %s", mutator, replacement, fn)
	return nil
}

func verdicts(r *Result) map[string]string {
	v := map[string]string{}
	for _, m := range r.Mutants {
		v[m.Key] = m.Status + "/" + m.Reason
	}
	return v
}

func sameVerdicts(t *testing.T, got, want *Result) {
	t.Helper()
	g, w := verdicts(got), verdicts(want)
	if len(g) != len(w) {
		t.Errorf("mutant count %d, want %d", len(g), len(w))
	}
	for k, s := range w {
		if g[k] != s {
			t.Errorf("mutant %s: %s, want %s", k, g[k], s)
		}
	}
}

func TestShop(t *testing.T) {
	slow(t)
	dir := shop(t)
	cold := run(t, dir, nil)

	checks := []struct{ fn, mutator, replacement, status, reason string }{
		{"Discount", "EqualityOperator", "qty > 10", Survived, ReasonNotInfected},
		{"Discount", "EqualityOperator", "qty < 10", Killed, ""},
		{"Label", "MethodExpression", "strings.ToLower(s)", Survived, ""},
		{"Tax", "ArithmeticOperator", "amount / 8", NoCoverage, ""},
		{"(*Cart).Empty", "FnValue", "return true", Survived, ""},
		// Evaluation that a mutant skips is observable: these must run.
		{"Both", "LogicalOperator", "on || c.Ok()", Killed, ""},
		{"Branch", "ConditionalExpression", "true", Killed, ""},
		{"Trim", "MethodExpression", "s", Killed, ""},
		{"Greeting", "MethodExpression", "strings.HasSuffix(greeting, \"hello\")", Killed, ""},
	}
	for _, c := range checks {
		m := find(t, cold, c.fn, c.mutator, c.replacement)
		if m.Status != c.status || m.Reason != c.reason {
			t.Errorf("%s %s %q: %s/%s, want %s/%s", c.fn, c.mutator, c.replacement, m.Status, m.Reason, c.status, c.reason)
		}
	}
	if find(t, cold, "Both", "LogicalOperator", "on || c.Ok()").Weak {
		t.Error("a swap that skips a call must not be decided by weak mutation")
	}
	// A variable initializer runs before the tests: only the tests that run
	// a reader of the variable cover its mutants, unless a test names it.
	coverage := map[string]map[string]bool{}
	for _, m := range cold.Mutants {
		if m.Func != "var:units" && m.Func != "var:sizes" {
			continue
		}
		var names []string
		for _, id := range m.CoveredBy {
			names = append(names, id[strings.IndexByte(id, '#')+1:])
		}
		if coverage[m.Func] == nil {
			coverage[m.Func] = map[string]bool{}
		}
		coverage[m.Func][strings.Join(names, ",")] = true
		if want := m.Original == `"tea"` || m.Original == `"cup"` || m.Original == `"L"`; want != (m.Status == Killed) {
			t.Errorf("%s %s: %s", m.Func, m.Original, m.Status)
		}
	}
	if got := keysOf(coverage["var:units"]); strings.Join(got, ";") != "TestUnit" {
		t.Errorf("units covered by %q", got)
	}
	if got := keysOf(coverage["var:sizes"]); strings.Join(got, ";") != "TestCount,TestLargest,TestUnit" {
		t.Errorf("sizes covered by %q", got)
	}

	again := run(t, dir, nil)
	if again.Ran != 0 || again.Decided != 0 {
		t.Errorf("unchanged rerun ran %d and decided %d mutants", again.Ran, again.Decided)
	}
	sameVerdicts(t, again, cold)

	// Changing an embedded file changes what Greeting does.
	if err := os.WriteFile(filepath.Join(dir, "order", "greeting.txt"), []byte("hello hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	embed := run(t, dir, nil)
	if m := find(t, embed, "Greeting", "MethodExpression", "strings.HasSuffix(greeting, \"hello\")"); m.Status != Survived {
		t.Errorf("after editing the embedded file: %s, want Survived", m.Status)
	}
}

func TestSinceThenFull(t *testing.T) {
	slow(t)
	dir := shop(t)
	edit(t, filepath.Join(dir, "price", "price.go"), "if qty >= 10 {", "if qty >= 10 && qty > 0 {")
	since := run(t, dir, func(c *Config) { c.Since = "HEAD" })
	for _, m := range since.Mutants {
		if m.InScope && (m.File != "price/price.go" || m.Func != "Discount") {
			t.Errorf("mutant outside the diff in scope: %+v", m.Mutant)
		}
	}
	if since.Ran == 0 {
		t.Fatal("--since ran nothing")
	}
	// The snapshot holds verdicts only for the diff: a full run must not
	// take its shortcut.
	full := run(t, dir, nil)
	if full.Ran == 0 {
		t.Error("full run after --since ran nothing")
	}
	for _, m := range full.Mutants {
		if m.Status == Pending {
			t.Errorf("pending after a full run: %+v", m.Mutant)
		}
	}
	cold := run(t, dir, func(c *Config) { c.NoCache = true; c.CacheDir = filepath.Join(dir, ".cold") })
	sameVerdicts(t, full, cold)

	// A test weakened outside the diff: the next full run notices.
	edit(t, filepath.Join(dir, "price", "price_test.go"), "Discount(20) != 10 || ", "")
	weakened := run(t, dir, nil)
	cold = run(t, dir, func(c *Config) { c.NoCache = true; c.CacheDir = filepath.Join(dir, ".cold") })
	sameVerdicts(t, weakened, cold)
}

// TestSameBinaryNames: two packages whose test binaries have the same file
// name, built at different times (the dry run of the changed test, then the
// packages whose mutants run), keep their own binaries.
func TestSameBinaryNames(t *testing.T) {
	slow(t)
	dir := module(t, map[string]string{
		"a/foo/foo.go":      "package foo\n\nfunc Add(x, y int) int { return x + y }\n",
		"a/foo/foo_test.go": "package foo\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal(Add(1, 2))\n\t}\n}\n",
		"b/foo/foo.go":      "package foo\n\nfunc Sub(x, y int) int { return x - y }\n",
		"b/foo/foo_test.go": "package foo\n\nimport \"testing\"\n\nfunc TestSub(t *testing.T) {\n\tif Sub(3, 1) != 2 {\n\t\tt.Fatal(Sub(3, 1))\n\t}\n}\n",
	})
	edit(t, filepath.Join(dir, "a", "foo", "foo.go"), "x + y", "y + x")
	run(t, dir, func(c *Config) { c.Since = "HEAD" })
	edit(t, filepath.Join(dir, "a", "foo", "foo_test.go"), "t.Fatal(Add(1, 2))", "t.Fatal(Add(1, 2), \"changed\")")
	full := run(t, dir, nil)
	cold := run(t, dir, func(c *Config) { c.NoCache = true; c.CacheDir = filepath.Join(dir, ".cold") })
	sameVerdicts(t, full, cold)
	if m := find(t, cold, "Add", "ArithmeticOperator", "y - x"); m.Status != Killed {
		t.Errorf("Add + -> -: %s", m.Status)
	}
}

// TestInitChangeCollectsAgain: a change in what initialization runs is seen
// by every test of the binary.
func TestInitChangeCollectsAgain(t *testing.T) {
	slow(t)
	dir := module(t, map[string]string{
		"calc/calc.go":      "package calc\n\nvar Ready bool\n\nfunc init() { setup() }\n\nfunc setup() { Ready = true }\n\nfunc plus(a, b int) int { return a + b }\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestReady(t *testing.T) {\n\tif !Ready {\n\t\tt.Fatal(\"not ready\")\n\t}\n}\n",
	})
	run(t, dir, nil)
	edit(t, filepath.Join(dir, "calc", "calc.go"), "Ready = true", "Ready = plus(4, 1) == 5")
	incr := run(t, dir, nil)
	cold := run(t, dir, func(c *Config) { c.NoCache = true; c.CacheDir = filepath.Join(dir, ".cold") })
	sameVerdicts(t, incr, cold)
	if m := find(t, incr, "plus", "ArithmeticOperator", "a - b"); m.Status != Killed {
		t.Errorf("plus + -> - after the change: %s", m.Status)
	}
}

// module writes files into a new module (the go.mod of testdata/shop) in a
// temporary git repository.
func module(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	mod, err := os.ReadFile("../../testdata/shop/go.mod")
	if err != nil {
		t.Fatal(err)
	}
	files["go.mod"] = strings.Replace(string(mod), "example.com/shop", "example.com/m", 1)
	for rel, src := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(t, dir, "init", "-q")
	git(t, dir, "add", "-A")
	git(t, dir, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-qm", "init")
	return dir
}

func TestGeneratedTestMainFailsWithoutRecords(t *testing.T) {
	dir := shop(t)
	run(t, dir, func(c *Config) { c.Patterns = []string{"./order"} })
	bins, _ := filepath.Glob(filepath.Join(dir, ".gomutator", "bin", "*", "order.test"))
	if len(bins) != 1 {
		t.Fatalf("binaries %v", bins)
	}
	cmd := exec.Command(bins[0], "-test.run=^TestSum$")
	cmd.Dir = filepath.Join(dir, "order")
	cmd.Env = append(os.Environ(), "GOMUTATOR_MODE=dry", "GOMUTATOR_OUT="+filepath.Join(dir, "missing", "out.txt"))
	err := cmd.Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() == 0 {
		t.Fatalf("exit = %v, want a failure when the records cannot be written", err)
	}
}

func TestMatchPkg(t *testing.T) {
	for _, c := range []struct {
		pattern, ip string
		want        bool
	}{
		{"all", "m/a", true},
		{"./infra/...", "m/infra/db", true},
		{"./infra/...", "m/pkg", false},
		{"m/infra/...", "m/infra", true},
		{"m/*/db", "m/infra/db", true},
		{"m/pkg", "m/pkg", true},
	} {
		if got := matchPkg(c.pattern, c.ip, "m"); got != c.want {
			t.Errorf("matchPkg(%q, %q) = %v", c.pattern, c.ip, got)
		}
	}
}

func TestSerialOn(t *testing.T) {
	dir := shop(t)
	res := run(t, dir, func(c *Config) { c.Patterns = []string{"./cart"}; c.SerialOn = []string{"./price"} })
	for _, m := range res.Mutants {
		if m.File != "cart/cart.go" {
			t.Errorf("probed package mutated: %+v", m.Mutant)
		}
	}
	sum := res.Tests[testID("example.com/shop/cart", "TestSum")]
	if sum == nil || !contains(sum.Scopes, "price/price.go#Total") {
		t.Fatalf("TestSum's scopes lack price.Total: %+v", sum)
	}
	e := &engine{next: &Snapshot{Tests: res.Tests}, sharedDirs: map[string]bool{"price": true}, serialAll: map[string]bool{}}
	if !e.needsLock("example.com/shop/cart", []string{"TestSum"}) {
		t.Error("a run of a test calling price does not lock")
	}
	if e.needsLock("example.com/shop/cart", []string{"TestEmpty"}) {
		t.Error("a run of a test not calling price locks")
	}
}

type cancelOn struct {
	text   string
	cancel context.CancelFunc
}

func (c *cancelOn) Write(p []byte) (int, error) {
	if strings.Contains(string(p), c.text) {
		c.cancel()
	}
	return len(p), nil
}

func TestInterruptedRunKeepsNoFalseVerdicts(t *testing.T) {
	slow(t)
	dir := shop(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := Config{Dir: dir, CacheDir: filepath.Join(dir, ".gomutator"), Jobs: 2, Log: &cancelOn{"running", cancel}}
	if _, err := Run(ctx, cfg); err == nil {
		t.Fatal("interrupted run returned no error")
	}
	if _, err := os.Stat(filepath.Join(dir, ".gomutator", "snapshot.json")); err != nil {
		t.Fatalf("no snapshot after the interruption: %v", err)
	}
	resumed := run(t, dir, nil)
	cold := run(t, dir, func(c *Config) { c.NoCache = true; c.CacheDir = filepath.Join(dir, ".cold") })
	sameVerdicts(t, resumed, cold)
}

func TestWorkerEnv(t *testing.T) {
	e := &engine{env: []string{"A=1", "GOFLAGS=-mod=mod"}, cache: "/c", cfg: Config{WorkerEnv: []string{"TEST_DB_SUFFIX=_w{worker}", "PLAIN=x"}}}
	got := strings.Join(e.workerEnv(3), " ")
	// The overlay is added to GOFLAGS, after what the user set.
	if got != "A=1 GOFLAGS=-mod=mod GOFLAGS=-mod=mod -overlay=/c/overlay.json TEST_DB_SUFFIX=_w3 PLAIN=x GOMUTATOR_WORKER=3" {
		t.Errorf("env = %s", got)
	}
}

func TestPlanRunsCheapTestsFirst(t *testing.T) {
	tests := map[string]*TestState{}
	for name, d := range map[string]float64{"TestSlow": 40, "TestMid": 2, "TestA": 0.1, "TestB": 0.2, "TestSib": 0.3, "TestKiller": 5, "TestUnit": 0.01} {
		tests[testID("m/p", name)] = &TestState{Pkg: "m/p", Name: name, Duration: d}
	}
	tests[testID("m/q", "TestQ")] = &TestState{Pkg: "m/q", Name: "TestQ", Duration: 0.1}
	e := &engine{next: &Snapshot{Tests: tests}, scopeKillers: map[string]map[string]bool{"f#F": {testID("m/p", "TestSib"): true, testID("m/p", "TestGone"): true}}}
	var cands []string
	for id := range tests {
		cands = append(cands, id)
	}
	sort.Strings(cands)
	j := &job{m: instrument.Mutant{Scope: "f#F"}, cands: cands, killer: testID("m/p", "TestKiller")}
	var got []string
	for _, r := range e.plan(j) {
		got = append(got, r.pkg+":"+strings.Join(r.names, ","))
	}
	// The quick test first, alone; then the fast tests, the cheaper binary
	// first; then the slow tests one by one.
	want := "m/p:TestKiller m/p:TestSib m/p:TestUnit m/q:TestQ m/p:TestA,TestB m/p:TestMid m/p:TestSlow"
	if strings.Join(got, " ") != want {
		t.Errorf("plan = %s\nwant   %s", strings.Join(got, " "), want)
	}
}

func TestSlowTestNarrowedToSubtests(t *testing.T) {
	slow(t)
	setSlowTest(t, 0.25) // the fixture's tests sleep a quarter of a second
	dir := fixture(t, "slow")
	var log strings.Builder
	res := run(t, dir, func(c *Config) { c.Log = &log })
	if !strings.Contains(log.String(), "narrowed down to subtests") {
		t.Errorf("no run was narrowed:\n%s", log.String())
	}
	for _, c := range []struct{ fn, mutator, replacement, status string }{
		{"Sum", "AssignmentOperator", "t -= q", Killed},
		{"Pick", "ConditionalExpression", "false", Killed},
		{"Pick", "EqualityOperator", "i <= len(qs)", Survived},
		// Only the subtest that does not reach the mutant sees what it did.
		{"Count", "ArithmeticOperator", "a + b", Killed},
	} {
		if m := find(t, res, c.fn, c.mutator, c.replacement); m.Status != c.status {
			t.Errorf("%s %s: %s, want %s", c.fn, c.replacement, m.Status, c.status)
		}
	}
}

// slow skips, under go test -short, a test that runs gomutator more than a
// second (several runs, compared with a run without the cache): gomutator
// --short on itself runs only the faster tests.
func slow(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("several gomutator runs")
	}
}

// setSlowTest lowers the duration from which a test is slow, for the test.
func setSlowTest(t *testing.T, secs float64) {
	old := slowTest
	slowTest = secs
	t.Cleanup(func() { slowTest = old })
}

func TestResultLines(t *testing.T) {
	res := &procResult{durations: map[string]float64{}, subDurs: map[string]float64{}}
	w := &lineWriter{res: res}
	if _, err := w.Write([]byte("--- FAIL: TestA (1.50s)\n    --- FAIL: TestA/x_y (0.25s)\n    --- PASS: TestA/z (0.10s)\n\x16--- PASS: TestB/w (0.20s)\n")); err != nil {
		t.Fatal(err)
	}
	if strings.Join(res.failed, ",") != "TestA" || strings.Join(res.subFailed, ",") != "TestA/x_y" {
		t.Errorf("failed %v, subtests %v", res.failed, res.subFailed)
	}
	if res.durations["TestA"] != 1.5 || res.subDurs["TestA/z"] != 0.1 || res.subDurs["TestB/w"] != 0.2 {
		t.Errorf("durations %v %v", res.durations, res.subDurs)
	}
}

func TestTimeoutFollowsSlowdown(t *testing.T) {
	e := &engine{next: &Snapshot{Binaries: map[string]*BinaryState{"p": {Startup: 0.5}}}}
	if got := e.timeout("p", 1.5); got != 9*time.Second {
		t.Errorf("timeout before any run = %v", got)
	}
	e.observe("p", 0.2, 10*time.Second) // under a second: left out
	for range 19 {
		e.observe("p", 1.5, 6*time.Second)
	}
	e.observe("p", 1.5, 60*time.Second) // a mutant that slowed its test down
	if got := e.timeout("p", 1.5); got != 17*time.Second {
		t.Errorf("timeout at 3x slower = %v", got)
	}
}

// fakeTest stands for a test binary whose tests make an external resource:
// while it runs it leaves a marker behind, and a run that finds one fails, as
// a test fails to create a database that a killed run is still creating.
const fakeTest = `#!/bin/sh
m="$(dirname "$0")/marker"
if [ -e "$m" ]; then rm "$m"; echo "--- FAIL: TestX (0.00s)"; exit 1; fi
if [ "$1" = hang ]; then touch "$m"; sleep 10; fi
exit 0
`

// TestBinaryThatDoesNotStart: a binary that cannot be started gives no
// verdict and stops the run with the error.
func TestBinaryThatDoesNotStart(t *testing.T) {
	dir := t.TempDir()
	e := &engine{bins: map[string]string{"p": filepath.Join(dir, "missing.test")}, pkgs: map[string]*pkgData{"p": {list: &listPkg{Dir: dir}}}, runBin: runProcess,
		killed: make([]bool, 1), next: &Snapshot{Binaries: map[string]*BinaryState{}}, hits: map[string]int64{}}
	status, _, _ := e.runMutant(context.Background(), &job{m: instrument.Mutant{Key: "k", File: "f.go"}}, "p", []string{"TestX"}, "^TestX$", 0.1, 0, nil)
	if status != Pending || e.procErr == nil {
		t.Errorf("status %s, error %v", status, e.procErr)
	}
}

// TestPipeHeldByAnotherGroup: a process left in another process group that
// keeps the output open does not hold the run up. It holds the output 5 s,
// and the run may take up to 4 s: a machine busy with a mutation run (load
// 35) took 2.7 s.
func TestPipeHeldByAnotherGroup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the test binary")
	}
	if _, err := exec.LookPath("perl"); err != nil {
		t.Skip("needs perl to leave a process in another group")
	}
	old := waitDelay
	waitDelay = 100 * time.Millisecond
	t.Cleanup(func() { waitDelay = old })
	bin := filepath.Join(t.TempDir(), "p.test")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nperl -e 'setpgrp(0, 0); sleep 5' &\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	r := runProcess(context.Background(), bin, nil, filepath.Dir(bin), nil, 10*time.Second)
	if took := time.Since(start); took > 4*time.Second || r.exit != 0 || r.err != nil {
		t.Errorf("took %s, exit %d, err %v", took, r.exit, r.err)
	}
}

func TestFailureAfterKillRunsAgain(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the test binary")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "p.test")
	if err := os.WriteFile(bin, []byte(fakeTest), 0o755); err != nil {
		t.Fatal(err)
	}
	e := &engine{bins: map[string]string{"p": bin}, pkgs: map[string]*pkgData{"p": {list: &listPkg{Dir: dir}}}, killed: make([]bool, 1), runBin: runProcess}
	ctx := context.Background()
	if r := e.runOn(ctx, 0, "p", []string{"hang"}, nil, 300*time.Millisecond); !r.timedOut {
		t.Fatalf("hanging run not killed: exit %d", r.exit)
	}
	if r := e.runOn(ctx, 0, "p", nil, nil, 5*time.Second); r.exit != 0 {
		t.Errorf("run after the kill failed: %s", r.tail())
	}
	if err := os.WriteFile(filepath.Join(dir, "marker"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if r := e.runOn(ctx, 0, "p", nil, nil, 5*time.Second); r.exit == 0 {
		t.Error("a failure with no kill before it was run again")
	}
}

// TestSinceKeepsNoDecidedVerdicts: a NoCoverage or "not infected" verdict out
// of the scope of a --since run, whose mutant a new test now reaches or
// infects, is not kept for the next run's shortcut.
func TestSinceKeepsNoDecidedVerdicts(t *testing.T) {
	slow(t)
	for _, c := range []struct{ name, src, test, added string }{
		{
			"not reached",
			"package calc\n\nfunc Add(a, b int) int { return a + b }\n\nfunc Sub(a, b int) int { return a - b }\n",
			"if Add(2, 3) != 5",
			"func TestSub(t *testing.T) {\n\tif Sub(5, 3) != 2 {\n\t\tt.Fatal()\n\t}\n}\n\n",
		},
		{
			"not infected", // a >= 0 is not infected by 5 and -1
			"package calc\n\nfunc Pos(a int) bool { return a > 0 }\n",
			"if !Pos(5) || Pos(-1)",
			"func TestZero(t *testing.T) {\n\tif Pos(0) {\n\t\tt.Fatal()\n\t}\n}\n\n",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := module(t, map[string]string{
				"calc/calc.go":      c.src,
				"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestCalc(t *testing.T) {\n\t" + c.test + " {\n\t\tt.Fatal()\n\t}\n}\n",
			})
			run(t, dir, nil)
			edit(t, filepath.Join(dir, "calc", "calc_test.go"), "func TestCalc", c.added+"func TestCalc")
			run(t, dir, func(c *Config) { c.Since = "HEAD" })
			full := run(t, dir, nil)
			cold := run(t, dir, func(c *Config) { c.NoCache = true; c.CacheDir = filepath.Join(dir, ".cold") })
			sameVerdicts(t, full, cold)
		})
	}
}

// TestIgnoreRemovedCollectsAgain: removing a gomutator:ignore comment adds
// mutants to a function whose hash does not change; its tests' coverage is
// collected again.
func TestIgnoreRemovedCollectsAgain(t *testing.T) {
	slow(t)
	dir := module(t, map[string]string{
		"calc/calc.go":      "package calc\n\nfunc Add(a, b int) int {\n\treturn a + b // gomutator:ignore\n}\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 3) != 5 {\n\t\tt.Fatal()\n\t}\n}\n",
	})
	run(t, dir, nil)
	edit(t, filepath.Join(dir, "calc", "calc.go"), " // gomutator:ignore", "")
	incr := run(t, dir, nil)
	cold := run(t, dir, func(c *Config) { c.NoCache = true; c.CacheDir = filepath.Join(dir, ".cold") })
	sameVerdicts(t, incr, cold)
}

// TestFloatSitesRun: -0.0 == 0.0, but a test can tell them apart, so a float
// site is never decided "not infected" from the dry run.
func TestFloatSitesRun(t *testing.T) {
	dir := module(t, map[string]string{
		"num/num.go":      "package num\n\nfunc Neg(x float64) float64 { return -x }\n",
		"num/num_test.go": "package num\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\nfunc TestNeg(t *testing.T) {\n\tif got := fmt.Sprint(Neg(0)); got != \"-0\" {\n\t\tt.Fatal(got)\n\t}\n}\n",
	})
	res := run(t, dir, nil)
	if m := find(t, res, "Neg", "UnaryOperator", "x"); m.Status != Killed {
		t.Errorf("-x -> x: %s/%s, want Killed", m.Status, m.Reason)
	}
}

// TestCompileErrorLeftOut: a site that does not compile is left out and the
// run goes on. A local variable named int hides the type the instrumented
// site is written with.
func TestCompileErrorLeftOut(t *testing.T) {
	dir := module(t, map[string]string{
		"calc/calc.go":      "package calc\n\nfunc Sum(a, b int) int {\n\tint := 0\n\t_ = int\n\treturn a + b\n}\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestSum(t *testing.T) {\n\tif Sum(2, 3) != 5 {\n\t\tt.Fatal()\n\t}\n}\n",
	})
	res := run(t, dir, nil)
	if m := find(t, res, "Sum", "ArithmeticOperator", "a - b"); m.Status != CompileError {
		t.Errorf("a - b: %s, want CompileError", m.Status)
	}
	if m := find(t, res, "Sum", "FnValue", "return 0"); m.Status != Killed {
		t.Errorf("return 0: %s, want Killed", m.Status)
	}
}

// TestLateCompileErrorKeepsIndices: a site that does not compile in a binary
// built only for the mutant runs renumbers the mutants after it; each run
// still activates its own mutant.
func TestLateCompileErrorKeepsIndices(t *testing.T) {
	slow(t)
	dir := module(t, map[string]string{
		"calc/calc.go":      "package calc\n\nfunc Add(a, b int) int { return a + b }\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 3) != 5 {\n\t\tt.Fatal()\n\t}\n}\n",
	})
	first := run(t, dir, nil)
	target := find(t, first, "Add", "ArithmeticOperator", "a - b")
	if target.Status != Killed {
		t.Fatalf("a - b: %s", target.Status)
	}
	// A function no test runs, before Add, with a site that does not
	// compile: no test's coverage is collected again, so the site first
	// fails in the build for the mutant runs.
	edit(t, filepath.Join(dir, "calc", "calc.go"), "func Add", "func Twice(x int) int {\n\tint := 2\n\t_ = int\n\treturn x * 2\n}\n\nfunc Add")
	only := run(t, dir, func(c *Config) { c.Only = []string{target.Key} })
	if m := find(t, only, "Add", "ArithmeticOperator", "a - b"); m.Status != Killed {
		t.Errorf("a - b after a late compile error: %s, want Killed", m.Status)
	}
}

// TestExitZeroInTestKills: a mutant that makes a test call os.Exit(0) is
// killed, as under go test.
func TestExitZeroInTestKills(t *testing.T) {
	dir := module(t, map[string]string{
		"calc/calc.go":      "package calc\n\nimport \"os\"\n\nfunc Check(ok bool) {\n\tif !ok {\n\t\tos.Exit(0)\n\t}\n}\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestCheck(t *testing.T) {\n\tCheck(true)\n}\n",
	})
	res := run(t, dir, nil)
	if m := find(t, res, "Check", "ConditionalExpression", "true"); m.Status != Killed {
		t.Errorf("!ok -> true: %s, want Killed", m.Status)
	}
}

// TestPanicInfects: the original panics where a mutant does not (an integer
// division by zero); a test that expects the panic kills the mutant, which
// the dry run must not call not infected.
func TestPanicInfects(t *testing.T) {
	panics := "func panics(t *testing.T, f func()) {\n\tt.Helper()\n\tdefer func() {\n\t\tif recover() == nil {\n\t\t\tt.Fatal(\"no panic\")\n\t\t}\n\t}()\n\tf()\n}\n"
	dir := module(t, map[string]string{
		"calc/calc.go": "package calc\n\nfunc Div(a, b int) int { return a / b }\n\nfunc Rem(a, b int) int { return a % b }\n\n" +
			"func Pos(a, b int) bool {\n\tif a/b > 0 {\n\t\treturn true\n\t}\n\treturn false\n}\n\n" +
			"func Both(p bool, a, b int) bool { return p && a/b > 0 }\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\n" + panics +
			"\nfunc TestDivByZero(t *testing.T) { panics(t, func() { Div(1, 0) }) }\n" +
			"\nfunc TestRemByZero(t *testing.T) { panics(t, func() { Rem(1, 0) }) }\n" +
			"\nfunc TestPosByZero(t *testing.T) { panics(t, func() { Pos(1, 0) }) }\n" +
			"\nfunc TestBothByZero(t *testing.T) { panics(t, func() { Both(true, 1, 0) }) }\n",
	})
	res := run(t, dir, nil)
	for _, c := range []struct{ fn, mutator, replacement string }{
		{"Div", "ArithmeticOperator", "a * b"},      // the original's division panics
		{"Rem", "ArithmeticOperator", "a * b"},      // so does its remainder
		{"Pos", "ConditionalExpression", "true"},    // skips the condition that panics
		{"Both", "LogicalOperator", "p || a/b > 0"}, // skips the operand that panics
	} {
		if m := find(t, res, c.fn, c.mutator, c.replacement); m.Status != Killed {
			t.Errorf("%s %s: %s/%s, want Killed", c.fn, c.replacement, m.Status, m.Reason)
		}
	}
}

// TestInheritedRuntimeEnv: the runtime's variables in gomutator's own
// environment (gomutator run by a test under gomutator) do not reach the
// test binaries.
func TestInheritedRuntimeEnv(t *testing.T) {
	t.Setenv("GOMUTATOR_MODE", "dry")
	t.Setenv("GOMUTATOR_OUT", filepath.Join(t.TempDir(), "outer.txt"))
	dir := module(t, map[string]string{
		"calc/calc.go":      "package calc\n\nfunc Add(a, b int) int { return a + b }\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 3) != 5 {\n\t\tt.Fatal()\n\t}\n}\n",
	})
	res := run(t, dir, nil)
	if m := find(t, res, "Add", "ArithmeticOperator", "a - b"); m.Status != Killed {
		t.Errorf("a - b: %s, want Killed", m.Status)
	}
}

// TestOlderCoverageKeepsRunVerdicts: a snapshot whose instrumentation and
// coverage are out of date (an older coverageRev) has them made again, and
// keeps the verdicts of mutant runs where they still hold.
func TestOlderCoverageKeepsRunVerdicts(t *testing.T) {
	slow(t)
	dir := shop(t)
	first := run(t, dir, nil)
	path := filepath.Join(dir, ".gomutator", "snapshot.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var snap map[string]any
	if err := json.Unmarshal(b, &snap); err != nil {
		t.Fatal(err)
	}
	delete(snap, "coverageRev") // as gomutator 0.1.0 wrote it
	if b, err = json.Marshal(snap); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	again := run(t, dir, nil)
	if again.Timing.DryRun == 0 {
		t.Error("coverage was not collected again")
	}
	if again.Reused == 0 || again.Ran >= first.Ran {
		t.Errorf("reused %d, ran %d (first run %d): run verdicts not kept", again.Reused, again.Ran, first.Ran)
	}
	sameVerdicts(t, again, first)
}

// TestFlakyFailureKillsNothing: a failure that does not happen again (a flaky
// test, a port another worker held) kills no mutant.
func TestFlakyFailureKillsNothing(t *testing.T) {
	t.Setenv("FLAKY_MARKER", filepath.Join(t.TempDir(), "flaked"))
	dir := module(t, map[string]string{
		"calc/calc.go": "package calc\n\nfunc One() int { return 1 }\n",
		// TestOne checks nothing, and fails once in the mutant runs.
		"calc/calc_test.go": "package calc\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestOne(t *testing.T) {\n\tOne()\n\tif os.Getenv(\"GOMUTATOR_ACTIVE\") == \"\" {\n\t\treturn\n\t}\n\tif _, err := os.Stat(os.Getenv(\"FLAKY_MARKER\")); err != nil {\n\t\tos.WriteFile(os.Getenv(\"FLAKY_MARKER\"), nil, 0o644)\n\t\tt.Fatal(\"flaky\")\n\t}\n}\n",
	})
	res := run(t, dir, nil)
	for _, m := range res.Mutants {
		if m.Status != Survived {
			t.Errorf("%s -> %s: %s, want Survived", m.Original, m.Replacement, m.Status)
		}
	}
	if len(res.Warnings) == 0 {
		t.Error("no warning about the failure that did not happen again")
	}
}

// TestBrokenEnvironmentStops: when the tests fail outside any test without
// the mutant too, the environment broke after the dry run; the run stops
// instead of killing every mutant.
func TestBrokenEnvironmentStops(t *testing.T) {
	t.Setenv("BROKEN_MARKER", filepath.Join(t.TempDir(), "broken"))
	dir := module(t, map[string]string{
		"calc/calc.go": "package calc\n\nfunc Add(a, b int) int { return a + b }\n",
		// TestMain breaks the environment for every run after the dry run.
		"calc/calc_test.go": "package calc\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\tif _, err := os.Stat(os.Getenv(\"BROKEN_MARKER\")); err == nil {\n\t\tos.Exit(1)\n\t}\n\tcode := m.Run()\n\tos.WriteFile(os.Getenv(\"BROKEN_MARKER\"), nil, 0o644)\n\tos.Exit(code)\n}\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 3) != 5 {\n\t\tt.Fatal()\n\t}\n}\n",
	})
	_, err := Run(context.Background(), Config{Dir: dir, CacheDir: filepath.Join(dir, ".gomutator"), Jobs: 2})
	if !errors.Is(err, ErrBaseline) {
		t.Fatalf("err = %v, want %v", err, ErrBaseline)
	}
}

// TestAcceptedMutants: a mutant accepted as equivalent is not run and counts
// as Ignored; an accepted key that is gone is reported.
func TestAcceptedMutants(t *testing.T) {
	dir := module(t, map[string]string{
		"calc/calc.go":      "package calc\n\nfunc Pos(a int) bool { return a > 0 }\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestPos(t *testing.T) {\n\tPos(1)\n}\n",
	})
	first := run(t, dir, nil)
	m := find(t, first, "Pos", "EqualityOperator", "a <= 0")
	if m.Status != Survived {
		t.Fatalf("a <= 0: %s", m.Status)
	}
	acc := `{"` + m.Key + `": "the result is not used", "0123456789abcdef": "an old mutant"}`
	if err := os.WriteFile(filepath.Join(dir, AcceptedFile), []byte(acc), 0o644); err != nil {
		t.Fatal(err)
	}
	res := run(t, dir, nil)
	if got := find(t, res, "Pos", "EqualityOperator", "a <= 0"); got.Status != Ignored || got.Reason != "accepted: the result is not used" {
		t.Errorf("accepted mutant: %s/%s", got.Status, got.Reason)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "0123456789abcdef") {
		t.Errorf("warnings %q, want the gone key", res.Warnings)
	}
	// --only runs it anyway.
	only := run(t, dir, func(c *Config) { c.Only = []string{m.Key} })
	if got := find(t, only, "Pos", "EqualityOperator", "a <= 0"); got.Status != Survived {
		t.Errorf("accepted mutant with --only: %s", got.Status)
	}
	if !only.Only || res.Only {
		t.Errorf("result says --only %v, and %v without it", only.Only, res.Only)
	}
}

// TestOutsideInputsRunAgain: a file outside testdata and an environment
// variable that the tests read are part of their fingerprints.
func TestOutsideInputsRunAgain(t *testing.T) {
	slow(t)
	t.Setenv("CALC_MODE", "a")
	dir := module(t, map[string]string{
		"fixtures/limit.txt": "5\n",
		"calc/calc.go":       "package calc\n\nfunc Over(n, limit int) bool { return n > limit }\n",
		"calc/calc_test.go":  "package calc\n\nimport (\n\t\"os\"\n\t\"strconv\"\n\t\"strings\"\n\t\"testing\"\n)\n\nfunc TestOver(t *testing.T) {\n\tb, _ := os.ReadFile(\"../fixtures/limit.txt\")\n\tlimit, _ := strconv.Atoi(strings.TrimSpace(string(b)))\n\t_ = os.Getenv(\"CALC_MODE\")\n\tif !Over(limit+1, limit) || Over(limit, limit) {\n\t\tt.Fatal()\n\t}\n}\n",
	})
	run(t, dir, nil)
	if again := run(t, dir, nil); again.Ran != 0 {
		t.Fatalf("ran %d mutants with nothing changed", again.Ran)
	}
	if err := os.WriteFile(filepath.Join(dir, "fixtures", "limit.txt"), []byte("7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := run(t, dir, nil); res.Ran == 0 || res.Timing.DryRun == 0 {
		t.Errorf("a file the tests read changed: ran %d, dry run %v", res.Ran, res.Timing.DryRun)
	}
	t.Setenv("CALC_MODE", "b")
	if res := run(t, dir, nil); res.Ran == 0 {
		t.Error("a variable the tests read changed: nothing ran")
	}
}

// TestModuleUpdateRunsItsBinaries: a changed dependency runs again only the
// tests whose binaries link it; the others keep their verdicts.
func TestModuleUpdateRunsItsBinaries(t *testing.T) {
	slow(t)
	dep := func(n string) string { return "package dep\n\nfunc Two() int { return " + n + " }\n" }
	dir := module(t, map[string]string{
		"dep1/go.mod": "module example.com/dep\n\ngo 1.27\n",
		"dep1/dep.go": dep("2"),
		"dep2/go.mod": "module example.com/dep\n\ngo 1.27\n",
		"dep2/dep.go": dep("2"),
		"a/a.go":      "package a\n\nimport \"example.com/dep\"\n\nfunc Add(x int) int { return x + dep.Two() }\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1) != 3 {\n\t\tt.Fatal()\n\t}\n}\n",
		"b/b.go":      "package b\n\nfunc Sub(x, y int) int { return x - y }\n",
		"b/b_test.go": "package b\n\nimport \"testing\"\n\nfunc TestSub(t *testing.T) {\n\tif Sub(3, 1) != 2 {\n\t\tt.Fatal()\n\t}\n}\n",
	})
	gomod := filepath.Join(dir, "go.mod")
	b, err := os.ReadFile(gomod)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gomod, append(b, "\nrequire example.com/dep v0.0.0\n\nreplace example.com/dep => ./dep1\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, dir, nil)
	edit(t, gomod, "./dep1", "./dep2")
	res := run(t, dir, nil)
	for _, m := range res.Mutants {
		inA := strings.HasPrefix(m.File, "a/")
		if inA == m.Reused {
			t.Errorf("%s %s -> %s: reused %v", m.File, m.Original, m.Replacement, m.Reused)
		}
	}
}

// TestAlternatingPackages: runs on some packages and on all of them keep
// each other's verdicts.
func TestAlternatingPackages(t *testing.T) {
	slow(t)
	dir := shop(t)
	price := func(c *Config) { c.Patterns = []string{"./price"} }
	run(t, dir, price)
	all := run(t, dir, nil)
	if all.Reused == 0 {
		t.Error("the run on all packages reused nothing of the run on ./price")
	}
	survived := map[string]bool{}
	for _, m := range all.Mutants {
		survived[m.Key] = m.Status == Survived && m.Reason == ""
	}
	again := run(t, dir, price)
	for _, m := range again.Mutants {
		if survived[m.Key] && !m.Reused {
			t.Errorf("survivor %s -> %s ran again with fewer tests", m.Original, m.Replacement)
		}
	}
	last := run(t, dir, nil)
	for _, m := range last.Mutants {
		if !strings.HasPrefix(m.File, "price/") && (m.Status == Killed || m.Status == Survived && m.Reason == "") && !m.Reused {
			t.Errorf("%s %s -> %s ran again after a run on ./price", m.File, m.Original, m.Replacement)
		}
	}
	cold := run(t, dir, func(c *Config) { c.NoCache = true; c.CacheDir = filepath.Join(dir, ".cold") })
	sameVerdicts(t, last, cold)
}

// TestSerialOnInPatterns: a --serial-on package among the packages given is
// probed, not mutated.
func TestSerialOnInPatterns(t *testing.T) {
	dir := shop(t)
	res := run(t, dir, func(c *Config) { c.SerialOn = []string{"./price"} })
	for _, m := range res.Mutants {
		if strings.HasPrefix(m.File, "price/") {
			t.Errorf("probed package mutated: %s %s", m.File, m.Original)
		}
	}
	if sum := res.Tests[testID("example.com/shop/cart", "TestSum")]; sum == nil || !contains(sum.Scopes, "price/price.go#Total") {
		t.Errorf("TestSum's scopes lack price.Total: %+v", sum)
	}
}

// TestSurvivorReusedWithFewerTests: a survivor of some tests survives any of
// them; a run on fewer packages reuses it.
func TestSurvivorReusedWithFewerTests(t *testing.T) {
	dir := module(t, map[string]string{
		"p/p.go":      "package p\n\nfunc Double(x int) int { return x * 2 }\n",
		"p/p_test.go": "package p\n\nimport \"testing\"\n\nfunc TestDouble(t *testing.T) { Double(1) }\n",
		"q/q.go":      "package q\n\nimport \"example.com/m/p\"\n\nfunc Use() int { return p.Double(1) }\n",
		"q/q_test.go": "package q\n\nimport \"testing\"\n\nfunc TestUse(t *testing.T) { Use() }\n",
	})
	run(t, dir, nil)
	res := run(t, dir, func(c *Config) { c.Patterns = []string{"./p"} })
	m := find(t, res, "Double", "FnValue", "return 0")
	if m.Status != Survived || !m.Reused {
		t.Errorf("return 0: %s, reused %v; want a reused survivor", m.Status, m.Reused)
	}
}

// TestChildProcessCoverage: a command the tests run with go run contains the
// mutants, and what it reaches counts for the test that started it.
func TestChildProcessCoverage(t *testing.T) {
	slow(t)
	dir := module(t, map[string]string{
		"greet/greet.go":          "package greet\n\nfunc Hello(name string) string { return \"hello \" + name }\n",
		"cmd/hello/main.go":       "package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\n\t\"example.com/m/greet\"\n)\n\nfunc main() { fmt.Print(greet.Hello(os.Args[1])) }\n",
		"cmd/hello/hello_test.go": "package main\n\nimport (\n\t\"os/exec\"\n\t\"testing\"\n)\n\nfunc TestHello(t *testing.T) {\n\tout, err := exec.Command(\"go\", \"run\", \".\", \"world\").CombinedOutput()\n\tif err != nil || string(out) != \"hello world\" {\n\t\tt.Fatalf(\"%v: %s\", err, out)\n\t}\n}\n",
	})
	res := run(t, dir, nil)
	m := find(t, res, "Hello", "StringLiteral", `""`)
	if m.Status != Killed || !slices.Contains(m.CoveredBy, testID("example.com/m/cmd/hello", "TestHello")) {
		t.Errorf("\"hello \" -> \"\": %s, covered by %v; want killed by TestHello", m.Status, m.CoveredBy)
	}
}

// TestTestsThatReachNoMutantDoNotRun: the tests of a binary that links no
// package with mutants are not run (gomutator's own runtime package has such
// tests, which fail under the runtime's variables); tests in a package of
// their own that import mutated packages are.
func TestTestsThatReachNoMutantDoNotRun(t *testing.T) {
	dir := module(t, map[string]string{
		"add/add.go":        "package add\n\nfunc Add(a, b int) int { return a + b }\n",
		"e2e/e2e_test.go":   "package e2e\n\nimport (\n\t\"testing\"\n\n\t\"example.com/m/add\"\n)\n\nfunc TestAdd(t *testing.T) {\n\tif add.Add(2, 3) != 5 {\n\t\tt.Fatal()\n\t}\n}\n",
		"lone/lone_test.go": "package lone\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestEnv(t *testing.T) {\n\tif os.Getenv(\"GOMUTATOR_MODE\") != \"\" {\n\t\tt.Fatal(\"run by gomutator\")\n\t}\n}\n",
	})
	res := run(t, dir, nil)
	if m := find(t, res, "Add", "ArithmeticOperator", "a - b"); m.Status != Killed {
		t.Errorf("a + b -> a - b: %s, want Killed by the e2e test", m.Status)
	}
}

// TestUnsavedCacheKeepsResults: when the cache cannot be written (a full
// disk), the run still reports its verdicts, with a warning.
func TestUnsavedCacheKeepsResults(t *testing.T) {
	dir := module(t, map[string]string{
		"add/add.go":      "package add\n\nfunc Add(a, b int) int { return a + b }\n",
		"add/add_test.go": "package add\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 3) != 5 {\n\t\tt.Fatal()\n\t}\n}\n",
	})
	// The snapshot's place is taken by a directory that is not empty.
	if err := os.MkdirAll(filepath.Join(dir, ".gomutator", "snapshot.json", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	res := run(t, dir, nil)
	if m := find(t, res, "Add", "ArithmeticOperator", "a - b"); m.Status != Killed {
		t.Errorf("a + b -> a - b: %s", m.Status)
	}
	if len(res.Warnings) == 0 || !strings.Contains(res.Warnings[len(res.Warnings)-1], "cache") {
		t.Errorf("warnings %q, want one about the cache", res.Warnings)
	}
}

// TestMissingOverlaysInstrumentAgain: an unchanged package whose
// instrumented files are gone from the cache is instrumented again.
func TestMissingOverlaysInstrumentAgain(t *testing.T) {
	slow(t)
	dir := module(t, map[string]string{
		"a/a.go":      "package a\n\nfunc Add(x, y int) int { return x + y }\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 3) != 5 {\n\t\tt.Fatal()\n\t}\n}\n",
	})
	run(t, dir, nil)
	if err := os.RemoveAll(filepath.Join(dir, ".gomutator", "overlay")); err != nil {
		t.Fatal(err)
	}
	// A changed test rebuilds the binary, from the instrumentation of the
	// unchanged package.
	edit(t, filepath.Join(dir, "a", "a_test.go"), "Add(2, 3) != 5", "Add(2, 3) != 5 || Add(1, 1) != 2")
	res := run(t, dir, nil)
	if m := find(t, res, "Add", "ArithmeticOperator", "x - y"); m.Status != Killed {
		t.Errorf("x + y -> x - y: %s", m.Status)
	}
}

// TestDiscoverErrors: a run outside a module, in a go.mod without a module
// path, or in a module that has a directory named like the runtime stops
// with an error before building anything.
func TestDiscoverErrors(t *testing.T) {
	for name, c := range map[string]struct {
		files map[string]string
		want  string
	}{
		"outside a module": {map[string]string{"a.go": "package a\n"}, "not inside a Go module"},
		"no module path":   {map[string]string{"go.mod": "go 1.27.4\n", "a.go": "package a\n"}, "no module path"},
		"runtime's name":   {map[string]string{"go.mod": "module example.com/m\n\ngo 1.27.4\n", "gomutatorrt/x.go": "package x\n"}, "already exists"},
	} {
		dir := t.TempDir()
		for rel, src := range c.files {
			p := filepath.Join(dir, rel)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		_, err := Run(context.Background(), Config{Dir: dir, CacheDir: filepath.Join(dir, ".gomutator")})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

// TestTagsAndDefaults: --tags builds the files behind a build constraint;
// without --dir and --cache-dir the run is in the working directory, its
// cache in .gomutator at the module root.
func TestTagsAndDefaults(t *testing.T) {
	dir := module(t, map[string]string{
		"x/x.go":      "//go:build extra\n\npackage x\n\nfunc Twice(n int) int { return 2 * n }\n",
		"x/plain.go":  "package x\n",
		"x/x_test.go": "//go:build extra\n\npackage x\n\nimport \"testing\"\n\nfunc TestTwice(t *testing.T) {\n\tif Twice(3) != 6 {\n\t\tt.Fatal()\n\t}\n}\n",
	})
	t.Chdir(filepath.Join(dir, "x"))
	res, err := Run(context.Background(), Config{Tags: "extra", Jobs: 2})
	if err != nil {
		t.Fatal(err)
	}
	if m := find(t, res, "Twice", "ArithmeticOperator", "2 / n"); m.Status != Killed {
		t.Errorf("2 * n -> 2 / n: %s", m.Status)
	}
	if _, err := os.Stat(filepath.Join(dir, ".gomutator", "snapshot.json")); err != nil {
		t.Error(err)
	}
}

// TestShort: with --short the tests run as under go test -short, and the
// verdicts of a run without it are not reused.
func TestShort(t *testing.T) {
	dir := module(t, map[string]string{
		"calc/calc.go":      "package calc\n\nfunc Add(a, b int) int { return a + b }\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif testing.Short() {\n\t\tt.Skip()\n\t}\n\tif Add(2, 3) != 5 {\n\t\tt.Fatal()\n\t}\n}\n",
	})
	res := run(t, dir, nil)
	if m := find(t, res, "Add", "ArithmeticOperator", "a - b"); m.Status != Killed {
		t.Errorf("without --short: %s", m.Status)
	}
	// A cold run goes through every phase, and reports the time of each.
	if tm := res.Timing; tm.List <= 0 || tm.Instrument <= 0 || tm.Build <= 0 || tm.DryRun <= 0 || tm.Mutants <= 0 || tm.Total < tm.List+tm.Instrument+tm.DryRun+tm.Mutants {
		t.Errorf("timing %+v", tm)
	}
	if m := find(t, run(t, dir, func(c *Config) { c.Short = true }), "Add", "ArithmeticOperator", "a - b"); m.Status != NoCoverage {
		t.Errorf("with --short: %s, want not reached (the test skips)", m.Status)
	}
}

// TestNamedConstantOfAnotherPackage: the use of a constant another package
// of the module declares is mutated.
func TestNamedConstantOfAnotherPackage(t *testing.T) {
	dir := module(t, map[string]string{
		"limit/limit.go":    "package limit\n\nconst Max = 3\n",
		"cart/cart.go":      "package cart\n\nimport \"example.com/m/limit\"\n\nfunc Full(n int) bool { return n >= limit.Max }\n",
		"cart/cart_test.go": "package cart\n\nimport \"testing\"\n\nfunc TestFull(t *testing.T) {\n\tif Full(2) || !Full(3) {\n\t\tt.Fatal()\n\t}\n}\n",
	})
	res := run(t, dir, nil)
	for _, repl := range []string{"2", "4"} {
		if m := find(t, res, "Full", "NamedConstant", repl); m.Status != Killed {
			t.Errorf("limit.Max -> %s: %s/%s, want Killed", repl, m.Status, m.Reason)
		}
	}
}

// A package whose Go source is embedded is left uninstrumented: the overlay
// would change what is embedded too, so its tests would fail without any
// mutant.
func TestEmbeddedSourceIsNotInstrumented(t *testing.T) {
	dir := module(t, map[string]string{
		"src/src.go":        "package src\n\nfunc Add(a, b int) int { return a + b }\n",
		"src/embed.go":      "package src\n\nimport _ \"embed\"\n\n//go:embed src.go\nvar Source string\n",
		"src/src_test.go":   "package src\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestSource(t *testing.T) {\n\tb, err := os.ReadFile(\"src.go\")\n\tif err != nil || string(b) != Source || Add(1, 2) != 3 {\n\t\tt.Fatal(\"embedded source differs from src.go\")\n\t}\n}\n",
		"calc/calc.go":      "package calc\n\nimport \"example.com/m/src\"\n\nfunc Twice(x int) int { return src.Add(x, x) }\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestTwice(t *testing.T) {\n\tif Twice(2) != 4 {\n\t\tt.Fatal()\n\t}\n}\n",
	})
	res := run(t, dir, nil)
	killed := 0
	for _, m := range res.Mutants {
		if strings.HasPrefix(m.File, "src/") {
			t.Errorf("mutant in the embedded source: %s %s", m.Mutator, m.Replacement)
		}
		if m.Status == Killed {
			killed++
		}
	}
	if killed == 0 {
		t.Errorf("no mutant of calc killed")
	}
}

// A test that sees the uninstrumented copies (twin.go), here through the
// name of its caller, passes in the dry run, which has no copies, and fails
// in every mutant run that uses them. The binary then runs without the
// copies, and a mutant the test does not check survives instead of being
// killed by them.
func TestTwinsOffWhenTestsSeeThem(t *testing.T) {
	dir := module(t, map[string]string{
		"calc/calc.go":      "package calc\n\nimport \"runtime\"\n\nfunc where() string {\n\tpc, _, _, _ := runtime.Caller(1)\n\treturn runtime.FuncForPC(pc).Name()\n}\n\nfunc Name(n int) string {\n\tif n > 0 {\n\t\treturn where()\n\t}\n\treturn \"\"\n}\n\nfunc Double(x int) int {\n\treturn x * 2\n}\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestName(t *testing.T) {\n\tDouble(2)\n\tif got := Name(1); got != \"example.com/m/calc.Name\" {\n\t\tt.Fatal(got)\n\t}\n}\n",
	})
	res := run(t, dir, nil)
	if m := find(t, res, "Double", "ArithmeticOperator", "x / 2"); m.Status != Survived {
		t.Errorf("x * 2 -> x / 2: %s, want survived (the test does not check Double)", m.Status)
	}
}
