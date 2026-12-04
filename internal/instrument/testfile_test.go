package instrument

import (
	"go/ast"
	"go/doc"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/gomutator/internal/rtsrc"
)

// TestTestKind: which functions are tests, fuzz targets, benchmarks and
// examples, the way go test finds them (cmd/go/internal/load's isTestFunc,
// go/doc's Examples): by the spelling *T or *x.T, whatever x is.
func TestTestKind(t *testing.T) {
	for _, c := range []struct{ decl, want string }{
		{"func TestA(t *testing.T) {}", "test"},
		{"func Test(t *testing.T) {}", "test"},
		{"func Test_a(t *testing.T) {}", "test"},
		{"func Testa(t *testing.T) {}", ""},
		{"func TestA(t *tt.T) {}", "test"},
		{"func TestA(t *T) {}", "test"}, // testing imported with a dot, or type T = testing.T
		{"func TestA(*T) {}", "test"},   // so
		{"func TestA(_ *T) {}", "test"}, // so
		{"func TestA(t *U) {}", ""},     // type U = testing.T: go test rejects it
		{"func TestA(t, u *T) {}", ""},  // two parameters
		{"func TestA(t *testing.B) {}", ""},
		{"func TestA(t testing.T) {}", ""},
		{"func TestA(t *testing.T) error { return nil }", ""},
		{"func TestA(t *testing.T, x int) {}", ""},
		{"func (s S) TestA(t *testing.T) {}", ""},
		{"func TestMain(m *testing.M) {}", ""},
		{"func FuzzA(f *testing.F) {}", "fuzz"},
		{"func FuzzA(f *F) {}", "fuzz"},
		{"func FuzzA(t *testing.T) {}", ""},
		{"func BenchmarkA(b *testing.B) {}", "bench"},
		{"func BenchmarkA(b *B) {}", "bench"},
		{"func ExampleA() {}", "example"},
		{"func Example() {}", "example"},
		{"func Examplea() {}", ""},
		{"func ExampleA() int { return 0 }", ""},
		{"func ExampleA(x int) {}", ""},
		{"func Helper() {}", ""},
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "x_test.go", "package p\n\n"+c.decl+"\n", 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := testKind(f.Decls[0].(*ast.FuncDecl)); got != c.want {
			t.Errorf("%s: %q, want %q", c.decl, got, c.want)
		}
	}
}

// TestTestingSpellings: the tests go test runs with testing imported with a
// dot, or through an alias T, are tests, get Enter, and so do their
// subtests and helpers, as with testing imported by name; TestMain's m.Run()
// is wrapped in Ran.
func TestTestingSpellings(t *testing.T) {
	for _, src := range []string{
		"package p\n\nimport . \"testing\"\n\nfunc TestA(t *T) { t.Run(\"x\", func(u *T) {}); help(t) }\n\nfunc help(*T) {}\n\nfunc FuzzB(f *F) {}\n\nfunc TestMain(m *M) { m.Run() }\n",
		"package p\n\nimport \"testing\"\n\ntype T = testing.T\n\ntype (\n\tF = testing.F\n\tM = testing.M\n)\n\nfunc TestA(t *T) { t.Run(\"x\", func(u *T) {}); help(t) }\n\nfunc help(*T) {}\n\nfunc FuzzB(f *F) {}\n\nfunc TestMain(m *M) { m.Run() }\n",
		"package p\n\nimport tt \"testing\"\n\nfunc TestA(t *tt.T) { t.Run(\"x\", func(u *tt.T) {}); help(t) }\n\nfunc help(*tt.T) {}\n\nfunc FuzzB(f *tt.F) {}\n\nfunc TestMain(m *tt.M) { m.Run() }\n",
	} {
		res := instrumentTest(t, src)
		out := string(res.Out)
		var names []string
		for _, tf := range res.Tests {
			names = append(names, tf.Name)
		}
		if strings.Join(names, ",") != "TestA,FuzzB" || strings.Count(out, "_gmrt.Enter(") != 4 || !strings.Contains(out, "_gmrt.Ran(m.Run())") {
			t.Errorf("tests %v in:\n%s", names, out)
		}
	}
}

// TestTestFileLinear: instrumenting a test file takes time and memory in
// proportion to it: the generated names' prefix is found once a file, not
// once a test.
func TestTestFileLinear(t *testing.T) {
	allocs := func(n int) uint64 { // bytes
		var b strings.Builder
		b.WriteString("package p\n\nimport \"testing\"\n")
		for i := range n {
			b.WriteString("\nfunc TestX" + itoa(i) + "(t *testing.T) { _ = t }\n")
		}
		src := b.String()
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "p/p_test.go", src, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		InstrumentTestFile(fset, "p/p_test.go", []byte(src), f, rtImport, nil)
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}
	small, large := allocs(100), allocs(800)
	if large > 20*small { // 8 times the tests; 64 times when quadratic
		t.Errorf("%d bytes allocated for 100 tests, %d for 800", small, large)
	}
}

func instrumentTest(t *testing.T, src string) *TestFileResult {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p/p_test.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	return InstrumentTestFile(fset, "p/p_test.go", []byte(src), f, rtImport, nil)
}

// TestParallelForms: t.Parallel is paused around however the file spells
// it: the statement gets Pause and Enter beside it; the method value
// (assigned, given, deferred) and the method expression go through the
// runtime's wrappers, which no statement can stand beside (Codex review 24:
// "pause := t.Parallel; pause()" had the time the test waits counted as
// its own). A Parallel that is not a test's stays: a package's function
// (the statement form gave the runtime the package's name, which is no
// value), a field, another type's method.
func TestParallelForms(t *testing.T) {
	res := instrumentTest(t, `package p

import (
	"testing"

	"example.com/m/par"
)

type cfg struct{ Parallel bool }

type other struct{}

func (other) Parallel() {}

func TestStatement(t *testing.T) { t.Parallel() }

func TestValue(t *testing.T) { pause := t.Parallel; pause() }

func TestArgument(t *testing.T) { call(t.Parallel) }

func TestDeferred(t *testing.T) { defer t.Parallel() }

func TestExpression(t *testing.T) { (*testing.T).Parallel(t) }

func TestExpressionValue(t *testing.T) { f := (*testing.T).Parallel; f(t) }

func TestVariable(t *testing.T) { var u *testing.T = t; g := u.Parallel; g() }

func TestOthers(t *testing.T) {
	par.Parallel()
	c := cfg{}
	c.Parallel = true
	func(t cfg) { t.Parallel = !t.Parallel }(c)
	o := other{}
	o.Parallel()
	h := o.Parallel
	h()
}

func call(f func()) { f() }
`)
	for _, want := range []string{
		"func TestStatement(t *testing.T) {_gmrt.Enter(t); defer _gmrt.Recover(t, _gmrt.Runner());  _gmrt.Pause(t); t.Parallel(); _gmrt.Enter(t) }",
		"pause := _gmrt.ParFunc(t.Parallel, t); pause() }",
		"call(_gmrt.ParFunc(t.Parallel, t)) }",
		"defer _gmrt.ParFunc(t.Parallel, t)() }",
		"_gmrt.ParMethod((*testing.T).Parallel)(t) }",
		"f := _gmrt.ParMethod((*testing.T).Parallel); f(t) }",
		"g := _gmrt.ParFunc(u.Parallel, u); g() }",
		"\tpar.Parallel()\n\tc := cfg{}\n\tc.Parallel = true\n\tfunc(t cfg) { t.Parallel = !t.Parallel }(c)\n\to := other{}\n\t_gmrt.Pause(o); o.Parallel(); _gmrt.Enter(o)\n\th := o.Parallel\n\th()\n",
	} {
		if !strings.Contains(string(res.Out), want) {
			t.Errorf("missing %q in:\n%s", want, res.Out)
		}
	}
}

