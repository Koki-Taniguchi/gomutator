package engine

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// When the declarations a variant changes are no longer the same, the
// package gets a fresh overlay. Retry even the sites previously rejected.
func TestRetrySitesAfterVariantChange(t *testing.T) {
	for _, remove := range []bool{false, true} {
		p := calc()
		p.variants = true
		p.src["calc.go"] += `
type Inner struct{}
func (Inner) V() int { return 1 }
type T struct{ Inner }
func G() any { return T{}.V() + 1 }
`
		p.src["calc_test.go"] = "package calc_test\nimport \"testing\"\nfunc TestAdd(t *testing.T) {}\n"
		delete(p.calls, "TestPos")
		p.src["shadow_test.go"] = "package calc\nfunc (T) V() float64 { return 1 }\n"
		f := newFake(t, map[string]*fakePkg{"calc": p})
		f.compileError = "Add ArithmeticOperator a - b"
		cold := f.mustRun(nil)
		if status(cold, "Add", "ArithmeticOperator", "a - b") != rejectedStatus || status(cold, "G", "ArithmeticOperator", "T{}.V() - 1") != "" {
			t.Fatal("expected a rejected Add site and an excluded G")
		}
		// Editing the method body alone leaves the same declarations
		// shadowed. The cached rejection must still apply.
		f.compileError = ""
		f.write("calc/shadow_test.go", "package calc\nfunc (T) V() float64 { return 2 }\n")
		if got := status(f.mustRun(nil), "Add", "ArithmeticOperator", "a - b"); got != rejectedStatus {
			t.Fatalf("body-only edit lost the diagnostic: %q", got)
		}
		if remove {
			delete(p.src, "shadow_test.go")
			if err := os.Remove(filepath.Join(f.root, "calc", "shadow_test.go")); err != nil {
				t.Fatal(err)
			}
		} else {
			f.write("calc/shadow_test.go", "package calc\nfunc (T) Other() float64 { return 1 }\n")
		}
		f.fails = killAdd
		warm := f.mustRun(nil)
		if status(warm, "Add", "ArithmeticOperator", "a - b") != Killed+"/" || len(f.e.next.CompileErrors) != 0 {
			t.Errorf("remove=%v: Add was not retried, diagnostics %v", remove, f.e.next.CompileErrors)
		}
		find(t, warm, "G", "ArithmeticOperator", "T{}.V() - 1")
		sameVerdicts(t, warm, f.mustRun(func(c *Config) { c.NoCache = true }))
	}
}

