package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/gomutator/internal/gitdiff"
	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
	"github.com/Koki-Taniguchi/gomutator/internal/rtsrc"
)

// Whole runs of the engine on fake modules (fake_test.go): what the
// end-to-end tests check, without the go command or a process.

// status returns the verdict of the mutant of fn by mutator with the
// replacement, "" if there is none.
func status(r *Result, fn, mutator, replacement string) string {
	for _, m := range r.Mutants {
		if m.Func == fn && m.Mutator == mutator && m.Replacement == replacement {
			return m.Status + "/" + m.Reason
		}
	}
	return ""
}

func killAdd(m instrument.Mutant, run []string) []string {
	if m.Func == "Add" && m.Mutator == "ArithmeticOperator" {
		return []string{"TestAdd"}
	}
	return nil
}

// TestCachedRuns: a second run with nothing changed reports the cached
// verdicts without building or running anything; after an edit, only what
// the edit reaches runs again.
func TestCachedRuns(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.fails = killAdd
	cold := f.mustRun(nil)
	for _, m := range cold.Mutants {
		// A kill's reuse needs the killer's fingerprint only.
		if st := f.e.next.Mutants[m.Key]; m.Status == Killed && (len(st.Covering) != 1 || st.Covering[st.Killer] == "") {
			t.Errorf("%s %s: killer %s, covering %v", m.Func, m.Replacement, st.Killer, st.Covering)
		}
	}

	warm := f.mustRun(nil)
	if len(f.runs) != 0 {
		t.Errorf("nothing changed, yet: %v", f.runs)
	}
	sameVerdicts(t, warm, cold)
	if warm.Ran != 0 || warm.Reused != cold.Ran || warm.Decided != cold.Decided {
		t.Errorf("nothing changed: ran %d, reused %d, decided %d; cold ran %d, decided %d", warm.Ran, warm.Reused, warm.Decided, cold.Ran, cold.Decided)
	}

	f.write("calc/calc.go", strings.Replace(calc().src["calc.go"], "a > 0", "a > 1", 1))
	edited := f.mustRun(nil)
	if fmt.Sprint(f.ran("dry")) != "[dry calc]" {
		t.Errorf("dry runs %v", f.ran("dry"))
	}
	for _, r := range f.ran("run ") {
		if !strings.HasPrefix(r, "run calc Pos ") {
			t.Errorf("ran a mutant the edit does not reach: %s", r)
		}
	}
	if s := status(edited, "Add", "ArithmeticOperator", "a - b"); s != Killed+"/" {
		t.Errorf("Add's kill after the edit: %s", s)
	}
	if s := status(edited, "Pos", "NumberLiteral", "2"); s != Survived+"/" {
		t.Errorf("the edited literal: %s", s)
	}
	if edited.Reused == 0 || edited.Ran == 0 {
		t.Errorf("after the edit: reused %d, ran %d", edited.Reused, edited.Ran)
	}

	// --no-cache runs everything again.
	f.mustRun(func(c *Config) { c.NoCache = true })
	if len(f.ran("run ")) < cold.Ran {
		t.Errorf("--no-cache ran %d mutants of %d", len(f.ran("run ")), cold.Ran)
	}
}

// TestOnlyRuns: --only runs the mutants it names (by a unique key prefix),
// with every test of the binaries that link them, and reports only them in
// scope; a key that names none, or several, is an error.
func TestOnlyRuns(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.fails = killAdd
	cold := f.mustRun(nil)
	var key string
	for _, m := range cold.Mutants {
		if m.Func == "Pos" && m.Mutator == "EqualityOperator" && m.Replacement == "a >= 0" {
			key = m.Key
		}
	}
	res := f.mustRun(func(c *Config) { c.Only = []string{key[:10]} })
	// With every test of the binary: TestAdd too, which does not reach it
	// (no -test.run filter when all tests of the binary are selected).
	if got := f.ran("run "); fmt.Sprint(got) != "[run calc Pos EqualityOperator a >= 0 ]" {
		t.Errorf("--only ran %v", got)
	}
	for _, m := range res.Mutants {
		if m.InScope != (m.Key == key) {
			t.Errorf("%s in scope %v", m.Key, m.InScope)
		}
	}
	if !res.Only || res.Ran != 1 {
		t.Errorf("only %v, ran %d", res.Only, res.Ran)
	}
	for _, c := range []struct{ only, err string }{
		{"ffffffffffff", "no such mutant"},
		{"", "ambiguous"},
	} {
		if _, err := f.run(func(cfg *Config) { cfg.Only = []string{c.only} }); err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("--only %q: %v", c.only, err)
		}
	}
}

// TestAcceptedRun: accepted mutants are not run and reported as ignored,
// until the code they replace changes; a malformed accepted file stops the
// run.
func TestAcceptedRun(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	cold := f.mustRun(nil)
	var key string
	for _, m := range cold.Mutants {
		if m.Func == "Pos" && m.Replacement == "a >= 0" {
			key = m.Key
		}
	}
	f.write(AcceptedFile, fmt.Sprintf(`{%q: "the same for every input the tests give"}`, key))
	res := f.mustRun(func(c *Config) { c.NoCache = true })
	if s := status(res, "Pos", "EqualityOperator", "a >= 0"); s != Ignored+"/accepted: the same for every input the tests give" {
		t.Errorf("accepted: %s", s)
	}
	for _, r := range f.ran("run ") {
		if strings.Contains(r, "Pos EqualityOperator a >= 0 ") {
			t.Errorf("an accepted mutant ran: %s", r)
		}
	}

	// The code it replaces changed: the same replacement is another mutant.
	f.write("calc/calc.go", strings.Replace(calc().src["calc.go"], "a > 0", "a < 0", 1))
	res = f.mustRun(nil)
	if s := status(res, "Pos", "EqualityOperator", "a >= 0"); s != Survived+"/" {
		t.Errorf("a >= 0 of a < 0: %s", s)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "accepted mutant "+key+" is gone") {
		t.Errorf("warnings %q", res.Warnings)
	}
	f.write(AcceptedFile, "{")
	if _, err := f.run(nil); err == nil || !strings.Contains(err.Error(), AcceptedFile) {
		t.Errorf("malformed accepted file: %v", err)
	}
}

// TestAcceptanceRecheck: a cached kill does not call for removing an
// acceptance. A fresh kill under --only does. A rejected site counts only
// when selected, even when it was already disabled on an earlier run.
func TestAcceptanceRecheck(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.fails = killAdd
	cold := f.mustRun(nil)
	add := find(t, cold, "Add", "ArithmeticOperator", "a - b").Key
	pos := find(t, cold, "Pos", "EqualityOperator", "a >= 0").Key
	f.write(AcceptedFile, fmt.Sprintf(`{%q:"add", %q:"pos", "missing":"gone"}`, add, pos))
	res := f.mustRun(nil)
	if len(res.Acceptance.Killed) != 0 || !slices.Equal(res.Acceptance.Stale, []string{"missing"}) {
		t.Errorf("accepted after cached kill: %+v", res.Acceptance)
	}
	f.compileError = "Pos EqualityOperator a >= 0"
	res = f.mustRun(func(c *Config) { c.NoCache = true })
	if !slices.Equal(res.Acceptance.CompileError, []string{pos}) || status(res, "Pos", "EqualityOperator", "a >= 0") != rejectedStatus {
		t.Errorf("accepted site no longer compiles: %+v", res.Acceptance)
	}
	res = f.mustRun(func(c *Config) { c.Only = []string{add[:8]} })
	if !slices.Equal(res.Acceptance.Killed, []string{add}) || len(res.Acceptance.CompileError) != 0 || len(res.Acceptance.Stale) != 0 ||
		status(res, "Add", "ArithmeticOperator", "a - b") != Killed+"/" {
		t.Errorf("--only Add: %+v", res.Acceptance)
	}
	f.fails = nil
	res = f.mustRun(func(c *Config) { c.Only = []string{add} })
	if len(res.Acceptance.Killed) != 0 || status(res, "Add", "ArithmeticOperator", "a - b") != Survived+"/" {
		t.Errorf("previous kill survived the recheck: %+v", res.Acceptance)
	}
	f.changes = &gitdiff.Changes{Ranges: map[string][][2]int{"calc/calc.go": {{3, 3}}}}
	for _, tc := range []struct {
		name string
		mod  func(*Config)
	}{
		{"since", func(c *Config) { c.Since = "main" }},
		{"shard", func(c *Config) { c.Shard, c.Shards = 1, 2 }},
		{"exclude", func(c *Config) { c.ExcludeMutators = []string{"EqualityOperator"} }},
		{"arid", func(c *Config) { c.AridCallees = []string{"example.com/m/calc.Pos"} }},
		{"serial-on", func(c *Config) { c.SerialOn = []string{"./calc"} }},
		{"tags", func(c *Config) { c.Tags = "custom" }},
	} {
		r := f.mustRun(tc.mod)
		if len(r.Acceptance.Stale) != 0 || len(r.Warnings) != 0 || len(r.Acceptance.Killed) != 0 ||
			(tc.name == "since" && len(r.Acceptance.CompileError) != 0) {
			t.Errorf("%s: %+v, warnings %q", tc.name, r.Acceptance, r.Warnings)
		}
	}
	t.Setenv("GOFLAGS", "-tags=custom")
	if r := f.mustRun(nil); len(r.Acceptance.Stale) != 0 {
		t.Errorf("GOFLAGS tags: %+v", r.Acceptance)
	}
}

func TestAcceptedOtherPackage(t *testing.T) {
	other := &fakePkg{
		src:   map[string]string{"other.go": "package other\nfunc Neg(x int) int { return -x }\n", "other_test.go": "package other\nimport \"testing\"\nfunc TestNeg(t *testing.T) {}\n"},
		calls: map[string][]string{"TestNeg": {"Neg"}},
	}
	f := newFake(t, map[string]*fakePkg{"calc": calc(), "other": other})
	f.compileError = "Neg UnaryOperator x"
	all := f.mustRun(nil)
	neg := find(t, all, "Neg", "UnaryOperator", "x").Key
	add := find(t, all, "Add", "ArithmeticOperator", "a - b").Key
	f.write(AcceptedFile, fmt.Sprintf(`{%q:"add", %q:"neg"}`, add, neg))
	part := f.mustRun(func(c *Config) { c.Patterns = []string{"./calc"} })
	if len(part.Acceptance.Stale) != 0 || len(part.Acceptance.CompileError) != 0 || len(part.Warnings) != 0 {
		t.Errorf("other package reported in ./calc: %+v %q", part.Acceptance, part.Warnings)
	}
	again := f.mustRun(nil)
	if !slices.Equal(again.Acceptance.CompileError, []string{neg}) || status(again, "Neg", "UnaryOperator", "x") != rejectedStatus || len(f.ran("build")) != 0 {
		t.Errorf("after ./calc: %+v, builds %v", again.Acceptance, f.ran("build"))
	}
}

const rejectedStatus = CompileError + "/cannot use x (untyped string constant) as int value"

// TestCompileErrorRun: a site the compiler rejects is left out, its mutants
// reported as compile errors, and the binary built again without it.
func TestCompileErrorRun(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.fails = killAdd
	f.compileError = "Add ArithmeticOperator a - b"
	res := f.mustRun(nil)
	if s := status(res, "Add", "ArithmeticOperator", "a - b"); s != rejectedStatus {
		t.Errorf("the rejected site: %s", s)
	}
	if s := status(res, "Pos", "EqualityOperator", "a >= 0"); s != Survived+"/" {
		t.Errorf("another site: %s", s)
	}
	if got := f.ran("build"); len(got) != 2 {
		t.Errorf("builds %v", got)
	}
	warm := f.mustRun(nil)
	if s := status(warm, "Add", "ArithmeticOperator", "a - b"); s != rejectedStatus || len(f.runs) != 0 {
		t.Errorf("cached diagnostic: %q, runs %v", s, f.runs)
	}
	// The next run that builds knows: no failed build first.
	f.write("calc/calc_test.go", calc().src["calc_test.go"]+"\nfunc TestMore(t *testing.T) {}\n")
	again := f.mustRun(nil)
	if got := f.ran("build"); len(got) != 1 {
		t.Errorf("builds after the site was left out: %v", got)
	}
	if s := status(again, "Add", "ArithmeticOperator", "a - b"); s != rejectedStatus {
		t.Errorf("the rejected site, next run: %s", s)
	}
	// A pre-diagnostic snapshot could have disabled a working site on
	// an optimization message. The first run on it must try that site.
	f.e.next.CompileErrors = nil
	if err := f.e.next.save(filepath.Join(f.root, ".gomutator", "snapshot.json")); err != nil {
		t.Fatal(err)
	}
	f.compileError = ""
	if s := status(f.mustRun(nil), "Add", "ArithmeticOperator", "a - b"); s != Killed+"/" {
		t.Errorf("old snapshot kept an unverified compile error: %s", s)
	}
}

// TestDryRunFails: a test that fails without any mutant stops the run; so
// does a dry run that does not end.
func TestDryRunFails(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.dryFails = []string{"TestPos"}
	_, err := f.run(nil)
	if !errors.Is(err, ErrBaseline) || !strings.Contains(err.Error(), "failing tests: TestPos") {
		t.Errorf("error %v", err)
	}

	f.dryFails = []string{"TestAdd", "TestPos"}
	if _, err := f.run(nil); !errors.Is(err, ErrBaseline) || !strings.Contains(err.Error(), "failing tests: TestAdd, TestPos\n") {
		t.Errorf("two failing: %v", err)
	}
	// A binary that does not start: no test failed.
	f.dryFails, f.dryNoStart = nil, true
	if _, err := f.run(nil); !errors.Is(err, ErrBaseline) || !strings.HasPrefix(err.Error(), fakeModPath+"/calc: "+ErrBaseline.Error()+" (exit -1)\n") {
		t.Errorf("a binary that does not start: %v", err)
	}
	// An interruption is not a failure.
	f.dryNoStart = false
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.ctx, f.dryCancel = ctx, cancel
	if _, err := f.run(nil); !errors.Is(err, context.Canceled) || errors.Is(err, ErrBaseline) {
		t.Errorf("interrupted: %v", err)
	}
	f.ctx, f.dryCancel = nil, nil
	// One that does not end is killed a minute after its tests' timeout.
	f.dryHangs = true
	if _, err := f.run(nil); err == nil || !strings.Contains(err.Error(), "did not end within 1h1m0s") || fmt.Sprint(f.ran("dry")) != "[dry calc hangs, killed after 1h1m0s]" {
		t.Errorf("a dry run that hangs: %v, %v", err, f.ran("dry"))
	}
}