// TestTestFileOutput: the whole rewritten file: Enter at the start of each
// function taking a *testing.T (one unnamed or _ named, and the other
// parameters too, which Go has all named or none), Pause and Enter around t.Parallel(),
// EnterName in examples, Flush deferred in TestMain, the code of every
// os.Exit wrapped in the runtime's Exiting (a deferred one when it runs),
// and m.Run() of a *testing.M in Ran.
func TestTestFileOutput(t *testing.T) {
	res := instrumentTest(t, `package p

import (
	sys "os"
	tt "testing"
)

func TestA(t *tt.T) {
	t.Parallel()
	t.Run("x", func(u *tt.T) {})
	t.Run("y", func(_ *tt.T) {})
	t.Run("z", func(*tt.T) {})
	t.Cleanup(func() {})
}

func TestB(*tt.T) {}

func unnamed(int, *tt.T, string) {}

func blank(_, _ *tt.T) {}

func ExampleA() {}

func TestMain(m *tt.M) { sys.Exit(run(1, m)) }

func run(n int, m *tt.M) int { if n == 0 { sys.Exit(2) }; return m.Run() }

func other() { sys.Exit(1) }

func deferred(m *tt.M) { defer sys.Exit(m.Run()); teardown() }

func direct(m *tt.M) { sys.Exit(m.Run()) }

func TestHelperProcess(t *tt.T) { if sys.Getenv("X") != "" { sys.Exit(0) } }

func helper(w *strings.Builder, n int, t *tt.T) {}

func external(t *tt.T)

type suite struct{}

func (suite) TestMain(m *tt.M) {}

func SeedF(f *tt.F) {}

func BenchmarkHelper(n int) {}
`)
	want := "package p; import _gmrt \"example.com/m/gomutatorrt\"\n\n" +
		"import (\n\tsys \"os\"\n\ttt \"testing\"\n)\n\n" +
		"func TestA(t *tt.T) {_gmrt.Enter(t); defer _gmrt.Recover(t, _gmrt.Runner()); \n" +
		"\t_gmrt.Pause(t); t.Parallel(); _gmrt.Enter(t)\n" +
		"\tt.Run(\"x\", func(u *tt.T) {_gmrt.Enter(u); defer _gmrt.Recover(u, _gmrt.Runner()); })\n" +
		"\tt.Run(\"y\", func(_gmt *tt.T) {_gmrt.Enter(_gmt); defer _gmrt.Recover(_gmt, _gmrt.Runner()); })\n" +
		"\tt.Run(\"z\", func(_gmt *tt.T) {_gmrt.Enter(_gmt); defer _gmrt.Recover(_gmt, _gmrt.Runner()); })\n" +
		"\tt.Cleanup(func() {})\n" +
		"}\n\n" +
		"func TestB(_gmt *tt.T) {_gmrt.Enter(_gmt); defer _gmrt.Recover(_gmt, _gmrt.Runner()); }\n\n" +
		"func unnamed(_ int, _gmt *tt.T, _ string) {_gmrt.Enter(_gmt); }\n\n" +
		"func blank(_gmt, _ *tt.T) {_gmrt.Enter(_gmt); }\n\n" +
		"func ExampleA() {_gmrt.EnterName(\"ExampleA\"); }\n\n" +
		"func TestMain(m *tt.M) {_gmrt.Main(m, _gmrt.Driver()); defer _gmrt.Flush(_gmrt.Driver());  sys.Exit(_gmrt.Exiting(run(1, m))) }\n\n" +
		"func run(n int, m *tt.M) int { if n == 0 { sys.Exit(_gmrt.Exiting(2)) }; return _gmrt.Ran(m.Run()) }\n\n" +
		"func other() { sys.Exit(_gmrt.Exiting(1)) }\n\n" +
		"func deferred(m *tt.M) { defer _gmrt.ExitFunc(sys.Exit)(_gmrt.Ran(m.Run())); teardown() }\n\n" +
		"func direct(m *tt.M) { sys.Exit(_gmrt.Exiting(_gmrt.Ran(m.Run()))) }\n\n" +
		"func TestHelperProcess(t *tt.T) {_gmrt.Enter(t); defer _gmrt.Recover(t, _gmrt.Runner());  if sys.Getenv(\"X\") != \"\" { sys.Exit(_gmrt.Exiting(0)) } }\n\n" +
		"func helper(w *strings.Builder, n int, t *tt.T) {_gmrt.Enter(t); }\n\n" +
		"func external(t *tt.T)\n\n" +
		"type suite struct{}\n\n" +
		"func (suite) TestMain(m *tt.M) {}\n\n" +
		"func SeedF(f *tt.F) {_gmrt.Enter(f); }\n\n" +
		"func BenchmarkHelper(n int) {}\n"
	if string(res.Out) != want {
		t.Errorf("output:\n%s\nwant:\n%s", res.Out, want)
	}
	var names []string
	for _, tf := range res.Tests {
		names = append(names, tf.Name+":"+tf.File+":"+itoa(tf.Line))
	}
	// Not SeedF, nor BenchmarkHelper, which do not take what a test does.
	if strings.Join(names, ",") != "TestA:p/p_test.go:8,TestB:p/p_test.go:16,ExampleA:p/p_test.go:22,TestHelperProcess:p/p_test.go:34" || !res.HasTestMain {
		t.Errorf("tests %v, TestMain %v", names, res.HasTestMain)
	}
}

