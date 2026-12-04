package instrument

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"
	"testing"
)

// variants type-checks src alone and with the test file, over the same
// syntax, as the engine does (testVariant).
func variants(t *testing.T, src, test string) (fset *token.FileSet, f *ast.File, pkg *types.Package, plain, with *types.Info) {
	t.Helper()
	fset = token.NewFileSet()
	f, err := parser.ParseFile(fset, "p/p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	tf, err := parser.ParseFile(fset, "p/p_test.go", test, 0)
	if err != nil {
		t.Fatal(err)
	}
	plain, with = newInfo(), newInfo()
	conf := &types.Config{Importer: importer.Default()}
	if pkg, err = conf.Check("example.com/m/p", fset, []*ast.File{f}, plain); err != nil {
		t.Fatal(err)
	}
	if _, err := conf.Check("example.com/m/p", fset, []*ast.File{f, tf}, with); err != nil {
		t.Fatal(err)
	}
	return fset, f, pkg, plain, with
}

// TestDiffers: the declarations that mean another thing where the package
// is built with its test files are found, each kind of them, and no other.
//
// As found (Codex review 24, 2): T{}.V()+1 was an int's sum by the method of
// the embedded Inner, and a float64's in the test binary, where a test file
// declares (T).V: the instrumentation, typed from the files alone, did not
// compile there, and the mutant, which go test runs, was reported as one
// that does not compile.
func TestDiffers(t *testing.T) {
	const base = "package p\n\nimport \"unsafe\"\n\n" +
		"type Inner struct{ Field int }\n\nfunc (Inner) V() int { return 1 }\n\nfunc (Inner) W() int { return 2 }\n\ntype T struct{ Inner }\n\n" +
		"var _ unsafe.Pointer\n\n"
	for _, c := range []struct {
		name, src, test string
		want            []string
	}{
		{"nothing declared for the package's code", "func G() any { return T{}.V() + 1 }\n",
			"func (T) Other() float64 { return 1 }\n\nfunc helper() int { return 3 }\n\nvar seen int\n", nil},
		{"a method in place of an embedded field's, of another type", "func G() any { return T{}.V() + 1 }\n\nfunc H() int { return T{}.W() + 1 }\n",
			"func (T) V() float64 { return 1 }\n", []string{"G"}},
		{"of the same type", "func G() any { return T{}.V() + 1 }\n\nfunc H() int { return T{}.W() + 1 }\n",
			"func (T) V() int { return 1 }\n", []string{"G"}},
		{"through a pointer", "func G(t *T) int { return t.V() + 1 }\n",
			"func (*T) V() int { return 1 }\n", []string{"G"}},
		{"a method in place of an embedded field's field", "func G() any { return T{}.Field }\n\nfunc H() int { return Inner{}.Field }\n",
			"func (T) Field() int { return 1 }\n", []string{"G"}},
		{"a method value, a method expression", "func G() func() int { return T{}.V }\n\nvar E = T.W\n\nfunc H() int { return E(T{}) }\n",
			"func (T) V() int { return 1 }\n\nfunc (T) W() int { return 1 }\n", []string{"G", "var:E"}},
		{"a variable of another type, and the code that uses it", "var X = T{}.V()\n\nfunc G() any { return X }\n\nfunc H() any { return 1 }\n",
			"func (T) V() float64 { return 1 }\n", []string{"var:X", "G"}},
		{"a variable in a function literal", "var Fn = func() any { return T{}.V() }\n",
			"func (T) V() float64 { return 1 }\n", []string{"var:Fn"}},
		{"a constant of another value, and the code that uses it", "const Size = unsafe.Sizeof(T{}.V())\n\nfunc G() uintptr { return Size }\n\nfunc H() uintptr { return 8 }\n",
			"func (T) V() [3]int64 { return [3]int64{} }\n", []string{"G"}},
		{"a type that is another", "type A [unsafe.Sizeof(T{}.V())]byte\n\nfunc G() int { return len(A{}) }\n\nfunc H() A { return A{} }\n",
			"func (T) V() [3]int64 { return [3]int64{} }\n", []string{"type:A", "G"}},
		{"a method of the package's own", "func (t T) Twice() int { return t.V() * 2 }\n\nfunc (t *T) Other() int { return 2 }\n",
			"func (T) V() int { return 1 }\n", []string{"T.Twice"}},
		{"a name of the universe", "func Size(xs []int) int { return len(xs) + 1 }\n\nfunc Cap(xs []int) int { return cap(xs) }\n\nfunc Own(len int) int { return len + 1 }\n",
			"func len(xs []int) int { return 0 }\n", []string{"Size"}},
		{"a type of the universe", "func F(x int) bool { return x == 0 }\n\nfunc G(x int) int { return x + 1 }\n",
			"type bool = interface{}\n", []string{"F"}},
		{"an interface the type has with the test files only", "type V interface{ V() int }\n\nfunc G(x any) bool { _, ok := x.(V); return ok }\n\ntype U struct{}\n",
			"func (U) V() int { return 1 }\n", nil},
	} {
		_, f, _, plain, with := variants(t, base+c.src, "package p\n\n"+c.test)
		var got []string
		for _, n := range Differs([]*ast.File{f}, plain, with) {
			got = append(got, DeclName(n))
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
		// The same syntax checked twice alike differs nowhere.
		if same := Differs([]*ast.File{f}, plain, plain); len(same) != 0 {
			t.Errorf("%s: differs from itself: %v", c.name, same)
		}
	}
}

// TestDiffersNotMutated: a declaration that means another thing with the
// test files (Package.Differs) keeps its probe and has no mutant; the
// others are mutated as without.
func TestDiffersNotMutated(t *testing.T) {
	const src = "package p\n\ntype Inner struct{}\n\nfunc (Inner) V() int { return 1 }\n\ntype T struct{ Inner }\n\n" +
		"var X = T{}.V() + 1\n\nvar Y = H(2) + 1\n\nfunc G() any { return T{}.V() + 1 }\n\nfunc H(a int) int { return a + 1 }\n"
	mutated := func(test string) string {
		fset, f, pkg, plain, with := variants(t, src, "package p\n\n"+test)
		p := &Package{Fset: fset, Types: pkg, Info: plain, Files: []*SourceFile{{Rel: "p/p.go", Src: []byte(src), AST: f}}, Differs: map[ast.Node]bool{}}
		for _, n := range Differs([]*ast.File{f}, plain, with) {
			p.Differs[n] = true
		}
		res, _, _ := Instrument(p, &Options{RTImport: rtImport, Module: "example.com/m"})
		fns := map[string]bool{}
		for _, m := range res[0].Mutants {
			fns[m.Func] = true
		}
		var probes []string
		for _, s := range res[0].Scopes {
			if s.Probe >= 0 {
				probes = append(probes, s.Name)
			}
		}
		return strings.Join(slices.Sorted(maps.Keys(fns)), " ") + " | " + strings.Join(probes, " ")
	}
	const probes = " | Inner.V G H"
	if got, want := mutated("func (T) Other() int { return 1 }\n"), "G H Inner.V var:X var:Y"+probes; got != want {
		t.Fatalf("nothing differs: %s, want %s", got, want)
	}
	for _, test := range []string{"func (T) V() float64 { return 1 }\n", "func (T) V() int { return 1 }\n"} {
		if got, want := mutated(test), "H Inner.V var:Y"+probes; got != want {
			t.Errorf("with %q: %s, want %s", test, got, want)
		}
	}
}

// TestGeneratedNamesAvoidTaken: the names gomutator makes up in a package
// start as no identifier of the files a build adds to the package's block
// does (Package.Taken, the taken of the files of the tests): a file's
// import by the name of another file's variable does not compile.
//
// As found (Codex review 24, 13): a test file's `var _gmrt = 3` stopped the
// run at the build, with "_gmrt redeclared" in every file gomutator had
// given the runtime's import.
func TestGeneratedNamesAvoidTaken(t *testing.T) {
	if got := Prefix(nil); got != "_gm" {
		t.Errorf("Prefix of nothing: %s", got)
	}
	if got := Prefix([]string{"x", "_g", "gm_", "_Gm"}); got != "_gm" {
		t.Errorf("Prefix of other names: %s", got)
	}
	if got := Prefix([]string{"_gmrt", "_gm1xF", "_gm3x"}); got != "_gm2x" {
		t.Errorf("Prefix of names like its own: %s", got)
	}
	const src = "package p\n\nimport \"errors\"\n\nfunc F(a, b int) (int, error) {\n\tif a == b {\n\t\treturn 0, errors.New(\"same\")\n\t}\n\treturn a + b, nil\n}\n"
	const test = "package p\n\nimport \"testing\"\n\nvar _gmrt, _gmt, _gmos, _gmtesting, _gmsys = 1, 2, 3, 4, 5\n\n" +
		"func TestF(t *testing.T) {\n\tif n, err := F(1, 2); n != 3 || err != nil || _gmrt+_gmt+_gmos+_gmtesting+_gmsys != 15 {\n\t\tt.Fatal(n, err)\n\t}\n}\n"
	const other = "package p\n\nimport \"testing\"\n\nfunc TestOther(*testing.T) {}\n"
	taken := []string{"_gmrt", "_gmt", "_gmos", "_gmtesting", "_gmsys"}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p/p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := newInfo()
	pkg, err := (&types.Config{Importer: &testImporter{fset: fset, std: importer.Default()}}).Check("example.com/m/p", fset, []*ast.File{f}, info)
	if err != nil {
		t.Fatal(err)
	}
	build := func(taken []string) (string, error) {
		res, decls, sys := Instrument(&Package{Fset: fset, Types: pkg, Info: info, Files: []*SourceFile{{Rel: "p/p.go", Src: []byte(src), AST: f}}, Taken: taken},
			&Options{RTImport: rtImport, Module: "example.com/m", Sys: true})
		files := map[string]string{
			"p/p.go": string(res[0].Out), "p/0!gomutator.go": string(decls), "p/0!gomutator_sys.go": string(sys),
			"p/p_test.go": test, "p/zz_main_test.go": string(GeneratedTestMain("p", rtImport, taken)), "p/zz_unseen_test.go": string(UnseenFile("p", rtImport, taken)),
		}
		tfset := token.NewFileSet()
		tf, err := parser.ParseFile(tfset, "p/other_test.go", other, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		files["p/other_test.go"] = string(InstrumentTestFile(tfset, "p/other_test.go", []byte(other), tf, rtImport, taken).Out)
		out, _, _, err := goTest(t, files, false)
		return out, err
	}
	if out, err := build(taken); err != nil {
		t.Errorf("with the test file's names taken: %v\n%s", err, out)
	}
	// Without them, the test file's variable and the imports gomutator
	// adds have one name: the check above tells something.
	if out, err := build(nil); err == nil || !strings.Contains(out, "_gmrt") {
		t.Errorf("without: %v\n%s", err, out)
	}
	// A command's file with the call of Sys, likewise.
	const cmd = "package main\n\nvar _gmrt, _gmsys = 1, 2\n\nfunc main() { println(_gmrt + _gmsys) }\n"
	check := func(taken []string) error {
		fset := token.NewFileSet()
		var files []*ast.File
		for name, src := range map[string]string{"main.go": cmd, "0!gomutator_sys.go": string(SysFile(rtImport, taken))} {
			f, err := parser.ParseFile(fset, name, src, 0)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, f)
		}
		_, err := (&types.Config{Importer: &testImporter{fset: fset, std: importer.Default()}}).Check("example.com/m/cmd", fset, files, nil)
		return err
	}
	if err := check([]string{"_gmrt", "_gmsys"}); err != nil {
		t.Errorf("a command with names like gomutator's: %v", err)
	}
	if err := check(nil); err == nil {
		t.Error("a command with names like gomutator's, not taken: no error")
	}
}
