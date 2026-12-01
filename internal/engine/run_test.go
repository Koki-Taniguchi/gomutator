package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/gomutator/internal/gitdiff"
	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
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

// TestOnlyRuns: --only runs the mutants it names (by a unique key prefix)
// and reports only them in scope; a key that names none, or several, is an
// error.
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
	if got := f.ran("run "); len(got) != 1 || !strings.HasPrefix(got[0], "run calc Pos EqualityOperator a >= 0 ") {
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

// TestAcceptedRun: accepted mutants are not run and reported as ignored; a
// malformed accepted file stops the run.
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
	f.write(AcceptedFile, "{")
	if _, err := f.run(nil); err == nil || !strings.Contains(err.Error(), AcceptedFile) {
		t.Errorf("malformed accepted file: %v", err)
	}
}

// TestCompileErrorRun: a site the compiler rejects is left out, its mutants
// reported as compile errors, and the binary built again without it.
func TestCompileErrorRun(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.fails = killAdd
	f.compileError = "Add ArithmeticOperator a - b"
	res := f.mustRun(nil)
	if s := status(res, "Add", "ArithmeticOperator", "a - b"); s != CompileError+"/" {
		t.Errorf("the rejected site: %s", s)
	}
	if s := status(res, "Pos", "EqualityOperator", "a >= 0"); s != Survived+"/" {
		t.Errorf("another site: %s", s)
	}
	if got := f.ran("build"); len(got) != 2 {
		t.Errorf("builds %v", got)
	}
	// The next run knows: no failed build first.
	f.mustRun(func(c *Config) { c.NoCache = false })
	if got := f.ran("build"); len(got) > 1 {
		t.Errorf("builds after the site was left out: %v", got)
	}
}

// TestDryRunFails: a test that fails without any mutant stops the run.
func TestDryRunFails(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.dryFails = []string{"TestPos"}
	_, err := f.run(nil)
	if !errors.Is(err, ErrBaseline) || !strings.Contains(err.Error(), "failing tests: TestPos") {
		t.Errorf("error %v", err)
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
	if s := status(res, "Pos", "FnValue", "return true"); s != Timeout+"/" {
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
	if again.Ran == 0 {
		t.Error("the mutants the interruption cut short did not run again")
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
	f.changes = nil
	if _, err := f.run(cfg); err == nil || !strings.Contains(err.Error(), "not a git repository") {
		t.Errorf("a failing git diff: %v", err)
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
		{"no module path", func(f *fakeModule) { f.write("go.mod", "go 1.27\n") }, "no module path"},
		{"the runtime's directory taken", func(f *fakeModule) { f.write("gomutatorrt/x.go", "package gomutatorrt\n") }, "already exists"},
		{"a package that does not load", func(f *fakeModule) { f.listErr = "syntax error" }, "example.com/m/calc: syntax error"},
	} {
		f := newFake(t, map[string]*fakePkg{"calc": calc()})
		c.setup(f)
		if _, err := f.run(nil); err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// TestTypeErrorRun: a package that does not type-check is not mutated, and
// the run says so.
func TestTypeErrorRun(t *testing.T) {
	p := calc()
	p.src["calc.go"] = "package calc\n\nfunc Add(a, b int) int { return a + c }\n"
	f := newFake(t, map[string]*fakePkg{"calc": p})
	res := f.mustRun(nil)
	if len(res.Mutants) != 0 || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "not mutated, type checking failed") {
		t.Errorf("%d mutants, warnings %q", len(res.Mutants), res.Warnings)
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