// TestTestFileWithoutTesting: under _ or . or without the testing import,
// testing.T is no *testing.T (with a dot, T is); a file without anything to
// add is left as it is.
func TestTestFileWithoutTesting(t *testing.T) {
	for _, imp := range []string{`import _ "testing"`, `import . "testing"`, ``} {
		res := instrumentTest(t, "package p\n\n"+imp+"\n\nfunc helper(t *testing.T) {}\n")
		if res.Out != nil {
			t.Errorf("%q: changed:\n%s", imp, res.Out)
		}
	}
}

// TestExampleHash: the comment that ends an example's body (what go test
// expects it to print) is part of its hash; other comments are not.
func TestExampleHash(t *testing.T) {
	base := `package p

import (
	"fmt"
	"testing"
)

// ExampleA prints.
func ExampleA() {
	// two lines
	fmt.Println("a\nb")
	// Output:
	// a
	// b
}

func TestA(t *testing.T) {
	// a comment
}
`
	hashes := func(src string) (string, string) {
		r := instrumentTest(t, src)
		return r.Tests[0].Hash, r.Tests[1].Hash
	}
	ex, test := hashes(base)
	for change, same := range map[string]bool{
		strings.Replace(base, "// Output:", "// Unordered output:", 1):  false,
		strings.Replace(base, "// b\n", "// c\n", 1):                    false,
		strings.Replace(base, "\t// Output:\n\t// a\n\t// b\n", "", 1):  false, // compiled, not run
		strings.Replace(base, "// ExampleA prints.", "// ExampleA.", 1): true,
		strings.Replace(base, "// two lines", "// lines", 1):            true,
	} {
		if got, _ := hashes(change); (got == ex) != same {
			t.Errorf("same example hash %v, want %v, after:\n%s", got == ex, same, change)
		}
	}
	if _, got := hashes(strings.Replace(base, "// a comment", "// Output: x", 1)); got != test {
		t.Error("a test's comment changed its hash")
	}
	// What go test compares, however written: a block comment closed by
	// the brace, CRLF line ends.
	block := "package p\n\nimport \"fmt\"\n\nfunc ExampleB() {\n\tfmt.Println(\"a\")\n\t/* Output:\n\ta\n\tb\n\t*/}\n"
	exB := instrumentTest(t, block).Tests[0].Hash
	for change, same := range map[string]bool{
		strings.Replace(block, "Output:", "Unordered output:", 1): false,
		strings.Replace(block, "\tb\n", "\tc\n", 1):               false,
		strings.Replace(block, "Output:\n", "Output: \n", 1):      true, // spaces before the line break go
	} {
		if got := instrumentTest(t, change).Tests[0].Hash; (got == exB) != same {
			t.Errorf("same example hash %v, want %v, after:\n%s", got == exB, same, change)
		}
	}
	crlf := strings.ReplaceAll(block, "\n", "\r\n")
	exC := instrumentTest(t, crlf).Tests[0].Hash
	if got := instrumentTest(t, strings.Replace(crlf, "\tb\r\n", "\tz\r\n", 1)).Tests[0].Hash; got == exC {
		t.Error("CRLF: the last line of the output left out")
	}
}

// TestExampleOutputAsGoDoc: exampleOutput reads an example's output as
// go/doc does, which go test uses.
func TestExampleOutputAsGoDoc(t *testing.T) {
	src := `package p_test

import "fmt"

func ExampleA() {
	fmt.Println("a")
	// Output: a
}

func ExampleB() {
	// a comment
	fmt.Println("b")
	/* unordered OUTPUT:
	b
	c
	*/}

func ExampleC() {
	fmt.Println()
	// Output:
}

func ExampleD() {
	fmt.Println("d")
}

func ExampleE() {
	fmt.Println("e") // Output: e
	// not the output
}

// Output: outside
func ExampleF() {
	fmt.Println("f")
	//Output:   f
	//  g
}
`
	for _, nl := range []string{"\n", "\r\n"} {
		text := strings.ReplaceAll(src, "\n", nl)
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "p_test.go", text, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		bodies := map[string]*ast.BlockStmt{}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok {
				bodies[strings.TrimPrefix(fd.Name.Name, "Example")] = fd.Body
			}
		}
		exs := doc.Examples(f)
		if len(exs) != len(bodies) {
			t.Fatalf("%d examples", len(exs))
		}
		for _, ex := range exs {
			out, unordered, ok := exampleOutput(bodies[ex.Name], f.Comments)
			if out != ex.Output || unordered != ex.Unordered || ok != (ex.Output != "" || ex.EmptyOutput) {
				t.Errorf("%q %s: %q %v %v, go/doc %q %v %v", nl, ex.Name, out, unordered, ok, ex.Output, ex.Unordered, ex.EmptyOutput)
			}
		}
	}
}

// TestSupportHash: what is not a test (helpers, types, variables, TestMain)
// counts for every test; a test's own function and benchmarks do not.
func TestSupportHash(t *testing.T) {
	base := `package p

import "testing"

var x = 1

func helper() int { return 1 }

func TestA(t *testing.T) { _ = helper() }

func BenchmarkA(b *testing.B) {}
`
	h := instrumentTest(t, base).SupportHash
	if len(h) != 16 {
		t.Errorf("hash %q", h)
	}
	for change, same := range map[string]bool{
		strings.Replace(base, "_ = helper()", "_ = helper() + 1", 1):                                     true, // a test's own function
		strings.Replace(base, "BenchmarkA(b *testing.B) {}", "BenchmarkA(b *testing.B) { b.Skip() }", 1): true,
		strings.Replace(base, "return 1", "return 2", 1):                                                 false, // a helper
		strings.Replace(base, "var x = 1", "var x = 2", 1):                                               false,
		strings.Replace(base, "package p", "package p_test", 1):                                          false,
		base + "\nfunc TestMain(m *testing.M) { m.Run() }\n":                                             false,
	} {
		if got := instrumentTest(t, change).SupportHash; (got == h) != same {
			t.Errorf("same hash %v, want %v, after:\n%s", got == h, same, change)
		}
	}
	// The language version a //go:build sets counts.
	if v21, v22 := instrumentTest(t, "//go:build go1.21\n\n"+base).SupportHash, instrumentTest(t, "//go:build go1.22\n\n"+base).SupportHash; v21 == v22 || v21 == h {
		t.Errorf("//go:build go1.21 %s, go1.22 %s, none %s", v21, v22, h)
	}
	// A file with a directive, which no token shows, counts by its bytes:
	// //go:embed binds the next var past comments and blank lines.
	embed := strings.Replace(base, "var x = 1", "//go:embed x.txt\nvar x string\n\nvar y string", 1)
	eh := instrumentTest(t, embed).SupportHash
	for _, change := range []string{
		strings.Replace(embed, "x.txt", "y.txt", 1),
		strings.Replace(embed, "//go:embed x.txt\nvar x string\n\nvar y string", "var x string\n\n//go:embed x.txt\n// y\nvar y string", 1),
		strings.Replace(embed, "_ = helper()", "_ = helper() + 1", 1), // a test's own function too
	} {
		if instrumentTest(t, change).SupportHash == eh {
			t.Errorf("same hash after:\n%s", change)
		}
	}
}