// TestTimeoutRun: a mutant whose runs time out, once and again with three
// times the limit, is a timeout.
func TestTimeoutRun(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.hangs = func(m instrument.Mutant) bool {
		return m.Func == "Pos" && m.Mutator == "FnValue" && m.Replacement == "return true"
	}
	res := f.mustRun(nil)
	if s := status(res, "Pos", "FnValue", "return true"); s != Timeout+"/"+ReasonTimeLimit {
		t.Errorf("hanging mutant: %s", s)
	}
	n := 0
	for _, r := range f.ran("run calc Pos FnValue return true ") {
		n++
		_ = r
	}
	if n != 2 {
		t.Errorf("hanging mutant ran %d times", n)
	}
}

// TestTwinsCaused: a test that fails in every mutant run because of the
// uninstrumented copies (it fails without a mutant with them, passes
// without) kills nothing: the binary runs without the copies from then on.
func TestTwinsCaused(t *testing.T) {
	p := calc()
	p.calls["TestPos"] = []string{"Pos", "Add"}
	f := newFake(t, map[string]*fakePkg{"calc": p})
	f.fails = killAdd
	f.twinBreaks = "TestPos"
	res := f.mustRun(nil)
	for _, c := range []struct{ fn, mutator, replacement, want string }{
		{"Add", "ArithmeticOperator", "a - b", Killed + "/"},
		{"Add", "FnValue", "return 0", Survived + "/"},
		{"Pos", "EqualityOperator", "a >= 0", Survived + "/"},
	} {
		if s := status(res, c.fn, c.mutator, c.replacement); s != c.want {
			t.Errorf("%s %s: %s, want %s", c.fn, c.replacement, s, c.want)
		}
	}
	base := strings.Join(f.ran("base"), "; ")
	if !strings.Contains(base, "base calc ^(TestPos)$ twins false; base calc ^(TestPos)$ twins true") { // sorted
		t.Errorf("checks without a mutant: %s", base)
	}
	for _, m := range res.Mutants {
		if slices.Contains(m.KilledBy, "example.com/m/calc#TestPos") {
			t.Errorf("%s %s killed by the test the copies break", m.Func, m.Replacement)
		}
	}
}

// TestTwinsFailTheBinary: a binary that fails outside any test while the
// copies run (its TestMain sees their names), without a mutant too, does
// not stop the run as a broken environment: without the copies it passes,
// and its mutants are decided without them.
func TestTwinsFailTheBinary(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.fails = killAdd
	f.twinExits = true
	res, err := f.run(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ fn, mutator, replacement, want string }{
		{"Add", "ArithmeticOperator", "a - b", Killed + "/"},
		{"Pos", "EqualityOperator", "a >= 0", Survived + "/"},
	} {
		if s := status(res, c.fn, c.mutator, c.replacement); s != c.want {
			t.Errorf("%s %s: %s, want %s", c.fn, c.replacement, s, c.want)
		}
	}
	if m := find(t, res, "Add", "ArithmeticOperator", "a - b"); !slices.Contains(m.KilledBy, "example.com/m/calc#TestAdd") {
		t.Errorf("a - b killed by %v", m.KilledBy)
	}
	if !slices.ContainsFunc(f.ran("base"), func(r string) bool { return strings.HasSuffix(r, "twins false") }) {
		t.Errorf("no run without the copies: %v", f.ran("base"))
	}
}

// TestInterruptedRun: verdicts the interruption cut short are not reported
// or kept as survivors.
func TestInterruptedRun(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.ctx = ctx
	f.onRun = func(n int) {
		if n == 2 {
			cancel()
		}
	}
	res, err := f.run(nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v", err)
	}
	// The third run, and one the other worker had started; no more.
	if n := len(f.ran("run ")); n > 4 {
		t.Errorf("%d runs", n)
	}
	if res != nil {
		pending := 0
		for _, m := range res.Mutants {
			if m.Status == Pending {
				pending++
			}
		}
		if pending == 0 {
			t.Error("nothing pending after the interruption")
		}
	}
	f.ctx = nil
	f.onRun = nil
	again := f.mustRun(nil)
	if again.Ran == 0 || again.Reused == 0 {
		t.Errorf("after the interruption: ran %d, reused %d (the verdicts reached are kept)", again.Ran, again.Reused)
	}
}

// TestSinceRun: --since runs and reports in scope only the mutants on the
// lines changed.
func TestSinceRun(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.mustRun(nil)
	cfg := func(c *Config) { c.Since = "main" }
	f.changes = &gitdiff.Changes{Ranges: map[string][][2]int{"calc/calc.go": {{5, 5}}}}
	res := f.mustRun(cfg)
	for _, m := range res.Mutants {
		if m.InScope != (m.Func == "Pos") {
			t.Errorf("%s %s in scope %v", m.Func, m.Replacement, m.InScope)
		}
	}
	if res.Since != "main" {
		t.Errorf("since %q", res.Since)
	}
	// A new file (untracked, or added whole).
	f.changes = &gitdiff.Changes{Whole: map[string]bool{"calc/calc.go": true}}
	if res := f.mustRun(cfg); len(res.Mutants) == 0 || !res.Mutants[0].InScope {
		t.Errorf("a whole file: %d mutants", len(res.Mutants))
	}
	// No Go file changed, but a mutant given: it runs.
	f.changes = &gitdiff.Changes{}
	res = f.mustRun(func(c *Config) { c.Since, c.Only = "main", []string{res.Mutants[0].Key} })
	if res.Ran != 1 {
		t.Errorf("--only with nothing changed: ran %d", res.Ran)
	}
	f.changes = nil
	if _, err := f.run(cfg); err == nil || !strings.Contains(err.Error(), "not a git repository") {
		t.Errorf("a failing git diff: %v", err)
	}
}

// TestSinceCommands: with --since, a binary whose module code runs
// commands (os/exec) runs whatever changed, as one that links it does; a
// change in a package only probed puts nothing in scope.
func TestSinceCommands(t *testing.T) {
	cli := &fakePkg{
		src: map[string]string{
			"cli.go":      "package cli\n\nimport \"os/exec\"\n\nvar run = exec.Command\n\nfunc Name() string { return \"x\" }\n",
			"cli_test.go": "package cli\n\nimport \"testing\"\n\nfunc TestName(t *testing.T) {}\n",
		},
		calls: map[string][]string{"TestName": {"Name"}},
	}
	util := &fakePkg{
		src:   map[string]string{"util.go": "package util\n\nfunc Twice(x int) int { return x * 2 }\n", "util_test.go": "package util\n\nimport \"testing\"\n\nfunc TestTwice(t *testing.T) {}\n"},
		calls: map[string][]string{"TestTwice": {"Twice"}},
	}
	p := calc()
	p.links = []string{"util", "cli"}
	f := newFake(t, map[string]*fakePkg{"calc": p, "cli": cli, "util": util})
	f.changes = &gitdiff.Changes{Ranges: map[string][][2]int{"calc/calc.go": {{5, 5}}}}
	f.mustRun(func(c *Config) { c.Since = "main" })
	if got := fmt.Sprint(f.ran("dry")); got != "[dry calc dry cli]" {
		t.Errorf("dry runs: %s", got)
	}
	f.changes = &gitdiff.Changes{Ranges: map[string][][2]int{"util/util.go": {{3, 3}}}}
	if res := f.mustRun(func(c *Config) { c.Since, c.Patterns = "main", []string{"./calc", "./cli"} }); len(f.runs) != 0 || len(res.Mutants) != 0 {
		t.Errorf("a change in a package only probed: %d mutants, runs %v", len(res.Mutants), f.runs)
	}
	// Only probed itself (--serial-on), its tests still run: they can run
	// a command that links the mutants.
	f.mustRun(func(c *Config) { c.SerialOn, c.NoCache = []string{"./cli"}, true })
	if got := fmt.Sprint(f.ran("dry")); got != "[dry calc dry cli dry util]" {
		t.Errorf("dry runs with cli only probed: %s", got)
	}
	// Not given (only linked), its tests do not run.
	f.mustRun(func(c *Config) { c.Patterns, c.NoCache = []string{"./calc"}, true })
	if got := fmt.Sprint(f.ran("dry")); got != "[dry calc]" {
		t.Errorf("dry runs of calc: %s", got)
	}
}

