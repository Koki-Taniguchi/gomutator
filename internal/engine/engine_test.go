package engine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	e := &engine{env: []string{"A=1"}, cfg: Config{WorkerEnv: []string{"TEST_DB_SUFFIX=_w{worker}", "PLAIN=x"}}}
	got := strings.Join(e.workerEnv(3), " ")
	if got != "A=1 TEST_DB_SUFFIX=_w3 PLAIN=x GOMUTATOR_WORKER=3" {
		t.Errorf("env = %s", got)
	}
}

func TestPlanRunsCheapTestsFirst(t *testing.T) {
	tests := map[string]*TestState{}
	for name, d := range map[string]float64{"TestSlow": 40, "TestMid": 2, "TestA": 0.1, "TestB": 0.2, "TestSib": 0.3, "TestKiller": 5} {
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
	want := "m/p:TestKiller m/p:TestSib m/p:TestA,TestB m/q:TestQ m/p:TestMid m/p:TestSlow"
	if strings.Join(got, " ") != want {
		t.Errorf("plan = %s\nwant   %s", strings.Join(got, " "), want)
	}
}

func TestSlowTestNarrowedToSubtests(t *testing.T) {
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
	} {
		if m := find(t, res, c.fn, c.mutator, c.replacement); m.Status != c.status {
			t.Errorf("%s %s: %s, want %s", c.fn, c.replacement, m.Status, c.status)
		}
	}
}

func TestResultLines(t *testing.T) {
	res := &procResult{durations: map[string]float64{}, subDurs: map[string]float64{}}
	w := &lineWriter{res: res}
	w.Write([]byte("--- FAIL: TestA (1.50s)\n    --- FAIL: TestA/x_y (0.25s)\n    --- PASS: TestA/z (0.10s)\n\x16--- PASS: TestB/w (0.20s)\n"))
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

func TestFailureAfterKillRunsAgain(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the test binary")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "p.test")
	if err := os.WriteFile(bin, []byte(fakeTest), 0o755); err != nil {
		t.Fatal(err)
	}
	e := &engine{bins: map[string]string{"p": bin}, pkgs: map[string]*pkgData{"p": {list: &listPkg{Dir: dir}}}, killed: make([]bool, 1)}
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
