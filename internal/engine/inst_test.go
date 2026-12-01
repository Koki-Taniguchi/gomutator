package engine

import (
	"fmt"
	"testing"

	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
)

func TestTestMainPackage(t *testing.T) {
	for _, c := range []struct {
		p    *listPkg
		want string
	}{
		{&listPkg{Name: "p", TestGoFiles: []string{"p_test.go"}, XTestGoFiles: []string{"x_test.go"}}, "p"},
		{&listPkg{Name: "p", XTestGoFiles: []string{"x_test.go"}}, "p_test"},
	} {
		if got := testMainPackage(c.p); got != c.want {
			t.Errorf("%+v: %s, want %s", c.p, got, c.want)
		}
	}
}

// TestTestStates: a test's hash changes with its own code and with what the
// package's tests share, and not with the rest.
func TestTestStates(t *testing.T) {
	type world struct {
		testHash, support, testdata, otherTestdata, embed, ext, extOther string
	}
	base := world{"t1", "s1", "d1", "o1", "e1", "x1", "y1"}
	states := func(w world) []*TestState {
		e := &engine{root: "/m", external: []string{"m/cgo", "m/other"},
			pkgs: map[string]*pkgData{
				"m/cgo":   {list: &listPkg{Dir: "/m/cgo", GoFiles: []string{"c.go"}, EmbedFiles: []string{"c.txt"}}},
				"m/other": {list: &listPkg{Dir: "/m/other", GoFiles: []string{"o.go"}}},
			},
			testDeps: map[string][]string{"m/p": {"m/p", "m/cgo"}},
			next:     newSnapshot()}
		e.next.Hashes = map[string]FileHash{
			"p/testdata/in.txt": {Hash: w.testdata}, "p/testdata2/in.txt": {Hash: w.otherTestdata}, "p/te.txt": {Hash: w.embed},
			"cgo/c.go": {Hash: "c"}, "cgo/c.txt": {Hash: w.ext}, "other/o.go": {Hash: w.extOther},
		}
		d := &pkgData{list: &listPkg{Dir: "/m/p", XTestEmbedFiles: []string{"te.txt"}},
			testFiles: []*instrument.TestFileResult{
				{Rel: "p/a_test.go", SupportHash: w.support, Tests: []instrument.TestFunc{{Name: "TestA", File: "p/a_test.go", Line: 3, Hash: w.testHash}}},
				{Rel: "p/b_test.go", SupportHash: "s2", Tests: []instrument.TestFunc{{Name: "TestB", File: "p/b_test.go", Line: 5, Hash: "t2"}, {Name: "TestC", File: "p/b_test.go", Line: 9, Hash: "t3"}}},
			}}
		return e.testStates("m/p", d, e.externalFiles())
	}
	before := states(base)
	var names []string
	for _, s := range before {
		names = append(names, fmt.Sprintf("%s %s %s:%d", s.Pkg, s.Name, s.File, s.Line))
	}
	if fmt.Sprint(names) != "[m/p TestA p/a_test.go:3 m/p TestB p/b_test.go:5 m/p TestC p/b_test.go:9]" {
		t.Errorf("tests %v", names)
	}
	if before[0].Hash == before[1].Hash {
		t.Error("two tests, one hash")
	}
	for _, c := range []struct {
		name         string
		change       func(w *world)
		own, sharing bool // TestA's hash, TestB's hash change
	}{
		{"its code", func(w *world) { w.testHash = "t9" }, true, false},
		{"support code", func(w *world) { w.support = "s9" }, true, true},
		{"testdata", func(w *world) { w.testdata = "d9" }, true, true},
		{"an embedded file", func(w *world) { w.embed = "e9" }, true, true},
		{"a file of a package not instrumented, linked", func(w *world) { w.ext = "x9" }, true, true},
		{"a file of a package not instrumented, not linked", func(w *world) { w.extOther = "y9" }, false, false},
		{"another directory's testdata", func(w *world) { w.otherTestdata = "o9" }, false, false},
	} {
		w := base
		c.change(&w)
		after := states(w)
		if own, sharing := after[0].Hash != before[0].Hash, after[1].Hash != before[1].Hash; own != c.own || sharing != c.sharing {
			t.Errorf("%s: TestA changed %v, TestB changed %v; want %v, %v", c.name, own, sharing, c.own, c.sharing)
		}
	}
}

func TestImportsOf(t *testing.T) {
	got := importsOf([]*pkgData{
		{list: &listPkg{Imports: []string{"fmt", "C", "unsafe", "x.org/y"}, ImportMap: map[string]string{"x.org/y": "m/vendor/x.org/y"}}},
		{list: &listPkg{Imports: []string{"errors", "fmt"}}},
	})
	if fmt.Sprint(got) != "[errors fmt m/vendor/x.org/y]" {
		t.Errorf("imports %v", got)
	}
	if got := importsOf([]*pkgData{{list: &listPkg{Imports: []string{"C"}}}}); len(got) != 0 {
		t.Errorf("only C: %v", got)
	}
}

func TestLangVersion(t *testing.T) {
	for in, want := range map[string]string{"1.27": "go1.27", "1.27.1": "go1.27", "": "", "1": ""} {
		if got := langVersion(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