// TestDiscoverFails: what stops a run before anything is built.
func TestDiscoverFails(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(f *fakeModule)
		err   string
	}{
		{"outside a module", func(f *fakeModule) { f.env = map[string]string{"GOMOD": os.DevNull} }, "is not inside a Go module"},
		{"without modules", func(f *fakeModule) { f.env = map[string]string{"GOMOD": ""} }, "is not inside a Go module"},
		{"a cache under a file", func(f *fakeModule) { f.write("file", "") }, "file"},
		{"no module path", func(f *fakeModule) { f.write("go.mod", "go 1.27\n") }, "no module path"},
		{"the runtime's directory taken", func(f *fakeModule) { f.write("gomutatorrt/x.go", "package gomutatorrt\n") }, "already exists"},
		{"a package that does not load", func(f *fakeModule) { f.listErr = "syntax error" }, "example.com/m/calc: syntax error"},
	} {
		f := newFake(t, map[string]*fakePkg{"calc": calc()})
		c.setup(f)
		if _, err := f.run(func(cfg *Config) { cfg.CacheDir = filepath.Join(f.root, "file", "cache") }); err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// TestCacheInUse: a run holds its cache: another run on it (a second
// gomutator, or one a test starts on the module under a mutant) stops before
// it writes there, and a run that ends, failing or not, lets go of it.
func TestCacheInUse(t *testing.T) {
	if !canLock {
		t.Skip("no file lock on this platform")
	}
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.listErr = "syntax error"
	if _, err := f.run(nil); err == nil {
		t.Fatal("a package that does not load: no error")
	}
	f.listErr = ""
	f.mustRun(nil) // the failed run let go of the cache
	held, err := os.OpenFile(filepath.Join(f.root, ".gomutator", "lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	if err := lockFile(held); err != nil {
		t.Fatalf("the run did not let go of the cache: %v", err)
	}
	if _, err := f.run(nil); err == nil || !strings.Contains(err.Error(), "is in use by another gomutator run") {
		t.Errorf("a run on a cache in use: %v", err)
	}
}

// TestReportHoldsCache: the run has its result reported (Config.Report)
// while it still holds the cache, where mutation.json goes, and the
// report's error is the run's.
func TestReportHoldsCache(t *testing.T) {
	if !canLock {
		t.Skip("no file lock on this platform")
	}
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	held := false
	_, err := f.run(func(c *Config) {
		c.Report = func(res *Result) error {
			lf, err := os.OpenFile(filepath.Join(f.root, ".gomutator", "lock"), os.O_RDWR, 0)
			if err != nil {
				return err
			}
			defer func() { _ = lf.Close() }()
			held = lockFile(lf) != nil && len(res.Mutants) > 0 && res.Timing.Total > 0
			return errors.New("report failed")
		}
	})
	if !held || err == nil || err.Error() != "report failed" {
		t.Errorf("held %v during the report, run error %v", held, err)
	}
	f.mustRun(nil) // let go of after the report
}

// TestExportData: the packages' imports come from the export data go list
// -export builds (with the build tags), and its error stops the run; a file
// that does not parse stops it too.
func TestExportData(t *testing.T) {
	p := calc()
	p.src["calc.go"] += "\nfunc Run() error { return exec.Command(\"true\").Run() }\n"
	p.src["calc.go"] = strings.Replace(p.src["calc.go"], "package calc\n", "package calc\n\nimport \"os/exec\"\n", 1)
	f := newFake(t, map[string]*fakePkg{"calc": p})
	f.mustRun(func(c *Config) { c.Tags = "it" })
	f.mustRun(func(c *Config) { c.NoCache = true })
	if got := f.flagged("list -e -export"); fmt.Sprint(got) != "[list -e -export -json=ImportPath,Export,Error -tags it os/exec list -e -export -json=ImportPath,Export,Error os/exec]" {
		t.Errorf("export list %q", got)
	}
	if fmt.Sprint(f.exports) != "map[os/exec:/export/os/exec]" {
		t.Errorf("exports %v", f.exports)
	}
	f.exportErr = "no such package"
	if _, err := f.run(func(c *Config) { c.NoCache = true }); err == nil || !strings.Contains(err.Error(), "no such package") {
		t.Errorf("export error: %v", err)
	}
	f.exportErr = ""
	f.write("calc/calc.go", "package calc\n\nfunc (\n")
	if _, err := f.run(nil); err == nil || !strings.Contains(err.Error(), "calc.go") {
		t.Errorf("a file that does not parse: %v", err)
	}
}

// TestTypeErrorRun: a package that does not type-check is not mutated, and
// the run says so.
func TestTypeErrorRun(t *testing.T) {
	p := calc()
	p.src["calc.go"] = "package calc\n\nfunc Add(a, b int) int { return a + c }\n"
	f := newFake(t, map[string]*fakePkg{"calc": p})
	f.pkgs["util"] = &fakePkg{src: map[string]string{
		"util.go":      "package util\n\nfunc Neg(a int) int { return -a }\n",
		"util_test.go": "package util\n\nimport \"testing\"\n\nfunc TestNeg(t *testing.T) {}\n",
	}, calls: map[string][]string{"TestNeg": {"Neg"}}, durations: map[string]float64{"TestNeg": 0.01}}
	f.write("util/util.go", f.pkgs["util"].src["util.go"])
	f.write("util/util_test.go", f.pkgs["util"].src["util_test.go"])
	res := f.mustRun(nil)
	for _, m := range res.Mutants {
		if m.File != "util/util.go" {
			t.Errorf("mutant of %s", m.File)
		}
	}
	if len(res.Mutants) == 0 || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "calc: not mutated, type checking failed") {
		t.Errorf("%d mutants, warnings %q", len(res.Mutants), res.Warnings)
	}
	// The next run does not take the package for one it instrumented.
	f.write("util/util.go", "package util\n\nfunc Neg(a int) int { return 0 - a }\n")
	if res := f.mustRun(nil); len(res.Warnings) != 1 {
		t.Errorf("again: warnings %q", res.Warnings)
	}
}

// TestUnsavedCacheRun: a cache that cannot be written costs the next run
// its reuse, not this run its verdicts.
func TestUnsavedCacheRun(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.fails = killAdd
	res := f.mustRun(nil)
	snap := filepath.Join(f.root, ".gomutator", "snapshot.json")
	if err := os.Remove(snap); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(snap, 0o755); err != nil { // a directory in the way
		t.Fatal(err)
	}
	again := f.mustRun(func(c *Config) { c.NoCache = true })
	sameVerdicts(t, again, res)
	if len(again.Warnings) != 1 || !strings.Contains(again.Warnings[0], "the cache was not saved") {
		t.Errorf("warnings %q", again.Warnings)
	}
}

// TestSlowTestRunsWhole: a slow test is not narrowed down to the subtests
// that reach a mutant: a run of some of them decides nothing (a subtest can
// fail alone over what one left out prepares), and the whole test stops at
// its first failure anyway.
func TestSlowTestRunsWhole(t *testing.T) {
	p := calc()
	p.src["calc_test.go"] += "\nfunc TestSlow(t *testing.T) {}\n"
	p.durations["TestSlow"] = 2
	p.subs = map[string][]fakeSub{"TestSlow": {
		{name: "add", calls: []string{"Add"}},
		{name: "pos", calls: []string{"Pos"}},
		{name: "pos2", calls: []string{"Pos"}},
		{name: "rest"},
	}}
	f := newFake(t, map[string]*fakePkg{"calc": p})
	f.fails = func(m instrument.Mutant, run []string) []string {
		if m.Func == "Add" && m.Mutator == "ArithmeticOperator" {
			return []string{"TestSlow"}
		}
		return nil
	}
	res := f.mustRun(func(c *Config) { c.Jobs = 1 })
	if s := status(res, "Add", "ArithmeticOperator", "a - b"); s != Killed+"/" {
		t.Errorf("a - b: %s", s)
	}
	if s := status(res, "Pos", "EqualityOperator", "a >= 0"); s != Survived+"/" {
		t.Errorf("a >= 0: %s", s)
	}
	for _, r := range append(f.ran("run calc "), f.ran("base")...) {
		if strings.Contains(r, "$/^(") {
			t.Errorf("a run of subtests: %s", r)
		}
	}
	if runs := strings.Join(f.ran("run calc Pos EqualityOperator a >= 0 "), "; "); !strings.Contains(runs, "TestSlow") {
		t.Errorf("a >= 0: %s", runs)
	}
}

// TestTestBinaryFlags: the flags of the dry run (every test once, one at a
// time, with the test log; -test.run when it runs some of the binary's
// tests) and of the mutant runs (the tests that reach the mutant, up to
// the first failure, with the test log).
func TestTestBinaryFlags(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.fails = killAdd
	f.mustRun(nil)
	const dry = `^test calc -test\.count=1 -test\.paniconexit0 -test\.parallel=1 -test\.timeout=1h0m0s -test\.testlogfile=ROOT/\.gomutator/dry/example_com_m_calc-[0-9a-f]{16}\.log`
	mutant := regexp.MustCompile(`^test calc -test\.count=1 -test\.paniconexit0 (-test\.failfast )?-test\.run=\^\(Test(Add|Pos)\)\$ -test\.testlogfile=ROOT/\.gomutator/entered/\d+\.log$`)
	count := func(re *regexp.Regexp) int {
		n := 0
		for _, a := range f.flagged("test ") {
			if re.MatchString(a) {
				n++
			}
		}
		return n
	}
	if n := count(regexp.MustCompile(dry + "$")); n != 1 || len(f.ran("dry")) != 1 {
		t.Errorf("%d dry runs with the flags of %d:\n%s", n, len(f.ran("dry")), strings.Join(f.flagged("test "), "\n"))
	}
	if n := count(mutant); n == 0 || n != len(f.ran("run ")) {
		t.Errorf("%d mutant runs with the flags of %d:\n%s", n, len(f.ran("run ")), strings.Join(f.flagged("test "), "\n"))
	}
	// The killer alone without the mutant, once (did the copies fail it?).
	if n := count(regexp.MustCompile(`^test calc -test\.count=1 -test\.paniconexit0 -test\.run=\^\(TestAdd\)\$$`)); n != 1 {
		t.Errorf("%d runs of the killer alone:\n%s", n, strings.Join(f.flagged("test "), "\n"))
	}
	f.write("calc/calc_test.go", calc().src["calc_test.go"]+"\nfunc TestMore(t *testing.T) {}\n")
	f.mustRun(nil)
	if n := count(regexp.MustCompile(dry + ` -test\.run=\^\(TestMore\)\$$`)); n != 1 {
		t.Errorf("the dry run of the new test only:\n%s", strings.Join(f.flagged("test "), "\n"))
	}
}

// TestPackageVarRunsWholeBinary: where the package or one of its test files
// declares a package-level variable, which one test can set for another, a
// mutant's run is every test of the binary (no -test.run); a blank one is
// no such variable.
func TestPackageVarRunsWholeBinary(t *testing.T) {
	for _, c := range []struct {
		file, decl string
		whole      bool
	}{
		{"calc.go", "", false},
		{"calc.go", "var limit = 3", true},
		{"calc_test.go", "var seen int", true},
		{"calc.go", "var _ = Add", false},
	} {
		p := calc()
		p.src[c.file] += "\n" + c.decl + "\n"
		f := newFake(t, map[string]*fakePkg{"calc": p})
		f.fails = killAdd
		f.mustRun(nil)
		runs := 0
		for _, a := range f.flagged("test ") {
			if !strings.Contains(a, "/entered/") {
				continue // the dry run, a killer alone
			}
			runs++
			if strings.Contains(a, "-test.run=") == c.whole {
				t.Errorf("%s with %q: %s", c.file, c.decl, a)
			}
		}
		if runs == 0 {
			t.Errorf("%s with %q: no mutant run", c.file, c.decl)
		}
	}
}

// TestSerialRuns: the mutant runs of a --serial binary never overlap; the
// others' do.
func TestSerialRuns(t *testing.T) {
	pkgs := map[string]*fakePkg{"calc": calc(), "other": calc()}
	f := newFake(t, pkgs)
	f.runTime = 20 * time.Millisecond
	f.mustRun(func(c *Config) { c.Serial, c.Jobs = []string{"./calc"}, 4 })
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.most["calc"] != 1 || f.most["other"] < 2 {
		t.Errorf("runs at once: calc %d (--serial), other %d", f.most["calc"], f.most["other"])
	}
}

// TestDiscoverSettings: what the run takes from the go command and the
// configuration: the packages listed with their tests and dependencies, the
// module root found from a directory inside it (the working directory by
// default), the cache in it by default, the Go version in the cache key,
// the runtime imported under the module's path.
func TestDiscoverSettings(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	t.Chdir(filepath.Join(f.root, "calc"))
	res := f.mustRun(func(c *Config) { c.Dir, c.CacheDir = "", "" })
	if res.Root != f.root || res.Module != fakeModPath {
		t.Errorf("root %s, module %s", res.Root, res.Module)
	}
	if got := f.flagged("list "); len(got) != 2 || !strings.HasPrefix(got[0], "list -e -deps -test -json=ImportPath,Name,Dir,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,IgnoredGoFiles,EmbedFiles,TestEmbedFiles,XTestEmbedFiles,CFiles,CXXFiles,MFiles,FFiles,SFiles,HFiles,SwigFiles,SwigCXXFiles,SysoFiles,Imports,ImportMap,Deps,Standard,DepOnly,ForTest,Module,Error ") || !strings.HasPrefix(got[1], "list -e -mod=readonly -find -json=ImportPath,Dir,Module,Error ") {
		t.Errorf("go list %v", got)
	}
	if _, err := os.Stat(filepath.Join(f.root, ".gomutator", "snapshot.json")); err != nil {
		t.Errorf("the cache by default: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(f.root, ".gomutator", "overlay.json"))
	if err != nil {
		t.Fatal(err)
	}
	var overlay struct{ Replace map[string]string }
	if err := json.Unmarshal(b, &overlay); err != nil {
		t.Fatal(err)
	}
	inst, err := os.ReadFile(overlay.Replace[filepath.Join(f.root, "calc", "calc.go")])
	if err != nil || !strings.Contains(string(inst), `"`+fakeModPath+`/gomutatorrt"`) {
		t.Errorf("the instrumented file does not import the runtime: %v\n%s", err, inst)
	}
	if _, ok := overlay.Replace[filepath.Join(f.root, "gomutatorrt", "rt.go")]; !ok {
		t.Errorf("no runtime in the overlay: %v", slices.Sorted(maps.Keys(overlay.Replace)))
	}
	if r := f.mustRun(func(c *Config) { c.Dir, c.CacheDir = "", "" }); r.Reused == 0 {
		t.Error("the same go: nothing reused")
	}
	f.env = map[string]string{"GOVERSION": "go1.28"}
	if r := f.mustRun(func(c *Config) { c.Dir, c.CacheDir = "", "" }); r.Reused != 0 {
		t.Errorf("another go version: %d verdicts reused", r.Reused)
	}
}

// TestProgressLog: the steps and the mutants done are logged, the last
// line when all are.
func TestProgressLog(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.fails = killAdd
	res := f.mustRun(nil)
	log := f.log.String()
	killed := 0
	for _, m := range res.Mutants {
		if m.Status == Killed {
			killed++
		}
	}
	last := fmt.Sprintf("gomutator: mutants %d/%d (killed %d, survived %d, timeout 0) ", res.Ran, res.Ran, killed, res.Ran-killed)
	// Done in under 5 s: the last line only.
	if n := strings.Count(log, "gomutator: mutants "); n != 1 || len(res.Warnings) != 0 {
		t.Errorf("%d progress lines, warnings %q:\n%s", n, res.Warnings, log)
	}
	for _, want := range []string{"gomutator: building 1 test binaries\n", "gomutator: dry run: 2 tests in 1 packages\n", last} {
		if !strings.Contains(log, want) {
			t.Errorf("no %q in the log:\n%s", want, log)
		}
	}
	tm := res.Timing
	if tm.List <= 0 || tm.Instrument <= 0 || tm.Build <= 0 || tm.DryRun <= 0 || tm.Mutants <= 0 {
		t.Errorf("timing %+v", tm)
	}
}

// TestBuildFlags: the test binaries build with the overlay, without vet,
// into a directory of the cache, every compile error reported (-e), with
// the build tags given; a site that does not compile is left out and its
// package built again.
func TestBuildFlags(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.compileError = "Add ArithmeticOperator a - b"
	f.mustRun(func(c *Config) { c.Tags = "integration" })
	want := "build -c -json -vet=off -overlay=ROOT/.gomutator/overlay.json -o ROOT/.gomutator/bin/tmp/0/ -gcflags=example.com/m/...=-e -tags integration example.com/m/calc"
	if got := f.flagged("build "); len(got) != 2 || got[0] != want || got[1] != want {
		t.Errorf("builds:\n%s\nwant twice:\n%s", strings.Join(got, "\n"), want)
	}
}

// TestRunOptions: what the configuration passes to the instrumentation and
// to the test binaries.
func TestRunOptions(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	res := f.mustRun(func(c *Config) {
		c.Short = true
		c.ExcludeMutators = []string{"FnValue"}
		c.Tags = "integration"
		c.TestCPU = 2
	})
	if len(f.ran("short calc")) == 0 || len(f.ran("short calc")) != len(f.ran("dry"))+len(f.ran("run ")) {
		t.Errorf("-test.short in %d of %d runs", len(f.ran("short calc")), len(f.ran("dry"))+len(f.ran("run ")))
	}
	// The dry run's too: the tests run alike.
	if n := len(f.ran("dry")) + len(f.ran("run ")); len(f.ran("cpu calc 2")) != n || len(f.ran("cpu ")) != n {
		t.Errorf("-test.cpu=2 in %d of %d runs", len(f.ran("cpu calc 2")), n)
	}
	for _, m := range res.Mutants {
		if m.Mutator == "FnValue" {
			t.Errorf("an excluded mutator: %s %s", m.Func, m.Replacement)
		}
	}
	if got := fmt.Sprint(f.ran("tags")); got != "[tags list integration tags list integration tags test integration]" {
		t.Errorf("build tags: %s", got)
	}
	// Another -test.cpu runs the tests otherwise: nothing is reused.
	cpu := func(n int) func(*Config) {
		return func(c *Config) {
			c.Short, c.ExcludeMutators, c.Tags, c.TestCPU = true, []string{"FnValue"}, "integration", n
		}
	}
	if r := f.mustRun(cpu(2)); r.Reused == 0 {
		t.Error("the same options reuse nothing")
	}
	if r := f.mustRun(cpu(1)); r.Reused != 0 {
		t.Errorf("-test.cpu=1 reused %d verdicts of -test.cpu=2", r.Reused)
	}
}

// TestNewEngineDefaults: what a configuration leaves out, and the
// environment the test binaries inherit without the runtime's variables.
func TestNewEngineDefaults(t *testing.T) {
	t.Setenv("GOMUTATOR_ACTIVE", "p/p.go#1")
	e := newEngine(Config{})
	if e.cfg.Jobs != runtime.GOMAXPROCS(0) || fmt.Sprint(e.cfg.Patterns) != "[./...]" || e.log == nil || e.goRun == nil || e.runBin == nil || e.diff == nil || e.importer == nil {
		t.Errorf("defaults: %+v", e.cfg)
	}
	for _, kv := range e.env {
		if strings.HasPrefix(kv, "GOMUTATOR_") {
			t.Errorf("inherited %s", kv)
		}
	}
	if e := newEngine(Config{Jobs: 3, Patterns: []string{"./p"}}); e.cfg.Jobs != 3 || fmt.Sprint(e.cfg.Patterns) != "[./p]" {
		t.Errorf("given: %+v", e.cfg)
	}
}

// TestMissingOverlaysRun: instrumentation reused from the cache whose
// overlay files are gone is done again.
func TestMissingOverlaysRun(t *testing.T) {
	p := calc()
	f := newFake(t, map[string]*fakePkg{"calc": p})
	f.fails = killAdd
	f.mustRun(nil)
	if err := os.RemoveAll(filepath.Join(f.root, ".gomutator", "overlay")); err != nil {
		t.Fatal(err)
	}
	f.write("calc/calc_test.go", p.src["calc_test.go"]+"\nfunc TestMore(t *testing.T) {}\n")
	res := f.mustRun(nil)
	if _, err := os.Stat(filepath.Join(f.root, ".gomutator", "overlay", "calc", "calc.go")); err != nil {
		t.Error(err)
	}
	if s := status(res, "Add", "ArithmeticOperator", "a - b"); s != Killed+"/" {
		t.Errorf("a - b: %s", s)
	}
}

// TestLateCompileError: a site that stops compiling in a run that reuses
// the cached instrumentation of its package is mapped by instrumenting the
// package again.
func TestLateCompileError(t *testing.T) {
	other := &fakePkg{
		src:   map[string]string{"other.go": "package other\n\nfunc Neg(x int) int { return -x }\n", "other_test.go": "package other\n\nimport \"testing\"\n\nfunc TestNeg(t *testing.T) {}\n"},
		calls: map[string][]string{"TestNeg": {"Neg"}},
	}
	f := newFake(t, map[string]*fakePkg{"calc": calc(), "other": other})
	f.fails = killAdd
	f.mustRun(nil)
	// Only the other package changes; calc's instrumentation comes from the
	// cache, then its binary is rebuilt (a changed test) and rejects a site.
	f.write("other/other.go", "package other\n\nfunc Neg(x int) int { return 0 - x }\n")
	f.write("calc/calc_test.go", calc().src["calc_test.go"]+"\nfunc TestMore(t *testing.T) {}\n")
	f.compileError = "Pos EqualityOperator a >= 0"
	res := f.mustRun(nil)
	if s := status(res, "Pos", "EqualityOperator", "a >= 0"); s != rejectedStatus {
		t.Errorf("the rejected site: %s", s)
	}
	if s := status(res, "Add", "ArithmeticOperator", "a - b"); s != Killed+"/" {
		t.Errorf("another site: %s", s)
	}
}

// TestGoFails: a go command that fails, or answers what cannot be read,
// stops the run with what it said.
func TestGoFails(t *testing.T) {
	for _, c := range []struct {
		name string
		run  func(args ...string) ([]byte, []byte, error)
		err  string
	}{
		{"go env", func(args ...string) ([]byte, []byte, error) { return nil, []byte("no go"), errors.New("exit status 1") }, "go env -json GOMOD GOVERSION GOROOT GOMODCACHE GOWORK GOFLAGS"},
		{"go env output", func(args ...string) ([]byte, []byte, error) { return []byte("{"), nil, nil }, "go env: unexpected end of JSON input"},
		{"go list", nil, "go list: exit status 1\nbroken"},
		{"go list output", nil, "go list output: "},
	} {
		f := newFake(t, map[string]*fakePkg{"calc": calc()})
		cfg := Config{Dir: f.root, CacheDir: filepath.Join(f.root, ".gomutator"), Jobs: 1}
		e := newEngine(cfg)
		e.goRun = func(ctx context.Context, args ...string) ([]byte, []byte, error) {
			if c.run != nil {
				return c.run(args...)
			}
			if args[0] == "list" {
				if c.name == "go list" {
					return nil, []byte("broken"), errors.New("exit status 1")
				}
				return []byte("{\"ImportPath\": 1}"), nil, nil
			}
			return f.goRun(ctx, args...)
		}
		e.runBin = f.runBin
		if _, err := e.run(context.Background()); err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// TestImportsRun: a package that imports others is type-checked with them
// (imported through the package's import map).
func TestImportsRun(t *testing.T) {
	p := calc()
	p.src["calc.go"] = "package calc\n\nimport \"unicode/utf8\"\n\nfunc Width(r rune) int { return utf8.RuneLen(r) + 1 }\n"
	p.calls = map[string][]string{"TestAdd": {"Width"}}
	f := newFake(t, map[string]*fakePkg{"calc": p})
	res := f.mustRun(nil)
	if s := status(res, "Width", "ArithmeticOperator", "utf8.RuneLen(r) - 1"); s != Survived+"/" || len(res.Warnings) != 0 {
		t.Errorf("Width: %q, warnings %q", s, res.Warnings)
	}
}

// TestGCImporter: a package without export data, or with data that is not
// export data, cannot be imported.
func TestGCImporter(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "bad.a")
	if err := os.WriteFile(bad, []byte("not export data"), 0o644); err != nil {
		t.Fatal(err)
	}
	imp := gcImporter(token.NewFileSet(), map[string]string{"bad": bad})
	if _, err := imp.Import("missing"); err == nil || !strings.Contains(err.Error(), "no export data for missing") {
		t.Errorf("missing: %v", err)
	}
	if _, err := imp.Import("bad"); err == nil {
		t.Error("bad export data imported")
	}
}

// TestFlakyAndBrokenRuns: a failure that does not happen again kills
// nothing and is reported with the test that failed; a binary that does not
// start stops the run.
func TestFlakyAndBrokenRuns(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.flaky = "Pos EqualityOperator a >= 0"
	// As the workers interleave: another one's record after each run's own.
	f.onStart = func(string) { f.record("another worker's") }
	res := f.mustRun(nil)
	if s := status(res, "Pos", "EqualityOperator", "a >= 0"); s != Survived+"/" {
		t.Errorf("flaky: %s", s)
	}
	if len(res.Warnings) != 1 || res.Warnings[0] != "1 failing runs passed when run again and killed nothing (flaky tests?): example.com/m/calc#TestPos" {
		t.Errorf("warnings %q", res.Warnings)
	}
	f.noStart = "Add ArithmeticOperator a - b"
	if _, err := f.run(func(c *Config) { c.NoCache, c.Jobs = true, 1 }); err == nil || !strings.Contains(err.Error(), "exec format error") {
		t.Errorf("a binary that does not start: %v", err)
	}
	// No further mutant runs start once the broken binary error is recorded.
	runs := slices.DeleteFunc(slices.Clone(f.runs), func(r string) bool { return !strings.HasPrefix(r, "run ") })
	if i := slices.Index(runs, "run calc Add ArithmeticOperator a - b ^(TestAdd)$"); i < 0 || len(runs)-i-1 > 0 {
		t.Errorf("runs after the failure:\n%s", strings.Join(runs, "\n"))
	}
	// The broken run keeps nothing: the cache is the first run's.
	f.noStart = ""
	if res := f.mustRun(nil); res.Ran > 1 { // the flaky one, unconfirmed
		t.Errorf("after the broken run: ran %d", res.Ran)
	}
}

// TestRunOutsideModule: Run with the real go command, in a directory
// outside any module, stops before anything else.
func TestRunOutsideModule(t *testing.T) {
	t.Setenv("GOFLAGS", "")
	t.Setenv("GO111MODULE", "")
	dir := t.TempDir()
	t.Setenv("GOWORK", "off")
	if _, err := Run(context.Background(), Config{Dir: dir}); err == nil || !strings.Contains(err.Error(), "is not inside a Go module") {
		t.Errorf("error %v", err)
	}
}

// TestLinkedPackagesRun: a package of the module that only the tests of
// the packages given link is probed, not mutated; --serial and --serial-on
// keep runs from overlapping.
func TestLinkedPackagesRun(t *testing.T) {
	util := &fakePkg{
		src:   map[string]string{"util.go": "package util\n\nfunc Twice(x int) int { return x * 2 }\n", "util_test.go": "package util\n\nimport \"testing\"\n\nfunc TestTwice(t *testing.T) {}\n"},
		calls: map[string][]string{"TestTwice": {"Twice"}},
	}
	p := calc()
	p.links = []string{"util"}
	p.calls["TestAdd"] = []string{"Add", "Twice"}
	f := newFake(t, map[string]*fakePkg{"calc": p, "util": util})
	f.fails = killAdd
	res := f.mustRun(func(c *Config) {
		c.Patterns = []string{"./calc"}
		c.Serial = []string{"./calc"}
		c.SerialOn = []string{"./util"}
	})
	for _, m := range res.Mutants {
		if m.Func == "Twice" {
			t.Errorf("a package only linked was mutated: %s %s", m.Func, m.Replacement)
		}
	}
	if s := status(res, "Add", "ArithmeticOperator", "a - b"); s != Killed+"/" {
		t.Errorf("a - b: %s", s)
	}
	if got := fmt.Sprint(f.ran("dry")); got != "[dry calc]" { // not util's tests
		t.Errorf("dry runs: %s", got)
	}
	// Given too, both are mutated; an edit of util runs calc's tests again.
	all := func(c *Config) { c.Patterns = []string{"./..."} }
	f.mustRun(all)
	f.write("util/util.go", "package util\n\nfunc Twice(x int) int { return x + x }\n")
	res = f.mustRun(all)
	if s := status(res, "Twice", "ArithmeticOperator", "x - x"); s != Survived+"/" {
		t.Errorf("x - x: %s", s)
	}
	if fmt.Sprint(f.ran("dry")) != "[dry calc dry util]" {
		t.Errorf("dry runs after util's edit: %v", f.ran("dry"))
	}
}

// TestHitLimitsBySite: every mutant of a site gets the hit limit of the
// site's evaluations in the dry run, which the runtime counts at the site's
// first mutant.
func TestHitLimitsBySite(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.evaluations = 50_000
	f.mustRun(nil)
	got := map[string]bool{}
	for _, r := range f.ran("limit Pos ") {
		got[r[strings.LastIndexByte(r, ' ')+1:]] = true
	}
	if fmt.Sprint(got) != "map[5000000:true]" {
		t.Errorf("limits of Pos's mutants: %v", f.ran("limit Pos "))
	}
	// A site evaluated less often gets a million at least.
	f = newFake(t, map[string]*fakePkg{"calc": calc()})
	f.mustRun(nil)
	got = map[string]bool{}
	for _, r := range f.ran("limit ") {
		got[r[strings.LastIndexByte(r, ' ')+1:]] = true
	}
	if fmt.Sprint(got) != "map[1000000:true]" {
		t.Errorf("limits of mutants evaluated once: %v", f.ran("limit "))
	}
}

// TestOptionsAfterCachedRun: options that change the mutants or what the
// tests see are not answered with the last run's verdicts.
func TestOptionsAfterCachedRun(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.mustRun(nil)
	exclude := func(c *Config) { c.ExcludeMutators = []string{"FnValue"} }
	for _, m := range f.mustRun(exclude).Mutants {
		if m.Mutator == "FnValue" {
			t.Errorf("an excluded mutator: %s %s", m.Func, m.Replacement)
		}
	}
	f.mustRun(func(c *Config) {
		exclude(c)
		c.WorkerEnv = []string{"POLICY=strict"}
	})
	if len(f.ran("run ")) == 0 {
		t.Error("another --worker-env ran no mutant")
	}
}

// TestSelectionBreaksKiller: a test that fails on its own, without the
// mutant, for want of a test that does not reach the mutant (one that
// prepares what it uses) does not kill the mutant: all the binary's tests
// decide.
func TestSelectionBreaksKiller(t *testing.T) {
	p := calc()
	p.src["use_test.go"] = "package calc\n\nimport \"testing\"\n\nfunc TestPrep(t *testing.T) {}\n\nfunc TestUse(t *testing.T) {}\n"
	p.calls["TestUse"] = []string{"Add"}
	f := newFake(t, map[string]*fakePkg{"calc": p})
	f.needs = map[string]string{"TestUse": "TestPrep"}
	res := f.mustRun(nil)
	if s := status(res, "Add", "ArithmeticOperator", "a - b"); s != Survived+"/" {
		t.Errorf("a - b, which no test checks: %s", s)
	}
	if got := f.ran("run calc Add ArithmeticOperator a - b "); fmt.Sprint(got) != "[run calc Add ArithmeticOperator a - b  run calc Add ArithmeticOperator a - b ^(TestUse|TestAdd)$ run calc Add ArithmeticOperator a - b ^(TestUse|TestAdd)$]" {
		t.Errorf("runs %q", got)
	}

	// TestUse, prepared, checks the sum.
	f.fails = func(m instrument.Mutant, run []string) []string {
		if m.Func == "Add" && m.Mutator == "ArithmeticOperator" && slices.Contains(run, "TestPrep") {
			return []string{"TestUse"}
		}
		return nil
	}
	res = f.mustRun(func(c *Config) { c.NoCache = true })
	if s := status(res, "Add", "ArithmeticOperator", "a - b"); s != Killed+"/" {
		t.Errorf("a - b, which TestUse checks: %s", s)
	}
	for _, m := range res.Mutants {
		if m.Status == Killed && fmt.Sprint(m.KilledBy) != "["+fakeModPath+"/calc#TestUse]" {
			t.Errorf("%s %s killed by %v", m.Func, m.Replacement, m.KilledBy)
		}
	}
}

// TestSelectionBrokenByAnEarlierTest: the tests selected for a mutant fail
// without it when one of them leaves behind what the killer trips on, which
// a test the selection left out cleans up: all the binary's tests decide,
// and the verdict holds while they all are the same.
func TestSelectionBrokenByAnEarlierTest(t *testing.T) {
	p := calc()
	p.src["use_test.go"] = "package calc\n\nimport \"testing\"\n\nfunc TestFirst(t *testing.T) {}\n\nfunc TestBetween(t *testing.T) {}\n\nfunc TestUse(t *testing.T) {}\n"
	p.calls["TestFirst"] = []string{"Add"}
	p.calls["TestUse"] = []string{"Add"}
	f := newFake(t, map[string]*fakePkg{"calc": p})
	f.breaks = map[string][2]string{"TestUse": {"TestFirst", "TestBetween"}}
	res := f.mustRun(nil)
	if s := status(res, "Add", "ArithmeticOperator", "a - b"); s != Survived+"/" {
		t.Errorf("a - b, which no test checks: %s", s)
	}
	if got := f.ran("base calc ^(TestFirst|TestUse|TestAdd)$ "); len(got) != 1 {
		t.Errorf("the selection up to the killer was not run without the mutant: %v", f.ran("base "))
	}
	baseFlag := "test calc -test.count=1 -test.paniconexit0 -test.run=^(TestFirst|TestUse|TestAdd)$"
	baseCount := 0
	for _, fl := range f.flagged(baseFlag) {
		if fl == baseFlag {
			baseCount++
		}
	}
	if baseCount != 1 {
		t.Errorf("the flags of that run: %q", f.flagged("test calc"))
	}
	again := f.mustRun(nil)
	if m := find(t, again, "Add", "ArithmeticOperator", "a - b"); !m.Reused {
		t.Error("a verdict of all the tests, all the same: not reused")
	}
	f.write("calc/use_test.go", p.src["use_test.go"]+"\nfunc TestMore(t *testing.T) {}\n")
	if m := find(t, f.mustRun(nil), "Add", "ArithmeticOperator", "a - b"); m.Reused {
		t.Error("a verdict of all the tests, one more test: reused")
	}
}

// TestWhatMutantRunsReadOrMiss: a verdict whose runs read a file the dry
// run did not see holds while the file is the same; one whose runs did not
// write what they entered is not reused.
func TestWhatMutantRunsReadOrMiss(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.write("calc/mode.txt", "a")
	f.reads = func(m instrument.Mutant) []string {
		if m.Func == "Add" {
			return []string{"calc/mode.txt"}
		}
		return nil
	}
	f.mustRun(nil)
	if m := find(t, f.mustRun(nil), "Add", "ArithmeticOperator", "a - b"); !m.Reused {
		t.Error("nothing changed: not reused")
	}
	f.write("calc/mode.txt", "b")
	res := f.mustRun(nil)
	if m := find(t, res, "Add", "ArithmeticOperator", "a - b"); m.Reused {
		t.Error("a file its runs read changed: reused")
	}
	if m := find(t, res, "Pos", "EqualityOperator", "a >= 0"); !m.Reused {
		t.Error("a file another mutant's runs read changed: not reused")
	}

	g := newFake(t, map[string]*fakePkg{"calc": calc()})
	g.noRuntime = true
	g.mustRun(nil)
	if r := g.mustRun(nil); r.Reused != 0 {
		t.Errorf("runs that wrote nothing of what they entered: %d verdicts reused", r.Reused)
	}
}

// TestReadsNotLogged: the testing package writes the test log out as m.Run()
// returns, and what the processes the tests start read is not in it: a
// verdict whose runs ended another way (whatever the tests printed: the
// runtime notes that m.Run() returned) or started an instrumented process
// is not reused, as what they read is not known; nor one that TestMain's
// code after m.Run() decided.
func TestReadsNotLogged(t *testing.T) {
	sub := func(m instrument.Mutant) bool { return m.Func == "Add" && m.Mutator == "ArithmeticOperator" }
	code := func(c int) func(instrument.Mutant) int {
		return func(m instrument.Mutant) int {
			if sub(m) {
				return c
			}
			return 0
		}
	}
	for _, c := range []struct {
		name, want string
		set        func(f *fakeModule)
	}{
		{"a panic in a goroutine", Killed + "/", func(f *fakeModule) { f.strays = sub }},
		{"TestMain's code after m.Run()", Killed + "/", func(f *fakeModule) { f.after = code(1) }},
		{"an exit in a test", Killed + "/", func(f *fakeModule) { f.exits = code(1) }},
		{"a timeout", Timeout + "/" + ReasonTimeLimit, func(f *fakeModule) { f.hangs = sub }},
		{"a process the tests start", Survived + "/", func(f *fakeModule) { f.spawns = sub }},
	} {
		f := newFake(t, map[string]*fakePkg{"calc": calc()})
		c.set(f)
		if s := status(f.mustRun(nil), "Add", "ArithmeticOperator", "a - b"); s != c.want {
			t.Errorf("%s: %s, want %s", c.name, s, c.want)
		}
		res := f.mustRun(nil)
		if m := find(t, res, "Add", "ArithmeticOperator", "a - b"); m.Reused {
			t.Errorf("%s: reused", c.name)
		}
		if m := find(t, res, "Pos", "EqualityOperator", "a >= 0"); !m.Reused {
			t.Errorf("%s: another mutant not reused", c.name)
		}
	}
}

// TestProcessStarted: the verdict of a mutant whose runs started a process
// is not reused: what the process read is in no test log, whether it links
// instrumented packages or not (a script). A process that ended and was
// waited for is known from the runtime's note (KidsMark), in any binary;
// another from the test log, which names a file that can be executed
// (os.StartProcess logs the open of the program), in a binary whose code
// can start one. A mutant whose runs opened other files is reused.
//
// The log alone, read only where a package could not give the runtime the
// system calls and the binary's code imported os/exec, let the verdicts of
// the others be reused once what the process read had changed.
func TestProcessStarted(t *testing.T) {
	run := func(t *testing.T, commands bool, calcSrc func(string) string, kids func(instrument.Mutant) bool) (add, pos *MutantResult) {
		cli := &fakePkg{src: map[string]string{"cli.go": "package cli\n\nimport \"os/exec\"\n\nvar Run = exec.Command\n"}}
		p := calc()
		p.src["calc.go"] = calcSrc(p.src["calc.go"])
		if commands {
			p.links = []string{"cli"}
		}
		f := newFake(t, map[string]*fakePkg{"calc": p, "cli": cli})
		f.write("calc/data.txt", "a")
		f.write("calc/tool.sh", "#!/bin/sh\n")
		if err := os.Chmod(filepath.Join(f.root, "calc", "tool.sh"), 0o755); err != nil {
			t.Fatal(err)
		}
		f.reads = func(m instrument.Mutant) []string {
			switch m.Func {
			case "Add":
				return []string{"calc/tool.sh"}
			case "Pos":
				return []string{"calc/data.txt"}
			}
			return nil
		}
		f.kids = kids
		f.mustRun(nil)
		res := f.mustRun(nil)
		return find(t, res, "Add", "ArithmeticOperator", "a - b"), find(t, res, "Pos", "EqualityOperator", "a >= 0")
	}
	same := func(src string) string { return src }
	// calc with syscall among its dependencies: every instrumented package
	// has the call of Sys, and a command built from them marks itself. A
	// script does not.
	withSys := func(src string) string {
		return strings.Replace(src, "package calc\n", "package calc\n\nimport \"os/exec\"\n\nvar _ = exec.Command\n", 1)
	}
	for name, calcSrc := range map[string]func(string) string{"no call of Sys": same, "the call of Sys": withSys} {
		add, pos := run(t, true, calcSrc, nil)
		if add.Reused {
			t.Errorf("%s: its runs opened a file that can be executed: reused", name)
		}
		if !pos.Reused && runtime.GOOS != "windows" { // no mode to tell there: every file counts
			t.Errorf("%s: its runs opened a file that cannot be executed: not reused", name)
		}
	}
	// No code of the binary is seen to start a process: the files its runs
	// open are read, not run.
	if add, pos := run(t, false, same, nil); !add.Reused || !pos.Reused {
		t.Errorf("a binary whose code starts no process: reused %v, %v", add.Reused, pos.Reused)
	}
	// The runtime's note needs neither.
	add, pos := run(t, false, same, func(m instrument.Mutant) bool { return m.Func == "Add" })
	if add.Reused || !pos.Reused {
		t.Errorf("a process its runs started ended: reused %v; none: reused %v", add.Reused, pos.Reused)
	}
}

// TestProcessStartedDryRun: the dry run of a binary whose tests started a
// process is made again at every run (BinaryState.Kids), as one whose
// command left records is: by the host's record that it started one, or by
// a program its test log names where its code can start one. Not one whose
// tests opened only files that cannot be executed.
func TestProcessStartedDryRun(t *testing.T) {
	for _, c := range []struct {
		commands bool
		opened   string
		kids     []string
		again    bool
	}{
		{true, "calc/tool.sh", nil, true},
		{true, "calc/data.txt", nil, runtime.GOOS == "windows"},
		{false, "calc/tool.sh", nil, false},
		{false, "calc/data.txt", []string{"TestAdd"}, true},
		{false, "calc/data.txt", []string{""}, true},
	} {
		cli := &fakePkg{src: map[string]string{"cli.go": "package cli\n\nimport \"os/exec\"\n\nvar Run = exec.Command\n"}}
		p := calc()
		if c.commands {
			p.links = []string{"cli"}
		}
		f := newFake(t, map[string]*fakePkg{"calc": p, "cli": cli})
		f.write("calc/data.txt", "a")
		f.write("calc/tool.sh", "#!/bin/sh\n")
		if err := os.Chmod(filepath.Join(f.root, "calc", "tool.sh"), 0o755); err != nil {
			t.Fatal(err)
		}
		f.dryOpens, f.dryKids = []string{c.opened}, c.kids
		f.mustRun(nil)
		f.mustRun(nil)
		if got := len(f.ran("dry")) > 0; got != c.again {
			t.Errorf("code that can start a process %v, the tests opened %s, processes started in %q: dry run again %v, want %v", c.commands, c.opened, c.kids, got, c.again)
		}
	}
}

// TestKidsCandidates: the tests of a binary that started a process (the
// host's records) run for the mutants of the packages that cannot give the
// runtime the system calls, whichever binary it is: a command a test
// builds and runs can link them and record nothing. Such a mutant was
// NoCoverage, though go test kills it. All the binary's tests: the one
// that fails on what the process wrote (reader) need not be the one that
// started it, nor the one that ran as the system told of it (Codex review
// 24, 8: that one alone ran, and the mutant survived). A package that
// gives the call is followed by what its commands record, and gets no test
// this way.
func TestKidsCandidates(t *testing.T) {
	for _, c := range []struct {
		name, runner string
		pure         bool
		reader       string
		want         string
	}{
		// The binary of runner links no package with mutants: it runs
		// because its code can start a process.
		{"os/exec", "package runner\n\nimport \"os/exec\"\n\nvar Run = exec.Command\n", true, "TestRun", "Killed example.com/m/runner#TestRun"},
		{"os.StartProcess", "package runner\n\nimport \"os\"\n\nvar Run = os.StartProcess\n", true, "TestRun", "Killed example.com/m/runner#TestRun"},
		{"another test reads", "package runner\n\nimport \"os/exec\"\n\nvar Run = exec.Command\n", true, "TestOther", "Killed example.com/m/runner#TestOther"},
		{"a package with the call of Sys", "package runner\n\nimport \"os/exec\"\n\nvar Run = exec.Command\n", false, "TestRun", "Survived "},
	} {
		p := calc()
		if !c.pure {
			p.src["calc.go"] = strings.Replace(p.src["calc.go"], "package calc\n", "package calc\n\nimport \"os/exec\"\n\nvar _ = exec.Command\n", 1)
		}
		runner := &fakePkg{
			src:       map[string]string{"runner.go": c.runner, "runner_test.go": "package runner\n\nimport \"testing\"\n\nfunc TestRun(t *testing.T) {}\n\nfunc TestOther(t *testing.T) {}\n"},
			durations: map[string]float64{"TestRun": 0.01, "TestOther": 0.01},
		}
		f := newFake(t, map[string]*fakePkg{"calc": p, "runner": runner})
		f.dryKids = []string{"TestRun"}
		f.fails = func(m instrument.Mutant, run []string) []string {
			if m.Func == "Add" && m.Mutator == "ArithmeticOperator" && slices.Contains(run, c.reader) {
				return []string{c.reader}
			}
			return nil
		}
		res := f.mustRun(nil)
		add := find(t, res, "Add", "ArithmeticOperator", "a - b")
		if got := add.Status + " " + strings.Join(add.KilledBy, ","); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// TestSysCommands: where a binary can start commands and an instrumented
// package cannot give the runtime the system calls, the module's commands
// get a file with the call of Sys through the overlay: those go list ./...
// names that are not instrumented and have no tests, one whose only Go file
// imports "C" too. The file is the command's first, by a name no file of
// the command has: a file of the name gomutator would take does not leave
// the command without. Elsewhere go list is not asked.
func TestSysCommands(t *testing.T) {
	command := func(more map[string]string) *fakePkg {
		src := map[string]string{"main.go": "package main\n\nfunc main() {}\n"}
		maps.Copy(src, more)
		return &fakePkg{src: src}
	}
	sysFiles := func(f *fakeModule) []string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(f.root, ".gomutator", "overlay.json"))
		if err != nil {
			t.Fatal(err)
		}
		var overlay struct{ Replace map[string]string }
		if err := json.Unmarshal(b, &overlay); err != nil {
			t.Fatal(err)
		}
		var got []string
		for k, v := range overlay.Replace {
			if !strings.HasSuffix(k, "gomutator_sys.go") {
				continue
			}
			if _, ok := overlay.Replace[strings.TrimSuffix(k, "_sys.go")+".go"]; ok {
				continue // an instrumented package's own, beside the file of its variables
			}
			if _, ok := overlay.Replace[filepath.Join(filepath.Dir(k), "main.go")]; ok {
				continue // an instrumented package main (inline file var, no 0!gomutator.go)
			}
			rel, _ := filepath.Rel(f.root, k)
			got = append(got, filepath.ToSlash(rel))
			if src, err := os.ReadFile(v); err != nil || string(src) != string(instrument.SysFile(fakeModPath+"/gomutatorrt", nil)) {
				t.Errorf("%s: %v\n%s", rel, err, src)
			}
			// The first of the directory's Go files, as the go command
			// sorts them.
			names, err := os.ReadDir(filepath.Dir(k))
			if err != nil {
				t.Fatal(err)
			}
			for _, de := range names {
				if strings.HasSuffix(de.Name(), ".go") && de.Name() <= filepath.Base(k) {
					t.Errorf("%s is not before %s", rel, de.Name())
				}
			}
		}
		slices.Sort(got)
		return got
	}
	const list = "list -e -deps -json=ImportPath,Name,Dir,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,IgnoredGoFiles,ImportMap,Deps,DepOnly,Module"
	pkgs := func(links ...string) map[string]*fakePkg {
		p := calc()
		p.links = links
		return map[string]*fakePkg{
			"calc":        p,
			"cli":         {src: map[string]string{"cli.go": "package cli\n\nimport \"os/exec\"\n\nvar Run = exec.Command\n"}},
			"tool/main":   command(nil),
			"other/main":  command(nil),
			"tested/main": command(map[string]string{"main_test.go": "package main\n"}),
			"own/main":    command(map[string]string{"0!gomutator_sys.go": "//go:build ignore\n\npackage main\n", "0.go": "package main\n"}),
			"cgo/main":    {src: map[string]string{"main.go": "package main\n\nimport \"C\"\n\nfunc main() {}\n"}},
			"lib":         {src: map[string]string{"lib.go": "package lib\n"}},
		}
	}
	f := newFake(t, pkgs("cli"))
	f.mustRun(func(c *Config) { c.Patterns, c.Tags = []string{"./calc", "./other/main"}, "it" })
	if got := sysFiles(f); fmt.Sprint(got) != "[cgo/main/0!gomutator_sys.go own/main/0!!gomutator_sys.go tool/main/0!gomutator_sys.go]" {
		t.Errorf("commands with the call of Sys added: %v", got)
	}
	if got := f.flagged(list); fmt.Sprint(got) != "["+list+" -tags it ./...]" {
		t.Errorf("go list for the commands: %v", got)
	}
	// No binary that can start a command: nothing asked, nothing added.
	g := newFake(t, pkgs())
	g.mustRun(func(c *Config) { c.Patterns = []string{"./calc"} })
	if got, asked := sysFiles(g), g.flagged(list); len(got) != 0 || len(asked) != 0 {
		t.Errorf("no binary can start a command: files %v, go list %v", got, asked)
	}
}

// TestPanicRecorded: a mutant that makes a test panic is decided by runs
// that end at the panic, as go test does (PanicMark); the runtime writes
// the test log out first (DyingMark), so the runs' records hold what they
// read. The verdict is not reused, with nothing changed either: between the
// mark and the end of the process a timer or a finalizer may read what the
// log does not hold (blind). No run is made for the records alone.
func TestPanicRecorded(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.exits = func(m instrument.Mutant) int {
		if m.Func == "Add" && m.Mutator == "ArithmeticOperator" {
			return 2
		}
		return 0
	}
	f.reads = func(m instrument.Mutant) []string {
		if m.Func == "Add" && m.Mutator == "ArithmeticOperator" {
			return []string{"calc/mode.txt"}
		}
		return nil
	}
	f.write("calc/mode.txt", "a")
	res := f.mustRun(nil)
	if m := find(t, res, "Add", "ArithmeticOperator", "a - b"); m.Status != Killed || len(m.KilledBy) != 1 || m.KilledBy[0] != "example.com/m/calc#TestAdd" {
		t.Errorf("a - b: %s, killed by %v", m.Status, m.KilledBy)
	}
	runs := 0
	for _, r := range f.runs {
		if strings.HasPrefix(r, "run calc Add ArithmeticOperator a - b ") {
			runs++
		}
	}
	if runs != 2 {
		t.Errorf("%d runs of a - b, want 2 (the run, its confirmation)", runs)
	}
	if m := find(t, f.mustRun(nil), "Add", "ArithmeticOperator", "a - b"); m.Status != Killed || m.Reused {
		t.Errorf("a - b with nothing changed: %s, reused %v (want Killed, reused false: panic runs are blind)", m.Status, m.Reused)
	}
	f.write("calc/mode.txt", "b")
	if m := find(t, f.mustRun(nil), "Add", "ArithmeticOperator", "a - b"); m.Reused {
		t.Error("a - b reused once what its runs read changed")
	}
}

// TestKillerOfTheSelection: failures noted after the run's own (a test that
// ran beside the failing one in parallel ran tests of its own with
// testing.RunTests) do not make the killer: not a name the binary does not
// have, nor a test of it the run did not select. The killer is the test
// that failed, and the verdict is reused.
func TestKillerOfTheSelection(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.fails = killAdd
	f.foreignFails = []string{"TestPos", "ProbeParallel"}
	m := find(t, f.mustRun(nil), "Add", "ArithmeticOperator", "a - b")
	if m.Status != Killed || !slices.Equal(m.KilledBy, []string{"example.com/m/calc#TestAdd"}) {
		t.Errorf("a - b: %s, killed by %v", m.Status, m.KilledBy)
	}
	if m := find(t, f.mustRun(nil), "Add", "ArithmeticOperator", "a - b"); m.Status != Killed || !m.Reused {
		t.Errorf("a - b with nothing changed: %s, reused %v", m.Status, m.Reused)
	}
}

// TestEnteredUnderMutant: a verdict holds only while the functions its runs
// entered beyond what its tests' fingerprints hash stay the same: a mutant
// that turns a branch into code the original never runs.
func TestEnteredUnderMutant(t *testing.T) {
	p := calc()
	p.src["calc.go"] += "\nfunc hidden() int { return 2 }\n"
	f := newFake(t, map[string]*fakePkg{"calc": p})
	f.fails = killAdd
	f.enters = func(m instrument.Mutant) []string {
		if m.Func == "Add" && m.Mutator == "ArithmeticOperator" {
			return []string{"hidden"}
		}
		return nil
	}
	f.mustRun(nil)
	f.write("calc/calc.go", strings.Replace(p.src["calc.go"], "return 2", "return 1", 1))
	f.mustRun(nil)
	if got := f.ran("run "); len(got) == 0 || slices.ContainsFunc(got, func(r string) bool { return !strings.HasPrefix(r, "run calc Add ArithmeticOperator ") }) {
		t.Errorf("after hidden changed: %q", got)
	}
}

// TestSinceRunsLess: with --since, a diff that touches no mutated file ends
// the run before anything is built; one that does dry-runs only the binaries
// that link a changed package, and the others' tests collect their coverage
// in a later run.
func TestSinceRunsLess(t *testing.T) {
	util := &fakePkg{
		src:   map[string]string{"util.go": "package util\n\nfunc Twice(x int) int { return x * 2 }\n", "util_test.go": "package util\n\nimport \"testing\"\n\nfunc TestTwice(t *testing.T) {}\n"},
		calls: map[string][]string{"TestTwice": {"Twice"}},
	}
	f := newFake(t, map[string]*fakePkg{"calc": calc(), "util": util})
	f.mustRun(nil)
	since := func(c *Config) { c.Since = "main" }

	f.changes = &gitdiff.Changes{Ranges: map[string][][2]int{"calc/calc_test.go": {{1, 1}}, "README.md": {{1, 1}}}}
	if res := f.mustRun(since); len(res.Mutants) != 0 || len(f.ran("build")) != 0 || len(f.ran("dry")) != 0 {
		t.Errorf("no mutated file changed: %d mutants, runs %v", len(res.Mutants), f.runs)
	}

	f.write("calc/calc.go", strings.Replace(calc().src["calc.go"], "a > 0", "a > 1", 1))
	f.write("util/util_test.go", util.src["util_test.go"]+"\nfunc TestMore(t *testing.T) {}\n")
	f.changes = &gitdiff.Changes{Ranges: map[string][][2]int{"calc/calc.go": {{5, 5}}}}
	f.mustRun(since)
	if fmt.Sprint(f.ran("dry")) != "[dry calc]" {
		t.Errorf("dry runs with --since: %v", f.ran("dry"))
	}
	f.mustRun(nil)
	if fmt.Sprint(f.ran("dry")) != "[dry util]" {
		t.Errorf("dry runs after: %v", f.ran("dry"))
	}
}

// TestShardRuns: the shards of a run split its mutants by id: each is in
// scope in exactly one, which runs only its own.
func TestShardRuns(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.mustRun(func(c *Config) { c.NoCache = true })
	all := len(f.ran("run "))
	inScope := map[string]int{}
	ran := 0
	for k := 1; k <= 2; k++ {
		res := f.mustRun(func(c *Config) { c.NoCache, c.Shard, c.Shards = true, k, 2 })
		if res.Shard != fmt.Sprintf("%d/2", k) {
			t.Errorf("shard %q", res.Shard)
		}
		n := 0
		for _, m := range res.Mutants {
			if m.InScope {
				inScope[m.Key]++
				n++
			}
		}
		if n == 0 || n == len(res.Mutants) {
			t.Errorf("shard %d/2: %d of %d mutants", k, n, len(res.Mutants))
		}
		ran += len(f.ran("run "))
	}
	for k, n := range inScope {
		if n != 1 {
			t.Errorf("%s in %d shards", k, n)
		}
	}
	if ran != all {
		t.Errorf("the shards ran %d mutant runs, the whole run %d", ran, all)
	}
}

// TestJobsCheapestFirst: the mutants run cheapest first (their tests'
// dry-run time), those of the same cost in the order they come.
func TestJobsCheapestFirst(t *testing.T) {
	p := calc()
	p.durations = map[string]float64{"TestAdd": 0.05, "TestPos": 0.01}
	f := newFake(t, map[string]*fakePkg{"calc": p})
	f.mustRun(func(c *Config) { c.Jobs = 1 })
	var got []string
	ran := map[string]bool{}
	for _, r := range f.runs { // one worker: in the order they ran
		if strings.HasPrefix(r, "run ") {
			r = r[:strings.LastIndexByte(r, ' ')] // the filter
			got = append(got, r)
			ran[r] = true
		}
	}
	var want []string
	for _, fn := range []string{"Pos", "Add"} {
		for _, m := range f.e.allMutants() {
			if r := "run calc " + m.Func + " " + m.Mutator + " " + m.Replacement; m.Func == fn && ran[r] {
				want = append(want, r)
			}
		}
	}
	if len(want) < 4 || !slices.Equal(got, want) {
		t.Errorf("ran\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestSerialTakesAnother: a worker whose next mutant waits for a --serial
// binary that another runs takes, among the next few, one whose binary is
// free; every mutant still runs once.
func TestSerialTakesAnother(t *testing.T) {
	ser := &fakePkg{
		src:       map[string]string{"ser.go": "package ser\n\nfunc Neg(x int) int { return -x }\n", "ser_test.go": "package ser\n\nimport \"testing\"\n\nfunc TestNeg(t *testing.T) {}\n"},
		calls:     map[string][]string{"TestNeg": {"Neg"}},
		durations: map[string]float64{"TestNeg": 0.01},
	}
	// other's Add mutants run first, then ser's, then other's Pos mutants.
	other := calc()
	other.durations = map[string]float64{"TestAdd": 0.001, "TestPos": 0.5}
	f := newFake(t, map[string]*fakePkg{"ser": ser, "other": other})
	f.runTime = 10 * time.Millisecond
	var mu sync.Mutex
	others, sers := 0, 0
	waited := false
	f.onStart = func(rel string) {
		mu.Lock()
		if rel == "other" {
			others++
			first := others == 1
			mu.Unlock()
			if first {
				time.Sleep(100 * time.Millisecond) // the workers out of step
			}
			return
		}
		sers++
		first, before := sers == 1, others
		mu.Unlock()
		if !first {
			return
		}
		// The other worker, finding ser's binary busy, runs one of other's
		// mutants meanwhile.
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			mu.Lock()
			started := others > before
			mu.Unlock()
			if started {
				return
			}
		}
		waited = true
	}
	res := f.mustRun(func(c *Config) { c.Serial, c.Jobs = []string{"./ser"}, 2 })
	if waited {
		t.Error("the other worker waited for ser's binary")
	}
	var runs []string
	for _, r := range f.runs {
		if strings.HasPrefix(r, "run ") {
			runs = append(runs, r)
		}
	}
	seen := map[string]bool{}
	for _, r := range runs {
		if seen[r] {
			t.Errorf("ran twice: %s", r)
		}
		seen[r] = true
	}
	if res.Ran != len(runs) {
		t.Errorf("%d mutants ran, %d runs", res.Ran, len(runs))
	}
	for _, m := range res.Mutants {
		if m.Status == Pending {
			t.Errorf("pending: %s %s %s", m.Func, m.Mutator, m.Replacement)
		}
	}
}

// TestOnlyBuildsWhatTheDryRunDidNot: --only on a run with nothing changed
// runs no dry run; the binary is built before the mutants run. A site it
// rejects is left out, which renumbers the mutants after it in their file:
// the mutant given still runs as itself, and one given at the rejected site
// is a compile error, not run.
func TestOnlyBuildsWhatTheDryRunDidNot(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	cold := f.mustRun(nil)
	keys := map[string]string{}
	for _, m := range cold.Mutants {
		keys[m.Func+" "+m.Mutator+" "+m.Replacement] = m.Key
	}
	f.compileError = "Add ArithmeticOperator a - b"
	res := f.mustRun(func(c *Config) {
		c.Only = []string{keys["Pos EqualityOperator a >= 0"], keys["Add ArithmeticOperator a - b"]}
	})
	if got := fmt.Sprint(f.ran("build"), f.ran("dry")); got != "[build example.com/m/calc build example.com/m/calc] []" || strings.Contains(f.log.String(), "dry run") {
		t.Errorf("builds and dry runs: %s\n%s", got, f.log)
	}
	if got := f.ran("run "); fmt.Sprint(got) != "[run calc Pos EqualityOperator a >= 0 ]" {
		t.Errorf("ran %v", got)
	}
	if s := status(res, "Add", "ArithmeticOperator", "a - b"); s != rejectedStatus {
		t.Errorf("the rejected site: %s", s)
	}
	f.buildFails = "# example.com/m/calc\nbroken\n"
	if _, err := f.run(func(c *Config) { c.Only = []string{keys["Pos EqualityOperator a >= 0"]} }); err == nil || !strings.Contains(err.Error(), "cannot build test binaries") {
		t.Errorf("a build that fails then: %v", err)
	}
	// What a mutant run entered goes to a directory of the cache.
	f.buildFails = ""
	if err := os.RemoveAll(filepath.Join(f.root, ".gomutator", "entered")); err != nil {
		t.Fatal(err)
	}
	f.write(".gomutator/entered", "in the way")
	if _, err := f.run(func(c *Config) { c.Only = []string{keys["Pos EqualityOperator a >= 0"]} }); err == nil || !strings.Contains(err.Error(), "entered") {
		t.Errorf("a file in the way of entered/: %v", err)
	}
}

// TestBuildFails: a build that fails where no site is is an error, with
// what the go command said; so is a file in the way of a binary.
func TestBuildFails(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.buildFails = "# example.com/m/calc\nROOT/calc/calc_test.go:5:1: undefined: x\n"
	if _, err := f.run(nil); err == nil || !strings.Contains(err.Error(), "cannot build test binaries:\n# example.com/m/calc\n"+f.root+"/calc/calc_test.go:5:1: undefined: x") {
		t.Errorf("a build that fails: %v", err)
	}
	if n := len(f.ran("build")); n != 1 {
		t.Errorf("built %d times", n)
	}
	// An error in an instrumented file, where no site is.
	f.buildFails = "# example.com/m/calc\nROOT/.gomutator/overlay/calc/calc.go:1:1: expected package\n"
	if _, err := f.run(nil); err == nil || !strings.Contains(err.Error(), "cannot build test binaries") || len(f.ran("build")) != 1 {
		t.Errorf("no site at the error: %v, built %d times", err, len(f.ran("build")))
	}
	f.buildFails = ""
	calcBin := binaryName("example.com/m/calc")
	f.write(".gomutator/bin/tmp/0/"+calcBin+"/x", "")
	if _, err := f.run(nil); err == nil || !strings.Contains(err.Error(), calcBin) {
		t.Errorf("a directory in the way: %v", err)
	}
}

// TestRebuildWhatFailed: a binary left in the build directory by an earlier
// build does not pass for one; once a site that does not compile is left
// out, only the binaries that failed are built again, without -tags when
// there are none; each binary goes to a directory of its own.
func TestRebuildWhatFailed(t *testing.T) {
	other := &fakePkg{
		src:   map[string]string{"other.go": "package other\n\nfunc Neg(x int) int { return -x }\n", "other_test.go": "package other\n\nimport \"testing\"\n\nfunc TestNeg(t *testing.T) {}\n"},
		calls: map[string][]string{"TestNeg": {"Neg"}},
	}
	f := newFake(t, map[string]*fakePkg{"calc": calc(), "other": other})
	f.compileError = "Add ArithmeticOperator a - b"
	f.write(".gomutator/bin/tmp/0/"+binaryName("example.com/m/calc"), "stale")
	res := f.mustRun(nil)
	if got := f.flagged("build "); len(got) != 2 || got[0] != "build -c -json -vet=off -overlay=ROOT/.gomutator/overlay.json -o ROOT/.gomutator/bin/tmp/0/ -gcflags=example.com/m/...=-e example.com/m/calc" ||
		got[1] != "build -c -json -vet=off -overlay=ROOT/.gomutator/overlay.json -o ROOT/.gomutator/bin/tmp/0/ -gcflags=example.com/m/...=-e example.com/m/calc example.com/m/other" {
		t.Errorf("builds:\n%s", strings.Join(got, "\n"))
	}
	n := 0
	for _, m := range res.Mutants {
		if m.Status == CompileError {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d compile errors", n)
	}
	for _, ip := range []string{"example.com/m/calc", "example.com/m/other"} {
		if _, err := os.Stat(filepath.Join(f.root, ".gomutator", "bin", hashStrings(ip), binaryName(ip))); err != nil {
			t.Error(err)
		}
	}
	// A site of the second package: its package is instrumented again.
	f = newFake(t, map[string]*fakePkg{"calc": calc(), "other": other})
	f.compileError = "Neg UnaryOperator x"
	res = f.mustRun(nil)
	if s := status(res, "Neg", "UnaryOperator", "x"); s != rejectedStatus || fmt.Sprint(f.ran("build")) != "[build example.com/m/calc example.com/m/other build example.com/m/other]" {
		t.Errorf("the rejected site: %s, %v", s, f.ran("build"))
	}
}

// TestAllErrorsUnlessGcflags: the build asks the compiler for every error
// (-gcflags=<module>/...=-e), but not when GOFLAGS has -gcflags of its own,
// which that flag would replace; another variable's -gcflags does not count.
func TestAllErrorsUnlessGcflags(t *testing.T) {
	for _, c := range []struct {
		name, value string
		all         bool
	}{
		{"GOFLAGS", "-mod=mod", true},
		{"OTHER", "-gcflags=all=-N", true},
		{"GOFLAGS", "-mod=mod -gcflags=all=-N", false}, // OTHER still set
	} {
		t.Setenv(c.name, c.value)
		f := newFake(t, map[string]*fakePkg{"calc": calc()})
		f.mustRun(nil)
		if got := f.flagged("build "); len(got) != 1 || strings.Contains(got[0], "-gcflags=example.com/m/...=-e") != c.all {
			t.Errorf("%s=%s: %v", c.name, c.value, got)
		}
	}
	// GOFLAGS of go's configuration file (GOENV), not of the environment.
	t.Setenv("GOFLAGS", "")
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.env = map[string]string{"GOFLAGS": "-mod=mod -gcflags=all=-N"}
	f.mustRun(nil)
	if got := f.flagged("build "); len(got) != 1 || strings.Contains(got[0], "-gcflags=example.com/m/...=-e") {
		t.Errorf("GOFLAGS of the configuration file: %v", got)
	}
}

// TestSerialOnRuns: with --serial-on, the runs of tests that call into the
// packages given do not overlap; those of tests that do not, do.
func TestSerialOnRuns(t *testing.T) {
	util := &fakePkg{
		src:   map[string]string{"util.go": "package util\n\nfunc Twice(x int) int { return x * 2 }\n", "util_test.go": "package util\n\nimport \"testing\"\n\nfunc TestTwice(t *testing.T) {}\n"},
		calls: map[string][]string{"TestTwice": {"Twice"}},
	}
	p := calc()
	p.links = []string{"util"}
	p.calls["TestAdd"] = []string{"Add", "Twice"}
	p.calls["TestPos"] = []string{"Pos", "Twice"}
	f := newFake(t, map[string]*fakePkg{"calc": p, "other": calc(), "util": util})
	f.runTime = 20 * time.Millisecond
	f.mustRun(func(c *Config) { c.SerialOn, c.Jobs = []string{"./util"}, 4 })
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.most["calc"] != 1 || f.most["other"] < 2 {
		t.Errorf("runs at once: calc %d (calls util), other %d", f.most["calc"], f.most["other"])
	}
}

// TestEngineDefaults: the workers default to GOMAXPROCS; the runtime's
// variables a test under gomutator inherited are not passed on.
func TestEngineDefaults(t *testing.T) {
	if e := newEngine(Config{}); e.cfg.Jobs != runtime.GOMAXPROCS(0) || fmt.Sprint(e.cfg.Patterns) != "[./...]" {
		t.Errorf("jobs %d, patterns %v", e.cfg.Jobs, e.cfg.Patterns)
	}
	if e := newEngine(Config{Jobs: 1}); e.cfg.Jobs != 1 {
		t.Errorf("jobs %d", e.cfg.Jobs)
	}
	t.Setenv("GOMUTATOR_ACTIVE", "p/p.go#1")
	t.Setenv("KEPT", "1")
	e := newEngine(Config{})
	if !slices.Contains(e.env, "KEPT=1") || slices.ContainsFunc(e.env, func(kv string) bool { return strings.HasPrefix(kv, "GOMUTATOR_") }) {
		t.Errorf("env %v", e.env)
	}
}

// TestWarmRunShortcut: with nothing changed, the verdicts come from the
// snapshot without instrumenting or a dry run; a file touched but the same
// is not hashed again, and its new time is kept; a file changed with its
// time put back is seen by its size.
func TestWarmRunShortcut(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.fails = killAdd
	cold := f.mustRun(nil)
	if cold.Only || cold.Shard != "" {
		t.Errorf("only %v, shard %q", cold.Only, cold.Shard)
	}
	src := filepath.Join(f.root, "calc", "calc.go")
	later := time.Now().Add(time.Hour).Truncate(time.Second)
	if err := os.Chtimes(src, later, later); err != nil {
		t.Fatal(err)
	}
	warm := f.mustRun(nil)
	if warm.Ran != 0 || warm.Timing.Instrument != 0 || warm.Timing.DryRun != 0 {
		t.Errorf("nothing changed: ran %d, timing %+v", warm.Ran, warm.Timing)
	}
	snap := loadSnapshot(filepath.Join(f.root, ".gomutator", "snapshot.json"))
	if fh := snap.Hashes["calc/calc.go"]; fh.ModTime != later.UnixNano() {
		t.Errorf("the touched file's time: %d, want %d", fh.ModTime, later.UnixNano())
	}
	// The same time, another size: changed.
	f.write("calc/calc.go", strings.Replace(calc().src["calc.go"], "a > 0", "a > 10", 1))
	if err := os.Chtimes(src, later, later); err != nil {
		t.Fatal(err)
	}
	if edited := f.mustRun(nil); edited.Ran == 0 {
		t.Error("an edit with the time put back was not seen")
	}
}

// TestEnvironmentInTheKey: GOFLAGS, cgo's flags, a variable the runtime
// reads itself and a go.work change what the tests build or do: nothing is
// reused after any changes.
func TestEnvironmentInTheKey(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	cold := f.mustRun(nil)
	for _, kv := range [][2]string{{"GOFLAGS", "-mod=mod"}, {"CGO_CFLAGS", "-DPICK=1"}, {"GOGC", "50"}} {
		t.Setenv(kv[0], kv[1])
		if res := f.mustRun(nil); res.Reused != 0 || res.Ran != cold.Ran {
			t.Errorf("%s changed: reused %d, ran %d", kv[0], res.Reused, res.Ran)
		}
	}
	// What the runtime and the time package read themselves (TZ unset is the
	// system's zone, TZ empty is UTC), and the GOROOT runtime.GOROOT gives
	// (the environment's, or the go command's, built into the binary).
	t.Setenv("TZ", "")
	if err := os.Unsetenv("TZ"); err != nil {
		t.Fatal(err)
	}
	f.mustRun(nil)
	for _, change := range []struct {
		name string
		do   func()
	}{
		{"TZ empty", func() { t.Setenv("TZ", "") }},
		{"TZ", func() { t.Setenv("TZ", "Asia/Tokyo") }},
		{"ZONEINFO", func() { t.Setenv("ZONEINFO", "/zoneinfo.zip") }},
		{"go env GOROOT", func() { f.env = map[string]string{"GOROOT": "/goroot2"} }},
	} {
		change.do()
		if res := f.mustRun(nil); res.Reused != 0 || res.Ran != cold.Ran {
			t.Errorf("%s changed: reused %d, ran %d", change.name, res.Reused, res.Ran)
		}
	}
	f.write("go.work", "go 1.27\n\nuse .\n")
	if res := f.mustRun(nil); res.Reused != 0 || res.Ran != cold.Ran {
		t.Errorf("a go.work: reused %d, ran %d", res.Reused, res.Ran)
	}
	// The go.work go uses (go env GOWORK), wherever it is; not one it does
	// not use (GOWORK=off).
	other := filepath.Join(t.TempDir(), "go.work")
	if err := os.WriteFile(other, []byte("go 1.27\n\nuse "+f.root+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.env["GOWORK"] = other
	f.mustRun(nil)
	if err := os.WriteFile(other, []byte("go 1.27\n\ngodebug panicnil=1\n\nuse "+f.root+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := f.mustRun(nil); res.Reused != 0 || res.Ran != cold.Ran {
		t.Errorf("the go.work go uses changed: reused %d, ran %d", res.Reused, res.Ran)
	}
	f.env["GOWORK"] = "off"
	f.mustRun(nil)
	f.write("go.work", "go 1.27\n\ngodebug panicnil=1\n\nuse .\n")
	if res := f.mustRun(nil); res.Ran != 0 || res.Reused != cold.Ran {
		t.Errorf("a go.work go does not use changed: reused %d, ran %d", res.Reused, res.Ran)
	}
}

// TestPatternsKeepTheRest: a run of some packages keeps the others'
// verdicts in the cache for a later run of all; an edit of what only the
// initialization runs collects the coverage of all the binary's tests again.
func TestPatternsKeepTheRest(t *testing.T) {
	other := &fakePkg{
		src:   map[string]string{"other.go": "package other\n\nfunc Neg(x int) int { return -x }\n\nfunc Setup() int { return 1 }\n", "other_test.go": "package other\n\nimport \"testing\"\n\nfunc TestNeg(t *testing.T) {}\n"},
		calls: map[string][]string{"TestNeg": {"Neg"}},
		init:  []string{"Setup"},
	}
	f := newFake(t, map[string]*fakePkg{"calc": calc(), "other": other})
	cold := f.mustRun(nil)
	f.mustRun(func(c *Config) { c.Patterns = []string{"./calc"} })
	if res := f.mustRun(nil); res.Ran != 0 || res.Reused != cold.Ran {
		t.Errorf("after a run of calc only: ran %d, reused %d of %d", res.Ran, res.Reused, cold.Ran)
	}
	// What only the package initialization runs: the binary changed, all
	// its tests run again.
	f.write("other/other.go", strings.Replace(other.src["other.go"], "return 1", "return 2", 1))
	f.mustRun(nil)
	if got := fmt.Sprint(f.ran("dry")); got != "[dry other]" {
		t.Errorf("dry runs after an edit of the initialization: %s", got)
	}
	// A new declaration: the tests that ran the package's code run again.
	other.src["other.go"] = strings.Replace(other.src["other.go"], "return 1", "return 2", 1) + "\nvar Unused = 1\n"
	f.write("other/other.go", other.src["other.go"])
	f.mustRun(nil)
	if got := fmt.Sprint(f.ran("dry")); got != "[dry other]" {
		t.Errorf("dry runs after a new declaration: %s", got)
	}
}

// TestOverlayReplaces: the overlay replaces each file instrumented and adds the
// runtime and, for a package of tests without a TestMain, the generated one,
// under the cache's overlay directory; a package only linked gets none; a
// file written again with the same content keeps its time.
func TestOverlayReplaces(t *testing.T) {
	base := &fakePkg{
		src:   map[string]string{"base.go": "package base\n\nfunc One() int { return 1 }\n", "base_test.go": "package base\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) {}\n"},
		calls: map[string][]string{"TestOne": {"One"}},
	}
	p := calc()
	p.links = []string{"base"}
	tm := &fakePkg{
		src: map[string]string{
			"tm.go":      "package tm\n\nfunc Neg(x int) int { return -x }\n",
			"tm_test.go": "package tm\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) { os.Exit(m.Run()) }\n\nfunc TestNeg(t *testing.T) {}\n",
		},
		calls: map[string][]string{"TestNeg": {"Neg"}},
	}
	f := newFake(t, map[string]*fakePkg{"base": base, "calc": p, "tm": tm})
	f.mustRun(func(c *Config) { c.Patterns = []string{"./calc", "./tm"} })
	b, err := os.ReadFile(filepath.Join(f.root, ".gomutator", "overlay.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(b), "{\n \"Replace\": {\n") {
		t.Errorf("not indented:\n%s", b)
	}
	var overlay struct{ Replace map[string]string }
	if err := json.Unmarshal(b, &overlay); err != nil {
		t.Fatal(err)
	}
	var got []string
	for k, v := range overlay.Replace {
		k, _ = filepath.Rel(f.root, k)
		v, _ = filepath.Rel(f.root, v)
		got = append(got, filepath.ToSlash(k)+" "+filepath.ToSlash(v))
	}
	slices.Sort(got)
	want := []string{
		// Each instrumented package has the file of its files' variables,
		// which the overlay adds as its first.
		"base/0!gomutator.go .gomutator/overlay/base/0!gomutator.go",
		"base/base.go .gomutator/overlay/base/base.go",
		"calc/0!gomutator.go .gomutator/overlay/calc/0!gomutator.go",
		// The host of each tested package is the same files, and the file
		// of its external test package that imports it is the package's
		// own.
		"calc/_gomutatorhost/host.go .gomutator/overlay/.host/host.go",
		"calc/_gomutatorhost/kids_nowaitid.go .gomutator/overlay/.host/kids_nowaitid.go",
		"calc/_gomutatorhost/kids_other.go .gomutator/overlay/.host/kids_other.go",
		"calc/_gomutatorhost/kids_unix.go .gomutator/overlay/.host/kids_unix.go",
		"calc/_gomutatorhost/kids_waitid.go .gomutator/overlay/.host/kids_waitid.go",
		"calc/calc.go .gomutator/overlay/calc/calc.go",
		"calc/calc_test.go .gomutator/overlay/calc/calc_test.go",
		"calc/zz_gomutator_host_test.go .gomutator/overlay/calc/zz_gomutator_host_test.go",
		"calc/zz_gomutator_main_test.go .gomutator/overlay/calc/zz_gomutator_main_test.go",
		"gomutatorrt/rt.go .gomutator/overlay/gomutatorrt/rt.go",
		"tm/0!gomutator.go .gomutator/overlay/tm/0!gomutator.go",
		"tm/_gomutatorhost/host.go .gomutator/overlay/.host/host.go",
		"tm/_gomutatorhost/kids_nowaitid.go .gomutator/overlay/.host/kids_nowaitid.go",
		"tm/_gomutatorhost/kids_other.go .gomutator/overlay/.host/kids_other.go",
		"tm/_gomutatorhost/kids_unix.go .gomutator/overlay/.host/kids_unix.go",
		"tm/_gomutatorhost/kids_waitid.go .gomutator/overlay/.host/kids_waitid.go",
		"tm/tm.go .gomutator/overlay/tm/tm.go",
		"tm/tm_test.go .gomutator/overlay/tm/tm_test.go",
		"tm/zz_gomutator_host_test.go .gomutator/overlay/tm/zz_gomutator_host_test.go",
	}
	if !slices.Equal(got, want) {
		t.Errorf("overlay\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, v := range overlay.Replace {
		if _, err := os.Stat(v); err != nil {
			t.Error(err)
		}
	}
	if rt, err := os.ReadFile(filepath.Join(f.root, ".gomutator", "overlay", "gomutatorrt", "rt.go")); err != nil || string(rt) != rtsrc.SourceFor(filepath.Join(f.root, ".gomutator", "noenv")) {
		t.Errorf("the runtime: %v", err)
	}
	for name, text := range rtsrc.HostFiles("example.com/m/gomutatorrt") {
		if host, err := os.ReadFile(filepath.Join(f.root, ".gomutator", "overlay", ".host", name)); err != nil || string(host) != text {
			t.Errorf("the host's %s: %v", name, err)
		}
	}
	// An edit of a test file: the overlay is written again, the same.
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(filepath.Join(f.root, ".gomutator", "overlay.json"), old, old); err != nil {
		t.Fatal(err)
	}
	f.write("calc/calc_test.go", calc().src["calc_test.go"]+"\nfunc TestMore(t *testing.T) {}\n")
	f.mustRun(func(c *Config) { c.Patterns = []string{"./calc", "./tm"} })
	if st, err := os.Stat(filepath.Join(f.root, ".gomutator", "overlay.json")); err != nil || !st.ModTime().Equal(old) {
		t.Errorf("the same overlay written again: %v", err)
	}
	// An edit of a file instrumented: its replacement is written again.
	f.write("calc/calc.go", calc().src["calc.go"]+"\n// edited\n")
	f.mustRun(func(c *Config) { c.Patterns = []string{"./calc", "./tm"} })
	if b, err := os.ReadFile(filepath.Join(f.root, ".gomutator", "overlay", "calc", "calc.go")); err != nil || !strings.Contains(string(b), "// edited") {
		t.Errorf("the edited file's replacement: %v\n%s", err, b)
	}
}

// TestInstrumentOnlyWhatChanged: the packages whose inputs are the same
// keep their instrumentation, while its overlay files are there; a site
// that did not compile stays out of them. With nothing to instrument (a
// test file changed), nothing is.
func TestInstrumentOnlyWhatChanged(t *testing.T) {
	other := &fakePkg{
		src:   map[string]string{"other.go": "package other\n\nfunc Neg(x int) int { return -x }\n", "other_test.go": "package other\n\nimport \"testing\"\n\nfunc TestNeg(t *testing.T) {}\n"},
		calls: map[string][]string{"TestNeg": {"Neg"}},
	}
	f := newFake(t, map[string]*fakePkg{"calc": calc(), "other": other})
	f.compileError = "Add ArithmeticOperator a - b"
	f.mustRun(nil)
	if !strings.Contains(f.log.String(), "gomutator: instrumenting 2 of 2 packages\n") {
		t.Errorf("cold:\n%s", f.log)
	}
	f.write("other/other.go", "package other\n\nfunc Neg(x int) int { return 0 - x }\n")
	f.mustRun(nil)
	if !strings.Contains(f.log.String(), "gomutator: instrumenting 1 of 2 packages\n") {
		t.Errorf("one package changed:\n%s", f.log)
	}
	f.write("calc/calc_test.go", calc().src["calc_test.go"]+"\nfunc TestMore(t *testing.T) {}\n")
	f.mustRun(nil)
	if strings.Contains(f.log.String(), "instrumenting") {
		t.Errorf("a test file changed:\n%s", f.log)
	}
	// Its overlay file gone, calc is instrumented again, without the site.
	if err := os.Remove(filepath.Join(f.root, ".gomutator", "overlay", "calc", "calc.go")); err != nil {
		t.Fatal(err)
	}
	f.write("other/other.go", "package other\n\nfunc Neg(x int) int { return -x }\n")
	res := f.mustRun(nil)
	if !strings.Contains(f.log.String(), "gomutator: instrumenting 2 of 2 packages\n") || fmt.Sprint(f.ran("build")) != "[build example.com/m/other]" {
		t.Errorf("calc's overlay gone: builds %v\n%s", f.ran("build"), f.log)
	}
	if s := status(res, "Add", "ArithmeticOperator", "a - b"); s != rejectedStatus {
		t.Errorf("the site that did not compile: %s", s)
	}
}

// TestTestdataInTheHash: the files of testdata count in the tests' hashes
// in a fixed order: a run with nothing changed reuses everything.
func TestTestdataInTheHash(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	for _, n := range []string{"a", "b", "c", "d", "e", "f"} {
		f.write("calc/testdata/"+n+".txt", n)
	}
	f.mustRun(nil)
	f.write("calc/calc_test.go", calc().src["calc_test.go"]+"\n// a comment\n")
	f.mustRun(nil)
	if len(f.ran("dry")) != 0 {
		t.Errorf("dry runs %v", f.ran("dry"))
	}
}

// TestTimeLimits: a run's time limit is twice its tests' dry-run time plus
// 5 s, and so is the check without the mutant of a test that failed; the
// tests that killed other mutants of the function run together first.
func TestTimeLimits(t *testing.T) {
	p := calc()
	p.durations = map[string]float64{"TestAdd": 10, "TestPos": 20}
	p.calls["TestPos"] = []string{"Pos", "Add"}
	f := newFake(t, map[string]*fakePkg{"calc": p})
	// The first two of Add's mutants are killed, one by each test.
	var killed []string
	f.fails = func(m instrument.Mutant, run []string) []string {
		id := m.Func + " " + m.Replacement
		if m.Func == "Add" && len(killed) < 2 && !slices.Contains(killed, id) {
			killed = append(killed, id)
		}
		switch i := slices.Index(killed, id); i {
		case 0:
			return []string{"TestPos"}
		case 1:
			return []string{"TestAdd"}
		}
		return nil
	}
	f.mustRun(func(c *Config) { c.Jobs = 1 })
	got := f.flagged("timeout calc ")
	for _, want := range []string{"timeout calc -test.run=^(TestAdd)$ 25s", "timeout calc -test.run=^(TestPos)$ 45s", "timeout calc  1m5s"} {
		if !slices.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, strings.Join(got, "\n"))
		}
	}
	for _, r := range got {
		if strings.HasSuffix(r, " 1h1m0s") {
			continue // dry run
		}
		if !strings.HasSuffix(r, " 25s") && !strings.HasSuffix(r, " 45s") && !strings.HasSuffix(r, " 1m5s") {
			t.Errorf("time limit %s", r)
		}
	}
}

// TestSelectionOfTwoBroken: two tests selected, the first leaving behind
// what the second trips on: all the binary's tests decide.
func TestSelectionOfTwoBroken(t *testing.T) {
	p := &fakePkg{
		src: map[string]string{
			"x.go":      "package x\n\nfunc X(a int) int { return a + 1 }\n",
			"x_test.go": "package x\n\nimport \"testing\"\n\nfunc TestFirst(t *testing.T) {}\n\nfunc TestBetween(t *testing.T) {}\n\nfunc TestUse(t *testing.T) {}\n",
		},
		calls: map[string][]string{"TestFirst": {"X"}, "TestUse": {"X"}},
	}
	f := newFake(t, map[string]*fakePkg{"x": p})
	f.breaks = map[string][2]string{"TestUse": {"TestFirst", "TestBetween"}}
	res := f.mustRun(nil)
	for _, m := range res.Mutants {
		if m.Status != Survived {
			t.Errorf("%s %s: %s", m.Func, m.Replacement, m.Status)
		}
	}
}

// TestChildInputs: what a process the tests started (an instrumented
// command) reads is not in its parent's test log, so a binary whose dry run
// saw one collects its coverage again at every run: a mutant only the
// process reaches, once a file it reads changes, as without the cache.
func TestChildInputs(t *testing.T) {
	p := calc()
	p.src["calc.go"] += "\nfunc Hidden(a int) int { return a * 2 }\n"
	f := newFake(t, map[string]*fakePkg{"calc": p})
	f.write("calc/mode.txt", "a")
	f.child = func(e *engine) string {
		out := "T TestPos\nF 0 calc/calc.go\n"
		if b, err := os.ReadFile(filepath.Join(f.root, "calc", "mode.txt")); err != nil || string(b) != "b" {
			return out
		}
		for _, m := range e.fileByRel["calc/calc.go"].Mutants {
			if m.Func == "Hidden" {
				out += fmt.Sprintf("H 0 %d 1\nI 0 %d 1\n", m.Local, m.Local)
			}
		}
		return out
	}
	f.fails = func(m instrument.Mutant, run []string) []string {
		if m.Func == "Hidden" && slices.Contains(run, "TestPos") {
			return []string{"TestPos"}
		}
		return nil
	}
	hidden := func(res *Result) []string {
		var out []string
		for _, m := range res.Mutants {
			if m.Func == "Hidden" {
				out = append(out, m.Status)
			}
		}
		return out
	}
	if got := hidden(f.mustRun(nil)); len(got) == 0 || slices.ContainsFunc(got, func(s string) bool { return s != NoCoverage }) {
		t.Fatalf("not reached: %v", got)
	}
	f.write("calc/mode.txt", "b")
	if got := hidden(f.mustRun(nil)); slices.ContainsFunc(got, func(s string) bool { return s != Killed }) {
		t.Errorf("reached by the process once the file it reads changed: %v", got)
	}
	// Nothing changed in the module: still a dry run, not the shortcut.
	dry := "test calc -test.count=1 -test.paniconexit0 -test.parallel=1 "
	before := len(f.flagged(dry))
	f.mustRun(nil)
	if n := len(f.flagged(dry)); n != before+1 {
		t.Errorf("dry runs of an unchanged module: %d, want 1", n-before)
	}
}

// TestChildRecords: what a process the tests started records counts for the
// tests that were running when it started; records out of range are left
// out, and so are those an earlier run left behind.
func TestChildRecords(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.write(".gomutator/dry/"+dryName(fakeModPath+"/calc")+".txt.child.9", "T TestAdd\nF 0 calc/calc.go\nH 0 0 100\n")
	f.child = func(e *engine) string {
		local, probe := -1, -1
		fs := e.fileByRel["calc/calc.go"]
		for _, m := range fs.Mutants {
			if m.Func == "Add" && m.Mutator == "ArithmeticOperator" {
				local = m.Local
			}
		}
		for _, sc := range fs.Scopes {
			if sc.Name == "Add" {
				probe = sc.Probe
			}
		}
		return fmt.Sprintf("T TestPos\nF 0 calc/calc.go\nH 0 %d 1\nI 0 %d 1\nS 0 %d 1\nH 1 0 9\nH -1 0 9\nI 0 -1 1\nI 0 9999 1\nS 0 -1 1\nS 0 9999 1\nH 0 0\n", local, local, probe)
	}
	res := f.mustRun(nil)
	for _, m := range res.Mutants {
		reachedByPos := slices.Contains(m.CoveredBy, fakeModPath+"/calc#TestPos")
		reachedByAdd := slices.Contains(m.CoveredBy, fakeModPath+"/calc#TestAdd")
		if want := m.Func == "Pos" || m.Func == "Add" && m.Mutator == "ArithmeticOperator"; reachedByPos != want {
			t.Errorf("%s %s: covered by %v", m.Func, m.Replacement, m.CoveredBy)
		}
		if reachedByAdd != (m.Func == "Add") {
			t.Errorf("%s %s: covered by %v", m.Func, m.Replacement, m.CoveredBy)
		}
	}
	// TestPos ran Add (in the process it started): an edit of Add collects
	// its coverage again too.
	f.child = nil
	f.write("calc/calc.go", strings.Replace(calc().src["calc.go"], "a + b", "b + a", 1))
	f.mustRun(nil)
	if got := f.flagged("test calc -test.count=1 -test.paniconexit0 -test.parallel=1 "); len(got) != 2 || strings.Contains(strings.Join(got, " "), "-test.run=") {
		t.Errorf("dry runs (both of all the tests): %v", got)
	}
}