// TestRanEveryWay: the records are written as m.Run() returns and as the
// test files call os.Exit, however they call them where the call shows: at
// once, the call of a defer or go statement (when it runs, not at the
// statement), a *testing.M the file shows (a parameter of a function or a
// literal, a variable declared with the type or with such a value, one
// given to a function of the file), (*testing.M).Run, in a package
// variable's function literal. None of these hides a call (no Unseen). The
// file is built and run: m.Run() is noted each time it returns, and a
// deferred m.Run runs as TestMain returns.
func TestRanEveryWay(t *testing.T) {
	src := `package p

import (
	"fmt"
	"os"
	"testing"
)

var run = func(m *testing.M) int { return m.Run() }

var exit = func(code int) { os.Exit(code) }

func runIt(n int, m *testing.M) int { return m.Run() }

func TestMain(m *testing.M) {
	defer m.Run()
	fmt.Println("main")
	m2 := m
	m2.Run()
	var m3 = (m2)
	m3.Run()
	var m4 *testing.M = m
	m4.Run()
	(m.Run)()
	runIt(0, m)
	(*testing.M).Run(m)
	func(mm *testing.M) { mm.Run() }(m)
	if m == nil || len(os.Args) < 0 {
		go m.Run()
		defer os.Exit(2)
		go os.Exit(3)
		exit(4)
		_ = m
		TestMain(nil)
	}
}

func Example() {
	fmt.Println("a")
	// Output: a
}
`
	res := instrumentTest(t, src)
	out := string(res.Out)
	if n := strings.Count(out, ".Ran(") + strings.Count(out, ".RunFunc(") + strings.Count(out, ".RunMethod("); n != 10 {
		t.Errorf("%d m.Run wrapped, want 10:\n%s", n, out)
	}
	if n := strings.Count(out, ".Exiting(") + strings.Count(out, ".ExitFunc("); n != 3 {
		t.Errorf("%d os.Exit wrapped, want 3:\n%s", n, out)
	}
	if strings.Contains(out, ".Unseen()") {
		t.Errorf("a call hidden:\n%s", out)
	}
	if testing.Short() {
		t.Skip("builds a test")
	}
	got, notes, _, err := goTest(t, map[string]string{"p/p_test.go": out}, false)
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, got, out)
	}
	if !strings.HasPrefix(got, "main\n") {
		t.Errorf("the deferred m.Run ran at the defer:\n%s", got)
	}
	if n := strings.Count(notes, rtsrc.RanMark+" 0\n"); n != 8 || strings.Contains(notes, rtsrc.RanMark+" -1") {
		t.Errorf("m.Run() noted %d times, want 8:\n%s\n%s", n, notes, out)
	}
}

// TestRunHidden: a file that may call m.Run() where Ran does not see it
// calls Unseen as the binary starts: it takes Run as a value, makes a
// *testing.M (testing.MainStart), or gives one away (an interface, a
// struct, a copy, a function of another file or package, a package
// variable, a return). os.Exit and m.Run taken as values are left as they
// are: code can see them (runtime.FuncForPC). A use the file shows (a
// comparison, _ =, a function of the file taking a *testing.M) hides
// nothing.
func TestRunHidden(t *testing.T) {
	main := func(body string) string {
		return "package p\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\t\"testing\"\n)\n\nvar gm *testing.M\n\nvar _ = fmt.Sprint\n\nfunc clone[P any](p *P) *P { v := *p; return &v }\n\nfunc keep(n int, m *testing.M) int { return n }\n\nfunc TestMain(m *testing.M) {\n\t" + body + "\n\tos.Exit(m.Run())\n}\n"
	}
	for body, hidden := range map[string]bool{
		"r := m.Run\n\t_ = r":                         true,
		"f := (*testing.M).Run\n\t_ = f":              true,
		"_ = fmt.Sprint(m)":                           true,
		"var x interface{ Run() int } = m\n\t_ = x":   true,
		"x := any(m)\n\t_ = x":                        true,
		"s := struct{ *testing.M }{m}\n\t_ = s":       true,
		"n := *m\n\t_ = n":                            true,
		"_ = clone(m)":                                true,
		"_ = other(m)":                                true,
		"gm = m":                                      true,
		"var m2 *testing.M\n\tm2 = m\n\t_ = m2":       true,
		"_ = func() *testing.M { return m }":          true,
		"_ = testing.MainStart":                       true,
		"if m == nil { return }":                      false,
		"_ = m":                                       false,
		"TestMain(nil)":                               false,
		"m2 := m\n\t_ = m2.Run()":                     false,
		"_ = keep(1, m)":                              false,
		"func(mm *testing.M) { _ = mm }(m)":           false,
		"defer m.Run()":                               false,
		"_ = (*testing.M).Run(m)":                     false,
		"defer (*testing.M).Run(m)":                   false,
		"e := os.Exit\n\t_ = e":                       false, // no m.Run: Exiting tells
		"var x interface{ Run() int } = nil\n\t_ = x": false,
	} {
		out := string(instrumentTest(t, main(body)).Out)
		if got := strings.Contains(out, "\n\nfunc init() { _gmrt.Unseen() }\n"); got != hidden {
			t.Errorf("%q: hidden %v, want %v:\n%s", body, got, hidden, out)
		}
		if !strings.Contains(body, "defer") && regexp.MustCompile(`\.(ExitFunc|RunFunc|RunMethod)\(`).MatchString(out) {
			t.Errorf("%q: a value wrapped:\n%s", body, out)
		}
	}
	// Under a dot import of testing, MainStart is testing's.
	if out := string(instrumentTest(t, "package p\n\nimport . \"testing\"\n\nvar _ = MainStart\n\nfunc TestA(t *T) {}\n").Out); !strings.Contains(out, ".Unseen()") {
		t.Errorf("dot import's MainStart:\n%s", out)
	}
}