// TestTestVariantDiffers covers Review 24 #2: when an internal test file
// changes how declarations of the package's non-test files type-check (a
// method shadowing a promoted method or field, a variable whose inferred type
// changes, or a type declaration whose definition changes), those differing
// declarations are excluded with a warning rather than producing a stale
// CompileError, and removing/restoring the shadowing updates warm caches
// identically to --no-cache.
func TestTestVariantDiffers(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"p/p.go": `package p

type Inner struct{ Field int }

func (Inner) V() int { return 1 }

type T struct{ Inner }

func F(x int) bool { return x == 0 }

func G() any { return T{}.V() + 1 }

func UseField() any { return T{}.Field }
`,
		"p/p_test.go": `package p

import "testing"

func TestF(t *testing.T) {
	if F(1) {
		t.Fatal("changed")
	}
	_ = G()
	_ = UseField()
}
`,
		"p/v_test.go": "package p\n\nfunc (T) V() float64 { return 1 }\n",
	})
	cacheDir := filepath.Join(t.TempDir(), "cache")
	hasMutant := func(r *Result, fn, mutator string) bool {
		return slices.ContainsFunc(r.Mutants, func(m *MutantResult) bool {
			return m.Func == fn && m.Mutator == mutator && !m.CompileError
		})
	}
	hasCompileErr := func(r *Result, fn string) bool {
		return slices.ContainsFunc(r.Mutants, func(m *MutantResult) bool {
			return m.Func == fn && m.CompileError
		})
	}
	var accepted string
	checkStage := func(step, testSrc string, wantGArith, wantDiffWarn bool) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "p/v_test.go"), []byte(testSrc), 0o644); err != nil {
			t.Fatal(err)
		}
		b := run(t, dir, func(c *Config) { c.NoCache, c.CacheDir = true, t.TempDir() })
		c := run(t, dir, func(c *Config) { c.CacheDir = cacheDir })
		for _, pair := range []struct {
			name string
			res  *Result
		}{{"B", b}, {"C", c}} {
			if m := find(t, pair.res, "F", "EqualityOperator", "x != 0"); m.Status != Killed {
				t.Errorf("%s/%s: F status=%s, want Killed", step, pair.name, m.Status)
			}
			if hasCompileErr(pair.res, "G") {
				t.Errorf("%s/%s: unexpected CompileError on G", step, pair.name)
			}
			if got := hasMutant(pair.res, "G", "ArithmeticOperator"); got != wantGArith {
				t.Errorf("%s/%s: G ArithmeticOperator present=%v, want %v (warnings=%q)", step, pair.name, got, wantGArith, pair.res.Warnings)
			}
			gotWarn := slices.ContainsFunc(pair.res.Warnings, func(w string) bool {
				return strings.Contains(w, "whose code means another thing where the package is built with its test files")
			})
			if gotWarn != wantDiffWarn {
				t.Errorf("%s/%s: diff warning=%v, want %v (warnings=%q)", step, pair.name, gotWarn, wantDiffWarn, pair.res.Warnings)
			}
			if len(pair.res.Acceptance.Stale) != 0 {
				t.Errorf("%s/%s: a declaration skipped in a test variant was marked stale: %v", step, pair.name, pair.res.Acceptance.Stale)
			}
		}
		if wantGArith && accepted == "" {
			for _, m := range c.Mutants {
				if m.Func == "G" && m.Mutator == "ArithmeticOperator" {
					accepted = m.Key
					writeModule(t, dir, map[string]string{AcceptedFile: `{"` + accepted + `":"same"}`})
					break
				}
			}
		}
	}

	checkStage("float_shadow", "package p\n\nfunc (T) V() float64 { return 1 }\n", false, true)
	checkStage("int_shadow", "package p\n\nfunc (T) V() int { return 1 }\n", false, true)
	checkStage("shadow_removed", "package p\n\nfunc (T) Other() int { return 1 }\n", true, false)
	checkStage("field_shadowed", "package p\n\nfunc (T) Field() int { return 1 }\n", true, true)
	checkStage("float_restored", "package p\n\nfunc (T) V() float64 { return 1 }\n", false, true)
	if r := run(t, dir, func(c *Config) { c.CacheDir = cacheDir }); accepted == "" || r.Processes != 0 || len(r.Acceptance.Stale) != 0 {
		t.Errorf("cached test variant: accepted %q, %d processes, stale %v", accepted, r.Processes, r.Acceptance.Stale)
	}
}

