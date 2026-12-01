package engine

import (
	"path/filepath"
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
		return e.testStates("m/p", d, nil)[0].Hash
	}
	base := hash("h1", "u1")
	if hash("h2", "u1") == base || hash("h1", "u2") != base {
		t.Errorf("used %s, unused %s, before %s", hash("h2", "u1"), hash("h1", "u2"), base)
	}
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
