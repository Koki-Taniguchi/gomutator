package engine

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
)

// TestTestStatesUses: the body of a benchmark (or a test) the test files use
// counts for every test of the package; one they do not use counts for none.
func TestTestStatesUses(t *testing.T) {
	hash := func(used, unused string) string {
		e := &engine{root: "/m", next: newSnapshot()}
		d := &pkgData{list: &listPkg{Dir: "/m/p"}, testFiles: []*instrument.TestFileResult{
			{Rel: "p/a_test.go", SupportHash: "s", Tests: []instrument.TestFunc{{Name: "TestF", Hash: "t"}},
				Bodies: map[string]string{"TestF": "t"}, Uses: []string{"BenchmarkHelper"}},
			{Rel: "p/b_test.go", SupportHash: "s", Bodies: map[string]string{"BenchmarkHelper": used, "BenchmarkUnused": unused}},
		}}
		return e.testStates("m/p", d, nil, nil)[0].Hash
	}
	base := hash("h1", "u1")
	if hash("h2", "u1") == base || hash("h1", "u2") != base {
		t.Errorf("used %s, unused %s, before %s", hash("h2", "u1"), hash("h1", "u2"), base)
	}
}

// TestTestStatesFiles: a test's hash and a used body's count with the file
// that declares them (its imports and build line, in its support hash, say
// what the code means): the same text moved to another file, or bodies of a
// name swapped between the package and the external one, change the hashes.
// A test of the package and one of the external package of the same name
// are one test (go test runs both for it), whose hash changes with either.
// A //go:linkname in a test file takes every body as used.
func TestTestStatesFiles(t *testing.T) {
	type world struct {
		testFile, helperA, helperX, internal, external string
		linkname                                       bool
	}
	states := func(w world) []*TestState {
		e := &engine{root: "/m", next: newSnapshot()}
		files := []*instrument.TestFileResult{
			{Rel: "p/a_test.go", SupportHash: "sa", Bodies: map[string]string{"BenchmarkHelper": w.helperA, "TestDup": w.internal, "BenchmarkUnused": "u"},
				Tests: []instrument.TestFunc{{Name: "TestDup", File: "p/a_test.go", Line: 3, Hash: w.internal}}, Linkname: w.linkname},
			{Rel: "p/b_test.go", SupportHash: "sb"},
			{Rel: "p/x_test.go", SupportHash: "sx", Bodies: map[string]string{"BenchmarkHelper": w.helperX, "TestDup": w.external},
				Tests: []instrument.TestFunc{{Name: "TestDup", File: "p/x_test.go", Line: 7, Hash: w.external}}, Uses: []string{"BenchmarkHelper"}},
		}
		moved := &instrument.TestFileResult{Tests: []instrument.TestFunc{{Name: "TestF", File: w.testFile, Line: 5, Hash: "t"}}, Bodies: map[string]string{"TestF": "t"}}
		if w.testFile == "p/a_test.go" {
			moved.Rel, moved.SupportHash = files[0].Rel, files[0].SupportHash
			files[0] = mergeResults(files[0], moved)
		} else {
			moved.Rel, moved.SupportHash = files[1].Rel, files[1].SupportHash
			files[1] = mergeResults(files[1], moved)
		}
		d := &pkgData{list: &listPkg{Dir: "/m/p"}, testFiles: files}
		return e.testStates("m/p", d, nil, nil)
	}
	base := world{"p/a_test.go", "h1", "h2", "i1", "x1", false}
	before := states(base)
	var names []string
	for _, s := range before {
		names = append(names, s.Name+" "+s.File)
	}
	if strings.Join(names, ", ") != "TestDup p/a_test.go, TestF p/a_test.go" {
		t.Fatalf("tests %v", names)
	}
	for _, c := range []struct {
		name   string
		change func(w *world)
		dup, f bool // TestDup's, TestF's hash change
	}{
		{"TestF moved to another file", func(w *world) { w.testFile = "p/b_test.go" }, false, true},
		{"the used bodies swapped between the packages", func(w *world) { w.helperA, w.helperX = w.helperX, w.helperA }, true, true},
		{"the internal TestDup edited", func(w *world) { w.internal = "i2" }, true, false},
		{"the external TestDup edited", func(w *world) { w.external = "x2" }, true, false},
		{"a linkname, which can use BenchmarkUnused", func(w *world) { w.linkname = true }, true, true},
	} {
		w := base
		c.change(&w)
		after := states(w)
		if (after[0].Hash != before[0].Hash) != c.dup || (after[1].Hash != before[1].Hash) != c.f {
			t.Errorf("%s: TestDup's hash changed %v, TestF's %v; want %v, %v", c.name, after[0].Hash != before[0].Hash, after[1].Hash != before[1].Hash, c.dup, c.f)
		}
	}
}

// mergeResults returns a with b's tests and bodies added.
func mergeResults(a, b *instrument.TestFileResult) *instrument.TestFileResult {
	out := *a
	out.Tests = append(slices.Clone(a.Tests), b.Tests...)
	out.Bodies = maps.Clone(a.Bodies)
	if out.Bodies == nil {
		out.Bodies = map[string]string{}
	}
	maps.Copy(out.Bodies, b.Bodies)
	return &out
}