// TestCrossPackageTestVariantDiffers covers Review 25 #1: when package p's
// internal test file shadows a method used by another package q, and p_test
// imports q (compiled as q [p.test]), q's differing declaration G is excluded
// with a warning rather than producing a stale CompileError, and removing or
// restoring p's internal test file keeps warm caches in sync with --no-cache.
func TestCrossPackageTestVariantDiffers(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"p/p.go": `package p

type Inner struct{}

func (Inner) V() int { return 1 }

type T struct{ Inner }

func Same() int { return 1 }
`,
		"p/v_test.go": "package p\n\nfunc (T) V() float64 { return 1 }\n",
		"q/f.go": `package q

import "example.com/m/p"

func F(x int) bool { return x == 0 }

func H() int { return p.Same() + 1 }

func G() any { return p.T{}.V() + 1 }
`,
		"p/x_test.go": `package p_test

import (
	"testing"

	"example.com/m/q"
)

func TestValue(t *testing.T) {
	if q.F(1) {
		t.Fatal("F")
	}
	_ = q.H()
	_ = q.G()
}
`,
	})
	cacheDir := filepath.Join(t.TempDir(), "cache")
	hasMutant := func(r *Result, fn, mutator string) bool {
		return slices.ContainsFunc(r.Mutants, func(m *MutantResult) bool {
			return m.Func == fn && m.Mutator == mutator && !m.CompileError
		})
	}
	hasCompileErr := func(r *Result, fn string) bool {
		return slices.ContainsFunc(r.Mutants, func(m *MutantResult) bool {
			return m.Func == fn && m.CompileError
		})
	}
	checkStage := func(step, testSrc string, wantGArith, wantDiffWarn bool) {
		t.Helper()
		vpath := filepath.Join(dir, "p/v_test.go")
		if testSrc == "" {
			if err := os.Remove(vpath); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(vpath, []byte(testSrc), 0o644); err != nil {
			t.Fatal(err)
		}
		b := run(t, dir, func(c *Config) { c.NoCache, c.CacheDir = true, t.TempDir(); c.Patterns = []string{"./p", "./q"} })
		c := run(t, dir, func(c *Config) { c.CacheDir = cacheDir; c.Patterns = []string{"./p", "./q"} })
		for _, pair := range []struct {
			name string
			res  *Result
		}{{"B", b}, {"C", c}} {
			if m := find(t, pair.res, "F", "EqualityOperator", "x != 0"); m.Status != Killed {
				t.Errorf("%s/%s: F status=%s, want Killed", step, pair.name, m.Status)
			}
			// Unchanged H referencing p.Same() must keep its arithmetic mutant.
			if !hasMutant(pair.res, "H", "ArithmeticOperator") {
				t.Errorf("%s/%s: H ArithmeticOperator missing (warnings=%q)", step, pair.name, pair.res.Warnings)
			}
			if hasCompileErr(pair.res, "G") {
				t.Errorf("%s/%s: unexpected CompileError on G", step, pair.name)
			}
			if got := hasMutant(pair.res, "G", "ArithmeticOperator"); got != wantGArith {
				t.Errorf("%s/%s: G ArithmeticOperator present=%v, want %v (warnings=%q)", step, pair.name, got, wantGArith, pair.res.Warnings)
			}
			gotWarn := slices.ContainsFunc(pair.res.Warnings, func(w string) bool {
				return strings.Contains(w, "not mutated") && strings.Contains(w, "G (")
			})
			if gotWarn != wantDiffWarn {
				t.Errorf("%s/%s: diff warning=%v, want %v (warnings=%q)", step, pair.name, gotWarn, wantDiffWarn, pair.res.Warnings)
			}
		}
		if len(b.Mutants) != len(c.Mutants) {
			t.Errorf("%s: B mutants=%d != C mutants=%d", step, len(b.Mutants), len(c.Mutants))
		} else {
			for i := range b.Mutants {
				if b.Mutants[i].Key != c.Mutants[i].Key || b.Mutants[i].Status != c.Mutants[i].Status {
					t.Errorf("%s: mutant[%d] B=(%s,%s) != C=(%s,%s)", step, i, b.Mutants[i].Key, b.Mutants[i].Status, c.Mutants[i].Key, c.Mutants[i].Status)
				}
			}
		}
	}

	checkStage("float", "package p\n\nfunc (T) V() float64 { return 1 }\n", false, true)
	checkStage("int", "package p\n\nfunc (T) V() int { return 1 }\n", false, true)
	checkStage("removed", "", true, false)
	checkStage("restored", "package p\n\nfunc (T) V() float64 { return 1 }\n", false, true)
}

// TestGeneratedNamesAvoidTestBlock covers Review 24 #13: identifiers like
// _gmrt declared in an internal test file (or ignored file of the same
// package) must not collide with gomutator's generated import aliases.
func TestGeneratedNamesAvoidTestBlock(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"p/p.go":      "package p\n\nfunc F(x int) bool { return x == 0 }\n",
		"p/p_test.go": "package p\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { if F(1) || _gmrt != 3 { t.Fatal(\"bad\") } }\n",
		"p/n_test.go": "package p\n\nvar _gmrt = 3\n",
		"p/other.go":  "//go:build other\n\npackage p\n\nvar _gm1xrt = 4\n",
	})
	res := run(t, dir, nil)
	if m := find(t, res, "F", "EqualityOperator", "x != 0"); m.Status != Killed {
		t.Errorf("status=%s, want Killed", m.Status)
	}
}

// TestIgnoredFileUniverseNames covers the second half of Review 24 #3: a
// universe name like `max` declared in an IgnoredGoFile (e.g. a tag-gated test
// file) prevents generating `min -> max` so a child build with that tag does
// not call the user's `max` during the dry run.
func TestIgnoredFileUniverseNames(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"p/p.go": "package p\n\nfunc Choice(a, b int) int { return min(a, b) }\n\nfunc F(x int) bool { return x == 0 }\n",
		"p/alt_test.go": `//go:build alternate

package p

func max(a, b int) int { panic("user max called") }
`,
		"p/p_test.go": `package p

import (
	"os/exec"
	"testing"
)

func TestF(t *testing.T) {
	if Choice(2, 1) != 1 || F(1) {
		t.Fatal("bad")
	}
	cmd := exec.Command("go", "test", "-vet=off", "-tags=alternate", "-run=^TestChild$", ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child failed: %v\n%s", err, out)
	}
}

func TestChild(t *testing.T) {
	if Choice(2, 1) != 1 {
		t.Fatal("bad")
	}
}
`,
	})
	res := run(t, dir, nil)
	if m := find(t, res, "F", "EqualityOperator", "x != 0"); m.Status != Killed {
		t.Errorf("F status=%s, want Killed", m.Status)
	}
	for _, m := range res.Mutants {
		if m.Func == "Choice" && strings.Contains(m.Replacement, "max(") {
			t.Errorf("unexpected min->max mutant in Choice despite alternate-tagged max: %+v", m)
		}
	}
}