// TestValuesAsTheyAre: os.Exit, a dot import's Exit and m.Run taken as values
// are what go test has (runtime.FuncForPC names them as it would), and the
// records of a binary whose files take m.Run so never pass for whole: the
// mutant run notes a call Ran did not see (RanMark -1), the dry run says
// m.Run() ran again (R). Before, the values were wrapped, and a test that
// named them failed the baseline.
func TestValuesAsTheyAre(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a test")
	}
	src := `package p

import (
	"os"
	. "os"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

var names []string

func name(f any) string { return runtime.FuncForPC(reflect.ValueOf(f).Pointer()).Name() }

func TestMain(m *testing.M) {
	names = append(names, name(os.Exit), name(Exit), name(m.Run))
	r := m.Run
	os.Exit(r())
}

func TestA(t *testing.T) {
	if names[0] != "os.Exit" || names[1] != "os.Exit" || !strings.HasPrefix(names[2], "testing.") {
		t.Fatal(names)
	}
}
`
	files := map[string]string{"p/p_test.go": string(instrumentTest(t, src).Out)}
	out, notes, _, err := goTest(t, files, false)
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, files["p/p_test.go"])
	}
	if !strings.Contains(notes, rtsrc.UnseenMark+"\n") || !strings.Contains(notes, rtsrc.EndMark+" ") {
		t.Errorf("a hidden call not noted:\n%s", notes)
	}
	out, _, records, err := goTest(t, files, true)
	if err != nil || !strings.Contains("\n"+records, "\nR\n") {
		t.Errorf("%v, the dry run's records do not say m.Run() ran again:\n%s\n%s", err, out, records)
	}
}

// goTest runs go test -v (and args) on package p of a module made of files
// (p/p.go is "package p" unless given) and the runtime, in the dry run
// (dry) or with GOMUTATOR_ENTERED. It returns the output, what the runtime
// noted in GOMUTATOR_ENTERED, the dry run's records, and go test's error.
func goTest(t *testing.T, files map[string]string, dry bool, args ...string) (out, entered, records string, err error) {
	t.Helper()
	dir := t.TempDir()
	all := map[string]string{
		"go.mod":            "module example.com/m\n\ngo 1.27\n",
		"p/p.go":            "package p\n",
		"gomutatorrt/rt.go": rtsrc.Source(),
	}
	// The host, as the engine adds it: in a directory of the tested
	// package, imported by its external test package.
	for name, text := range rtsrc.HostFiles(rtImport) {
		all["p/_gomutatorhost/"+name] = text
	}
	for name, text := range files {
		all[name] = text
	}
	pkg := regexp.MustCompile(`(?m)^package (\w+)`).FindStringSubmatch(all["p/p.go"])[1]
	all["p/zz_gomutator_host_test.go"] = "package " + pkg + "_test\n\nimport _ \"example.com/m/p/_gomutatorhost\"\n"
	for name, text := range withDecls(all) {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("go", append(append([]string{"test", "-v", "-count=1"}, args...), "./p")...)
	cmd.Dir = dir
	cmd.Env = append(cleanEnv(), "GOWORK=off", "GOFLAGS=")
	if dry {
		cmd.Env = append(cmd.Env, "GOMUTATOR_MODE=dry", "GOMUTATOR_OUT="+filepath.Join(dir, "records"))
	} else {
		cmd.Env = append(cmd.Env, "GOMUTATOR_ENTERED="+filepath.Join(dir, "entered"))
	}
	b, err := cmd.CombinedOutput()
	e, _ := os.ReadFile(filepath.Join(dir, "entered"))
	r, _ := os.ReadFile(filepath.Join(dir, "records"))
	return string(b), string(e), string(r), err
}

// TestRanWithAliasElsewhere: TestMain's *M, where M is an alias of
// testing.M that another file of the package declares, or this one after
// its use: m.Run() is noted each time, and the dry run says it ran twice
// (R). The package's TestMain takes a *testing.M, however the file spells
// it: go test calls it with one.
func TestRanWithAliasElsewhere(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a test")
	}
	main := "func TestMain(m *M) {\n\t_ = m.Run()\n\tos.Exit(m.Run())\n}\n\nfunc TestA(t *testing.T) {}\n"
	for name, files := range map[string]map[string]string{
		"in another file": {
			"p/main_test.go": "package p\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\n" + main,
			"p/m_test.go":    "package p\n\nimport \"testing\"\n\ntype M = testing.M\n",
		},
		"after its use": {
			"p/main_test.go": "package p\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\n" + main + "\ntype M = testing.M\n",
		},
	} {
		for f, src := range files {
			if out := instrumentTest(t, src).Out; out != nil {
				files[f] = string(out)
			}
		}
		out, notes, _, err := goTest(t, files, false)
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		if n := strings.Count(notes, rtsrc.RanMark+" 0\n"); n != 2 {
			t.Errorf("%s: m.Run() noted %d times, want 2:\n%s", name, n, files["p/main_test.go"])
		}
		out, _, records, err := goTest(t, files, true)
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		if !strings.Contains("\n"+records, "\nR\n") {
			t.Errorf("%s: the dry run's records do not say m.Run() ran twice:\n%s", name, records)
		}
	}
}

// TestBodiesAndUses: the bodies of the tests, benchmarks, fuzz targets and
// examples by name, and the names of those the file uses beyond their
// declarations (a test that calls a benchmark, a test given to t.Run).
func TestBodiesAndUses(t *testing.T) {
	src := "package p\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tBenchmarkHelper(nil)\n\tt.Run(\"x\", TestOther)\n}\n\nfunc TestOther(t *testing.T) {}\n\nfunc BenchmarkHelper(b *testing.B) {}\n\nfunc BenchmarkUnused(b *testing.B) {}\n\nfunc Example() {}\n\nfunc helper() { _ = Testing }\n\nvar Testing int\n"
	res := instrumentTest(t, src)
	if strings.Join(res.Uses, ",") != "BenchmarkHelper,TestOther" {
		t.Errorf("uses %v", res.Uses)
	}
	if got := slices.Sorted(maps.Keys(res.Bodies)); strings.Join(got, ",") != "BenchmarkHelper,BenchmarkUnused,Example,TestF,TestOther" {
		t.Errorf("bodies %v", got)
	}
	edited := instrumentTest(t, strings.Replace(src, "BenchmarkHelper(b *testing.B) {}", "BenchmarkHelper(b *testing.B) { b.Skip() }", 1))
	if edited.Bodies["BenchmarkHelper"] == res.Bodies["BenchmarkHelper"] || edited.Bodies["BenchmarkUnused"] != res.Bodies["BenchmarkUnused"] {
		t.Errorf("bodies after an edit of BenchmarkHelper: %v, were %v", edited.Bodies, res.Bodies)
	}
	if res.Linkname {
		t.Error("a file without //go:linkname has one")
	}
}

