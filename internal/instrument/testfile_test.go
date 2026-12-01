package instrument

import (
	"go/ast"
	"go/doc"
	"go/parser"
	"go/token"
	"runtime"
	"strings"
	"testing"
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
		InstrumentTestFile(fset, "p/p_test.go", []byte(src), f, rtImport)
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
	return InstrumentTestFile(fset, "p/p_test.go", []byte(src), f, rtImport)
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
		"func TestA(t *tt.T) {_gmrt.Enter(t); \n" +
		"\t_gmrt.Pause(t); t.Parallel(); _gmrt.Enter(t)\n" +
		"\tt.Run(\"x\", func(u *tt.T) {_gmrt.Enter(u); })\n" +
		"\tt.Run(\"y\", func(_gmt *tt.T) {_gmrt.Enter(_gmt); })\n" +
		"\tt.Run(\"z\", func(_gmt *tt.T) {_gmrt.Enter(_gmt); })\n" +
		"\tt.Cleanup(func() {})\n" +
		"}\n\n" +
		"func TestB(_gmt *tt.T) {_gmrt.Enter(_gmt); }\n\n" +
		"func unnamed(_ int, _gmt *tt.T, _ string) {_gmrt.Enter(_gmt); }\n\n" +
		"func blank(_gmt, _ *tt.T) {_gmrt.Enter(_gmt); }\n\n" +
		"func ExampleA() {_gmrt.EnterName(\"ExampleA\"); }\n\n" +
		"func TestMain(m *tt.M) {defer _gmrt.Flush();  sys.Exit(_gmrt.Exiting(run(1, m))) }\n\n" +
		"func run(n int, m *tt.M) int { if n == 0 { sys.Exit(_gmrt.Exiting(2)) }; return _gmrt.Ran(m.Run()) }\n\n" +
		"func other() { sys.Exit(_gmrt.Exiting(1)) }\n\n" +
		"func deferred(m *tt.M) { defer func(_gmcode int) { sys.Exit(_gmrt.Exiting(_gmcode)) }(_gmrt.Ran(m.Run())); teardown() }\n\n" +
		"func direct(m *tt.M) { sys.Exit(_gmrt.Exiting(_gmrt.Ran(m.Run()))) }\n\n" +
		"func TestHelperProcess(t *tt.T) {_gmrt.Enter(t);  if sys.Getenv(\"X\") != \"\" { sys.Exit(_gmrt.Exiting(0)) } }\n\n" +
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