// TestDeclsNameDirectoryAndIgnoredFile covers Review 24 #11:
//   - a directory whose name looks like a Go file ("0 notes.go") is ignored by
//     declsName and keeps warm caches at 0 processes;
//   - adding an ignored Go file ("0!z.go") that shifts declsName invalidates
//     the unchanged shortcut so ownEmbedded catches the new name.
func TestDeclsNameDirectoryAndIgnoredFile(t *testing.T) {
	endToEnd(t)
	t.Run("directory_ignored", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go":      "package p\n\nfunc F(x int) bool { return x == 0 }\n",
			"p/p_test.go": "package p\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { if F(1) { t.Fatal(\"bad\") } }\n",
		})
		cacheDir := filepath.Join(t.TempDir(), "cache")
		r1 := run(t, dir, func(c *Config) { c.CacheDir = cacheDir })
		if m := find(t, r1, "F", "EqualityOperator", "x != 0"); m.Status != Killed {
			t.Fatalf("r1 status=%s, want Killed", m.Status)
		}
		if err := os.Mkdir(filepath.Join(dir, "p/0 notes.go"), 0o755); err != nil {
			t.Fatal(err)
		}
		r2 := run(t, dir, func(c *Config) { c.CacheDir = cacheDir })
		if m := find(t, r2, "F", "EqualityOperator", "x != 0"); m.Status != Killed || r2.Processes != 0 {
			t.Errorf("r2 status=%s procs=%d, want Killed and 0 procs", m.Status, r2.Processes)
		}
	})

	t.Run("ignored_file_shifts_decls_name", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/0!!asset.txt": "ok",
			"p/p.go": `package p

import "embed"

//go:embed 0!!*
var assets embed.FS

func F(x int) bool { _ = assets; return x == 0 }
`,
			"p/p_test.go": "package p\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { if F(1) { t.Fatal(\"bad\") } }\n",
		})
		cacheDir := filepath.Join(t.TempDir(), "cache")
		r1 := run(t, dir, func(c *Config) { c.CacheDir = cacheDir })
		if m := find(t, r1, "F", "EqualityOperator", "x != 0"); m.Status != Killed {
			t.Fatalf("r1 status=%s, want Killed", m.Status)
		}
		if err := os.WriteFile(filepath.Join(dir, "p/0!z.go"), []byte("//go:build never\n\npackage p\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Run(t.Context(), Config{Dir: dir, CacheDir: cacheDir, Jobs: 1}); err == nil {
			t.Fatal("warm run succeeded after 0!z.go shifted declsName into //go:embed 0!!*, want error")
		}
	})
}

// TestTestInitHashScopedToOwnBinary verifies that adding a test-only package
// variable in p updates p's own test binary without forcing an unrelated
// importer q to re-run its dry run.
func TestTestInitHashScopedToOwnBinary(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"p/p.go":      "package p\n\nfunc F(x int) bool { return x == 0 }\n",
		"p/p_test.go": "package p\n\nimport \"testing\"\n\nfunc TestP(t *testing.T) {}\n",
		"q/q_test.go": "package q\n\nimport (\n\t\"testing\"\n\t\"example.com/m/p\"\n)\n\nfunc TestQ(t *testing.T) { if p.F(1) { t.Fatal(\"bad\") } }\n",
	})
	cacheDir := filepath.Join(t.TempDir(), "cache")
	r1 := run(t, dir, func(c *Config) { c.CacheDir = cacheDir })
	if m := find(t, r1, "F", "EqualityOperator", "x != 0"); m.Status != Killed {
		t.Fatalf("r1 status=%s, want Killed", m.Status)
	}
	if err := os.WriteFile(filepath.Join(dir, "p/extra_test.go"), []byte("package p\n\nvar testOnly = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r2 := run(t, dir, func(c *Config) { c.CacheDir = cacheDir })
	if m := find(t, r2, "F", "EqualityOperator", "x != 0"); m.Status != Killed {
		t.Errorf("r2 status=%s, want Killed", m.Status)
	}
	if r2.Processes != 1 {
		t.Errorf("r2 processes=%d, want 1 (only p's dry run, not unrelated importer q)", r2.Processes)
	}
}