// TestUsesHiddenByLocals: a name the file declares in a function (a
// variable, a parameter, a type, a range variable, a label) hides the
// package's test or benchmark of the name: no use of it. A name of another
// file, of the file's top level, or after a package's name is one.
func TestUsesHiddenByLocals(t *testing.T) {
	src := `package p

import (
	"testing"

	q "example.com/q"
)

func TestF(t *testing.T) {
	BenchmarkLocal := 0
	_ = BenchmarkLocal
	type TestType int
	var _ TestType
	for TestRange := range 3 {
		_ = TestRange
	}
TestLabel:
	for {
		break TestLabel
	}
	param(0)
	BenchmarkOther(nil)
	TestTop(t)
	_ = TestVar
	q.TestExported(t)
}

func param(BenchmarkParam int) { _ = BenchmarkParam }

func TestTop(t *testing.T) {}

var TestVar = 1
`
	res := instrumentTest(t, src)
	if got := strings.Join(res.Uses, ","); got != "BenchmarkOther,TestExported,TestTop,TestVar" {
		t.Errorf("uses %s", got)
	}
}

// TestLinkname: a //go:linkname in a test file, which can bind a name to
// any of the package's bodies, is flagged.
func TestLinkname(t *testing.T) {
	src := "package p\n\nimport (\n\t\"testing\"\n\t_ \"unsafe\"\n)\n\n//go:linkname callHelper example.com/p.BenchmarkHelper\nfunc callHelper(*testing.B)\n\nfunc TestF(t *testing.T) { callHelper(nil) }\n"
	if res := instrumentTest(t, src); !res.Linkname || len(res.Uses) != 0 {
		t.Errorf("linkname %v, uses %v", res.Linkname, res.Uses)
	}
}

// TestRecoverInParenthesizedSubtest: a literal given to t.Run in
// parentheses is a subtest's function as a bare one is.
func TestRecoverInParenthesizedSubtest(t *testing.T) {
	res := instrumentTest(t, "package p\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {\n\tt.Run(\"s\", (func(u *testing.T) {}))\n\tt.Run(\"r\", ((func(v *testing.T) {})))\n}\n")
	for _, name := range []string{"u", "v"} {
		if want := "{_gmrt.Enter(" + name + "); defer _gmrt.Recover(" + name + ", _gmrt.Runner()); }"; !strings.Contains(string(res.Out), want) {
			t.Errorf("no %q in\n%s", want, res.Out)
		}
	}
}

// TestRunUnseen: m.Run() called where the file does not show it (through an
// interface, a struct that embeds the *testing.M), besides a call it shows:
// the file calls Unseen, the runtime notes a call Ran did not see (RanMark
// -1: the mutant run is then not whole), and the dry run's records say
// m.Run() ran more than once (R).
func TestRunUnseen(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a test")
	}
	for name, first := range map[string]string{
		"interface": "var x interface{ Run() int } = m\n\t_ = x.Run()",
		"embedded":  "s := struct{ *testing.M }{m}\n\t_ = s.Run()",
	} {
		src := "package p\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\t" + first + "\n\tos.Exit(m.Run())\n}\n\nfunc TestA(t *testing.T) {}\n"
		files := map[string]string{"p/p_test.go": string(instrumentTest(t, src).Out)}
		out, notes, _, err := goTest(t, files, false)
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		if n := strings.Count(notes, rtsrc.RanMark+" "); n != 1 || !strings.Contains(notes, rtsrc.UnseenMark+"\n") {
			t.Errorf("%s: m.Run() noted %d times (want 1) and unseen mark:\n%s", name, n, notes)
		}
		out, _, records, err := goTest(t, files, true)
		if err != nil || !strings.Contains("\n"+records, "\nR\n") {
			t.Errorf("%s: %v, the dry run's records do not say m.Run() ran twice:\n%s\n%s", name, err, out, records)
		}
	}
	// One call, seen: noted once, no R; a TestMain that does not name its
	// *testing.M gets a name, for Main (the test log).
	src := "package p\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(_ *testing.M) {}\n\nfunc TestA(t *testing.T) { _ = os.Args }\n"
	if out := string(instrumentTest(t, src).Out); !strings.Contains(out, "func TestMain(_gmt *testing.M) {_gmrt.Main(_gmt, _gmrt.Driver()); defer _gmrt.Flush(_gmrt.Driver()); }") {
		t.Errorf("TestMain(_ *testing.M):\n%s", out)
	}
	files := map[string]string{"p/p_test.go": string(instrumentTest(t, "package p\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) { os.Exit(m.Run()) }\n\nfunc TestA(t *testing.T) {}\n").Out)}
	if out, notes, _, err := goTest(t, files, false); err != nil || strings.Count(notes, rtsrc.RanMark+" ") != 1 {
		t.Errorf("one call: %v, noted\n%s\n%s", err, notes, out)
	}
	if out, _, records, err := goTest(t, files, true); err != nil || strings.Contains("\n"+records, "\nR\n") {
		t.Errorf("one call: %v, records\n%s\n%s", err, records, out)
	}
}

// TestUnseenRunRaceFree: m.Run() running through an interface while
// TestMain exits, under -race: the runtime does not read testing.M's own
// count of the calls, which testing writes as Run starts (the read raced
// with it, and the race detector failed the binary with exit 66).
func TestUnseenRunRaceFree(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a test")
	}
	src := "package p\n\nimport (\n\t\"os\"\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestMain(m *testing.M) {\n\tvar it interface{ Run() int } = m\n\tgo it.Run()\n\ttime.Sleep(100 * time.Millisecond)\n\tos.Exit(0)\n}\n\nfunc TestA(t *testing.T) {}\n"
	files := map[string]string{"p/p_test.go": string(instrumentTest(t, src).Out)}
	for _, dry := range []bool{false, true} {
		if out, _, _, err := goTest(t, files, dry, "-race"); err != nil || strings.Contains(out, "DATA RACE") {
			t.Errorf("dry run %v: %v\n%s", dry, err, out)
		}
	}
}