// TestTestsAsHelpers: a test that calls a benchmark, or another test, as a
// helper depends on its body: an edit to it alone (mode = 2) runs the test
// again (x != 0 survives).
func TestTestsAsHelpers(t *testing.T) {
	endToEnd(t)
	for name, helper := range map[string][2]string{
		"benchmark": {"func BenchmarkHelper(b *testing.B) { mode = 1 }\n", "BenchmarkHelper(nil)"},
		"test":      {"func TestHelper(t *testing.T) { mode = 1 }\n", "TestHelper(t)"},
	} {
		dir := module(t, map[string]string{
			"calc/calc.go":        "package calc\n\nfunc F(x int) bool { return x == 0 }\n",
			"calc/helper_test.go": "package calc\n\nimport \"testing\"\n\nvar mode int\n\n" + helper[0],
			"calc/calc_test.go":   "package calc\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tif F(1) {\n\t\t" + helper[1] + "\n\t\tif mode == 1 {\n\t\t\tt.Fatal(\"mode 1\")\n\t\t}\n\t}\n}\n",
		})
		if s := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0").Status; s != Killed {
			t.Fatalf("%s: x != 0 with mode 1: %s, want Killed", name, s)
		}
		edit(t, filepath.Join(dir, "calc", "helper_test.go"), "mode = 1", "mode = 2")
		cached := run(t, dir, nil)
		fresh := run(t, dir, func(c *Config) { c.NoCache, c.CacheDir = true, t.TempDir() })
		sameVerdicts(t, cached, fresh)
		if s := find(t, fresh, "F", "EqualityOperator", "x != 0").Status; s != Survived {
			t.Errorf("%s: x != 0 with mode 2: %s, want Survived", name, s)
		}
	}
}

// TestLinknameToABenchmark: a test calls a benchmark's body through a
// //go:linkname, which names it in a comment only: an edit to the body alone
// (mode = 2) runs the test again (x != 0 survives).
func TestLinknameToABenchmark(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go":        "package calc\n\nfunc F(x int) bool { return x == 0 }\n",
		"calc/helper_test.go": "package calc\n\nimport \"testing\"\n\nvar mode int\n\nfunc BenchmarkHelper(b *testing.B) { mode = 1 }\n",
		"calc/calc_test.go":   "package calc\n\nimport (\n\t\"testing\"\n\t_ \"unsafe\"\n)\n\n//go:linkname callHelper example.com/m/calc.BenchmarkHelper\nfunc callHelper(*testing.B)\n\nfunc TestF(t *testing.T) {\n\tif F(1) {\n\t\tcallHelper(nil)\n\t\tif mode == 1 {\n\t\t\tt.Fatal(\"mode 1\")\n\t\t}\n\t}\n}\n",
	})
	if s := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0").Status; s != Killed {
		t.Fatalf("x != 0 with mode 1: %s, want Killed", s)
	}
	edit(t, filepath.Join(dir, "calc", "helper_test.go"), "mode = 1", "mode = 2")
	cached := run(t, dir, nil)
	fresh := run(t, dir, func(c *Config) { c.NoCache, c.CacheDir = true, t.TempDir() })
	sameVerdicts(t, cached, fresh)
	if s := find(t, fresh, "F", "EqualityOperator", "x != 0").Status; s != Survived {
		t.Errorf("x != 0 with mode 2: %s, want Survived", s)
	}
}

// TestRunUnseenTwice: TestMain calls m.Run() through an interface, which
// the test files do not show, and then as a method value: the second call
// alone reads mode.txt under a mutant (F(1)). The mutant's runs are not
// whole, and an edit to mode.txt is seen.
func TestRunUnseenTwice(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/mode.txt": "a",
		"calc/calc.go":  "package calc\n\nfunc F(x int) bool { return x == 0 }\n",
		"calc/calc_test.go": `package calc

import (
	"os"
	"testing"
)

var pass int

func TestMain(m *testing.M) {
	pass = 1
	var x interface{ Run() int } = m
	_ = x.Run()
	pass = 2
	r := m.Run
	os.Exit(r())
}

func TestF(t *testing.T) {
	if pass == 2 && F(1) {
		if b, _ := os.ReadFile("mode.txt"); string(b) == "a" {
			t.Fatal("mode.txt is a")
		}
	}
}
`,
	})
	run(t, dir, nil)
	edit(t, filepath.Join(dir, "calc", "mode.txt"), "a", "b")
	cached := run(t, dir, nil)
	fresh := run(t, dir, func(c *Config) { c.NoCache, c.CacheDir = true, t.TempDir() })
	sameVerdicts(t, cached, fresh)
	if s := find(t, fresh, "F", "EqualityOperator", "x != 0").Status; s != Survived {
		t.Errorf("x != 0 with mode.txt b: %s, want Survived", s)
	}
}

// TestBuildLineVersion: //go:build go1.21 compiles a test helper with loop
// variables shared by the iterations (Hidden is 2); go1.22 gives each its
// own (Hidden is 1), and x != 0 survives. The edit runs the test again.
func TestBuildLineVersion(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go":        "package calc\n\nfunc F(x int) bool { return x == 0 }\n",
		"calc/helper_test.go": "//go:build go1.21\n\npackage calc\n\nvar fs []func() int\n\nfunc init() {\n\tfor _, v := range []int{1, 2} {\n\t\tfs = append(fs, func() int { return v })\n\t}\n}\n\nfunc Hidden() int { return fs[0]() }\n",
		"calc/calc_test.go":   "package calc\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tif F(1) && Hidden() == 2 {\n\t\tt.Fatal(\"F(1)\")\n\t}\n}\n",
	})
	if s := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0").Status; s != Killed {
		t.Fatalf("x != 0 under go1.21: %s, want Killed", s)
	}
	edit(t, filepath.Join(dir, "calc", "helper_test.go"), "go1.21", "go1.22")
	cached := run(t, dir, nil)
	fresh := run(t, dir, func(c *Config) { c.NoCache, c.CacheDir = true, t.TempDir() })
	sameVerdicts(t, cached, fresh)
	if s := find(t, fresh, "F", "EqualityOperator", "x != 0").Status; s != Survived {
		t.Errorf("x != 0 under go1.22: %s, want Survived", s)
	}
}