// TestWrapsWithoutTypeNames: the wrappers of os.Exit and m.Run in the call
// of a defer statement name no type, which the file can declare for itself
// (type int = string, int := 0); os.Exit of a dot import (Exit(m.Run())) is
// wrapped too: the records are final, and m.Run() is noted.
func TestWrapsWithoutTypeNames(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a test")
	}
	for name, main := range map[string]string{
		"type int":     "import (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\ttype int = string\n\tdefer os.Exit(0)\n\tdefer (*testing.M).Run(m)\n}\n",
		"variable int": "import (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\tint := 0\n\t_ = int\n\tdefer os.Exit(0)\n\tdefer m.Run()\n}\n",
		"dot import":   "import (\n\t. \"os\"\n\t\"testing\"\n)\n\ntype S struct{ Exit int }\n\nfunc TestMain(m *testing.M) {\n\t_ = S{Exit: 1}\n\tExit(m.Run())\n}\n",
	} {
		src := "package p\n\n" + main + "\nfunc TestA(t *testing.T) {}\n\nfunc Example() {\n\t// Output:\n}\n"
		files := map[string]string{"p/p_test.go": string(instrumentTest(t, src).Out)}
		out, notes, _, err := goTest(t, files, false)
		if err != nil {
			t.Errorf("%s: %v\n%s\n%s", name, err, out, files["p/p_test.go"])
			continue
		}
		if !strings.Contains(notes, rtsrc.RanMark+" 0\n") || !strings.Contains(notes, rtsrc.EndMark+" ") {
			t.Errorf("%s: noted\n%s", name, notes)
		}
		out, _, records, err := goTest(t, files, true)
		if err != nil || strings.Contains("\n"+records, "\nP\n") {
			t.Errorf("%s: %v, provisional records:\n%s\n%s", name, err, out, records)
		}
	}
}

// TestMainCalledAsAFunction: TestMain called by the tests' code
// (TestMain(nil)) returns with the binary going on: the deferred Flush
// writes nothing then, only as TestMain returns to the binary's main
// (Driver). Before, the inner return wrote the dry run's records final,
// before any test ran (every mutant not reached), and a mutant run's end.
func TestMainCalledAsAFunction(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a test")
	}
	for name, end := range map[string]string{"exits": "os.Exit(m.Run())", "returns": "m.Run()"} {
		src := "package p\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\tif m == nil {\n\t\treturn\n\t}\n\t_ = os.Args\n\tTestMain(nil)\n\t" + end + "\n}\n\nfunc TestA(t *testing.T) { F() }\n"
		files := map[string]string{
			"p/p.go":      string(instrumentSrc(t, "package p\n\nfunc F() int { return 1 + 1 }\n", nil).Out),
			"p/p_test.go": string(instrumentTest(t, src).Out),
		}
		out, _, records, err := goTest(t, files, true)
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		if _, a, _ := strings.Cut(records, "T TestA\n"); !strings.HasPrefix(a, "S ") || strings.Contains("\n"+records, "\nP\n") {
			t.Errorf("%s: TestA reached nothing, or the records are provisional:\n%s", name, records)
		}
		out, notes, _, err := goTest(t, files, false)
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		if strings.Count(notes, rtsrc.EndMark+" ") != 1 || !strings.Contains(notes, rtsrc.RanMark+" 0\n"+rtsrc.EndMark+" ") {
			t.Errorf("%s: noted\n%s", name, notes)
		}
	}
}

// TestPackageNamedExit: a package named Exit, with os imported with a dot,
// or a label named Exit: only a call of Exit is os.Exit's, not the package
// clause, which the instrumentation took for a value of os.Exit and wrapped
// before what it had written (a panic out of range: the insertions must be
// in order after the package clause, Ordered in
// spec/GomutatorSpec/Impossible.lean).
func TestPackageNamedExit(t *testing.T) {
	src := "package Exit\n\nimport (\n\t. \"os\"\n\t\"testing\"\n)\n\nfunc TestF(t *testing.T) {\n\t_ = Args\nExit:\n\tfor {\n\t\tbreak Exit\n\t}\n\tif len(Args) < 0 {\n\t\tExit(1)\n\t}\n}\n"
	out := string(instrumentTest(t, src).Out)
	if !strings.HasPrefix(out, "package Exit; import _gmrt ") || strings.Count(out, "Exit(") != 1 || !strings.Contains(out, "Exit(_gmrt.Exiting(1))") || !strings.Contains(out, "break Exit\n") {
		t.Errorf("output:\n%s", out)
	}
	if testing.Short() {
		t.Skip("builds a test")
	}
	if got, _, _, err := goTest(t, map[string]string{"p/p.go": "package Exit\n", "p/p_test.go": out}, false); err != nil {
		t.Errorf("%v\n%s", err, got)
	}
}

// TestMainTakingT: TestMain(t *testing.T), or of an alias of testing.T, is
// a test for go test (cmd/go/internal/load: a TestMain that takes *T or
// *x.T), not the package's TestMain: it gets Enter, not Flush, which wrote
// the records final when it ended and lost what the tests after it reached.
// The package gets a TestMain of its own, in the external test package
// (two in one package would clash).
func TestMainTakingT(t *testing.T) {
	for _, src := range []string{
		"package p\n\nimport \"testing\"\n\nfunc TestMain(t *testing.T) {}\n\nfunc TestZ(t *testing.T) { F() }\n",
		"package p\n\nimport \"testing\"\n\ntype T = testing.T\n\nfunc TestMain(t *T) {}\n\nfunc TestZ(t *T) { F() }\n",
	} {
		res := instrumentTest(t, src)
		out := string(res.Out)
		var names []string
		for _, tf := range res.Tests {
			names = append(names, tf.Name)
		}
		if res.HasTestMain || strings.Contains(out, "Flush") || !strings.Contains(out, "TestMain(t *") || strings.Count(out, ".Enter(t)") != 2 || strings.Join(names, ",") != "TestMain,TestZ" {
			t.Errorf("TestMain %v, tests %v:\n%s", res.HasTestMain, names, out)
		}
		if testing.Short() {
			continue
		}
		files := map[string]string{
			"p/p.go":      string(instrumentSrc(t, "package p\n\nfunc F() int { return 1 + 1 }\n", nil).Out),
			"p/p_test.go": out,
		}
		if !res.HasTestMain {
			files["p/zz_main_test.go"] = string(GeneratedTestMain("p_test", rtImport, nil))
		}
		got, _, records, err := goTest(t, files, true)
		if err != nil {
			t.Fatalf("%v\n%s", err, got)
		}
		if _, z, _ := strings.Cut(records, "T TestZ\n"); !strings.HasPrefix(z, "S ") {
			t.Errorf("TestZ reached nothing:\n%s", records)
		}
	}
}

// TestHiddenAlias: a declaration in a function hides the file's alias of
// testing.T (type TT = Other), or the T of a dot import (type T = Other):
// a parameter of that type is no *testing.T, and gets no Enter, which would
// call its Name.
func TestHiddenAlias(t *testing.T) {
	other := "type Other int\n\nvar calls int\n\nfunc (*Other) Name() string { calls++; return \"\" }\n\n"
	for _, src := range []string{
		"package p\n\nimport \"testing\"\n\ntype TT = testing.T\n\n" + other + "func helper(t *TT) {}\n\n" +
			"func TestZ(t *testing.T) {\n\thelper(t)\n\ttype TT = Other\n\tf := func(v *TT) {}\n\tf(new(TT))\n\tif calls != 0 {\n\t\tt.Fatal(\"Name called\", calls)\n\t}\n}\n",
		"package p\n\nimport . \"testing\"\n\n" + other +
			"func TestZ(t *T) {\n\ttype T = Other\n\tf := func(v *T) {}\n\tf(new(T))\n\tif calls != 0 {\n\t\tt.Fatal(\"Name called\", calls)\n\t}\n}\n",
	} {
		out := string(instrumentTest(t, src).Out)
		if strings.Contains(out, ".Enter(v)") || !strings.Contains(out, ".Enter(t)") {
			t.Errorf("Enter:\n%s", out)
		}
		if testing.Short() {
			continue
		}
		got, _, _, err := goTest(t, map[string]string{"p/p_test.go": out, "p/zz_main_test.go": string(GeneratedTestMain("p", rtImport, nil))}, true)
		if err != nil {
			t.Errorf("%v\n%s", err, got)
		}
	}
}

// TestTestFileNotFirst: a test file the engine parses after others, into
// the same file set (its positions do not start at 1), is read as one that
// comes first: the declarations a name refers to are those of the file
// given, at its own offsets (m2 := m, then m2.Run()).
func TestTestFileNotFirst(t *testing.T) {
	src := "package p\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\tm2 := m\n\tos.Exit(m2.Run())\n}\n"
	fset := token.NewFileSet()
	if _, err := parser.ParseFile(fset, "p/a_test.go", "package p\n\nvar padding = 1\n", 0); err != nil {
		t.Fatal(err)
	}
	f, err := parser.ParseFile(fset, "p/p_test.go", src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	out := string(InstrumentTestFile(fset, "p/p_test.go", []byte(src), f, rtImport, nil).Out)
	if !strings.Contains(out, "_gmrt.Ran(m2.Run())") {
		t.Errorf("m2.Run() not wrapped:\n%s", out)
	}
}

// TestLinknameDirectiveExact: //go:linkname matches on a line with only
// leading spaces/tabs and followed by an ASCII space (matching Go's compiler),
// never //go:linknamespace, tab after keyword, after code, or split by CR.
func TestLinknameDirectiveExact(t *testing.T) {
	for _, c := range []struct {
		name, src string
		want      bool
	}{
		{"exact", "package p\n//go:linkname f g\nfunc f()\n", true},
		{"indented spaces", "package p\n  //go:linkname f g\nfunc f()\n", true},
		{"indented tab", "package p\n\t//go:linkname f g\nfunc f()\n", true},
		{"leading CR and spaces", "package p\n\r  //go:linkname f g\nfunc f()\n", true},
		{"leading UTF-8 BOM", "\xef\xbb\xbf//go:linkname f g\npackage p\nfunc f()\n", true},
		{"tab after keyword", "package p\n//go:linkname\tf g\nfunc f()\n", false},
		{"linknamespace", "package p\n//go:linknamespace foo\nfunc f()\n", false},
		{"after code", "package p\nvar x = 1 //go:linkname f g\nfunc f()\n", false},
		{"interior CR", "package p\n//go:link\rname f g\nfunc f()\n", false},
	} {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "p/p.go", c.src, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := HasLinknameDirective(f, []byte(c.src), fset); got != c.want {
			t.Errorf("%s: HasLinknameDirective=%v, want %v", c.name, got, c.want)
		}
	}
}

// TestHidesRunEdgeCases: hidesRun catches bodyless functions taking *testing.M,
// multiple imports of "testing", testing.Main, and non-test files calling
// testing.MainStart/Main.
func TestHidesRunEdgeCases(t *testing.T) {
	for _, c := range []struct {
		name, src string
	}{
		{"bodyless func", `package p
import (
	"os"
	"testing"
)
func pass(*testing.M) int
func TestMain(m *testing.M) { os.Exit(pass(m)) }
`},
		{"multiple testing imports", `package p
import (
	"os"
	tt "testing"
	qq "testing"
)
var _ = qq.Short
func TestMain(m *qq.M) {
	_ = tt.MainStart(nil, nil, nil, nil)
	os.Exit(m.Run())
}
`},
		{"testing.Main", `package p
import "testing"
func helper() { testing.Main(nil, nil, nil, nil) }
`},
	} {
		res := instrumentTest(t, c.src)
		if !res.HidesRun {
			t.Errorf("%s: HidesRun=false, want true", c.name)
		}
	}
	nonTest := `package p
import "testing"
func Drive() *testing.M { return testing.MainStart(nil, nil, nil, nil) }
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p/drive.go", nonTest, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	if !HasTestingMainStart(f) {
		t.Error("HasTestingMainStart=false for normal file calling testing.MainStart")
	}
}

// TestIsMAliasChainLinear: long alias chains in TestMain stay linear in time.
func TestIsMAliasChainLinear(t *testing.T) {
	var b strings.Builder
	b.WriteString("package p\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\tq0 := 1\n")
	for i := 1; i <= 2048; i++ {
		b.WriteString("\tq" + strconv.Itoa(i) + " := q" + strconv.Itoa(i-1) + "\n")
	}
	b.WriteString("\t_ = q2048\n\tos.Exit(m.Run())\n}\n")
	start := time.Now()
	res := instrumentTest(t, b.String())
	if dt := time.Since(start); dt > 2*time.Second {
		t.Errorf("InstrumentTestFile took %v on 2048-step alias chain", dt)
	}
	if res.HidesRun {
		t.Error("HidesRun=true on unrelated integer alias chain")
	}
}
