package instrument

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestUnionOfConstraints: a union's term can be a constraint of its own
// (Floats | ~int): its types count, so a float in it keeps the type
// parameter's sites from being weak (-0.0 == 0.0).
func TestUnionOfConstraints(t *testing.T) {
	res := instrumentSrc(t, `package p

type Floats interface{ ~float64 }

type Ints interface{ ~int }

type N interface {
	Floats | ~int
	~float64 | ~int
}

type I interface {
	Ints | ~int8
	~int | ~int8
}

func Neg[T N](a T) T { return -a }

func NegI[T I](a T) T { return -a }
`, nil)
	weak := map[string]bool{}
	for _, m := range res.Mutants {
		if m.Mutator == "UnaryOperator" {
			weak[m.Func] = m.Weak
		}
	}
	if fmt.Sprint(weak) != "map[Neg:false NegI:true]" {
		t.Errorf("weak %v", weak)
	}
}

// TestZeroElementsOfInterfaces: a zero put into an interface field or
// element is not its zero value (nil): S{V: 0} is not S{}, and is emptied;
// S{V: nil} and S{N: 0} are.
func TestZeroElementsOfInterfaces(t *testing.T) {
	got := mutantsOf(instrumentSrc(t, `package p

type S struct {
	N int
	V any
}

func Field() S { return S{V: 0} }

func Positional() S { return S{0, ""} }

func Elem() [1]any { return [1]any{0} }

func Nil() S { return S{V: nil} }

func Int() S { return S{N: 0} }
`, nil))
	var emptied []string
	for k := range got {
		if strings.Contains(k, "|CompositeLiteral|") {
			emptied = append(emptied, strings.Split(k, "|")[0])
		}
	}
	slices.Sort(emptied)
	if fmt.Sprint(emptied) != "[Elem Field Positional]" {
		t.Errorf("emptied %v, want Elem Field Positional", emptied)
	}
}

// TestZeroBeforeWrites: x += y right after var x int is x = y only when
// nothing writes x in between: not when y does, nor a later initializer of
// the same var group.
func TestZeroBeforeWrites(t *testing.T) {
	got := mutantsOf(instrumentSrc(t, `package p

func Rhs() int {
	var x int
	x += func() int { x = 10; return 2 }()
	return x
}

func Group(y int) int {
	var (
		x int
		_ = func() int { x = 10; return 0 }()
	)
	x += y
	return x
}

func Pure(y int) int {
	var (
		x int
		z = 1
	)
	x += y
	return x + z
}
`, nil))
	var assigned []string
	for k := range got {
		if strings.Contains(k, "|AssignmentOperator|") && strings.Contains(k, "|x = ") {
			assigned = append(assigned, strings.Split(k, "|")[0])
		}
	}
	slices.Sort(assigned)
	if fmt.Sprint(assigned) != "[Group Rhs]" {
		t.Errorf("x = y variants in %v, want Group Rhs", assigned)
	}
}

// TestSameOperandsCondition: a && a has no logical variants (the same
// program), but as a condition it is still set to true and to false.
func TestSameOperandsCondition(t *testing.T) {
	got := mutantsOf(instrumentSrc(t, `package p

func G(a bool) int {
	if a && a {
		return 1
	}
	return 2
}
`, nil))
	var ms []string
	for k := range got {
		if !strings.Contains(k, "|FnValue|") && !strings.Contains(k, "|NumberLiteral|") {
			ms = append(ms, k)
		}
	}
	slices.Sort(ms)
	if fmt.Sprint(ms) != "[G|ConditionalExpression|a && a|false G|ConditionalExpression|a && a|true]" {
		t.Errorf("mutants %v", ms)
	}
}

// TestShadowedExitAndRun: an os.Exit or m.Run whose name a declaration of
// the test file hides is not the package's or the *testing.M's: left alone.
func TestShadowedExitAndRun(t *testing.T) {
	res := instrumentTest(t, `package p

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	code := m.Run()
	{
		m := struct{ Run func() int }{func() int { return 0 }}
		_ = m.Run()
	}
	os.Exit(code)
}

func TestShadow(t *testing.T) {
	os := struct{ Exit func(string) }{func(string) {}}
	os.Exit("ok")
}
`)
	out := string(res.Out)
	if n := strings.Count(out, ".Ran("); n != 1 {
		t.Errorf("%d m.Run wrapped, want 1:\n%s", n, out)
	}
	if n := strings.Count(out, ".Exiting("); n != 1 {
		t.Errorf("%d os.Exit wrapped, want 1:\n%s", n, out)
	}
}

// TestMultiValueArgument: strings.TrimPrefix(pair()) passes two values in
// one argument: not mutated (its operands cannot be written one by one).
func TestMultiValueArgument(t *testing.T) {
	got := mutantsOf(instrumentSrc(t, `package p

import "strings"

func pair() (string, string) { return "foobar", "foo" }

func F() string { return strings.TrimPrefix(pair()) }
`, nil))
	for k := range got {
		if strings.Contains(k, "|MethodExpression|") {
			t.Errorf("mutated: %s", k)
		}
	}
}

// TestHiddenPredeclaredNames: a site whose type is written with a
// predeclared name that a declaration hides there is left out; the
// instrumented file compiles.
func TestHiddenPredeclaredNames(t *testing.T) {
	got := mutantsOf(instrumentSrc(t, `package p

func F(x int) int {
	type int = string
	return x + x
}

func G(a, b bool) bool {
	type bool = int
	return a && b
}

func H(x int) int { return x + x }
`, nil))
	var sites []string
	for k := range got {
		if strings.Contains(k, "|ArithmeticOperator|") || strings.Contains(k, "|LogicalOperator|") {
			sites = append(sites, strings.Split(k, "|")[0])
		}
	}
	slices.Sort(sites)
	if fmt.Sprint(slices.Compact(sites)) != "[H]" {
		t.Errorf("operator sites in %v, want H only", sites)
	}
}

// TestNumbersByType: a number literal's variants are those of its type, not
// of how it is written: 100000000 as a float32 is a float (100000001 rounds
// back to it), 1 as a complex128 a complex value (none).
func TestNumbersByType(t *testing.T) {
	got := mutantsOf(instrumentSrc(t, `package p

func F() float32 { return 100000000 }

func G() complex128 { return 1 }

func H() float64 { return 1 }

func I() float64 { return 1000000000000000000000 }
`, nil))
	var ms []string
	for k := range got {
		if strings.Contains(k, "|NumberLiteral|") {
			ms = append(ms, k)
		}
	}
	slices.Sort(ms)
	if fmt.Sprint(ms) != "[H|NumberLiteral|1|0.0 H|NumberLiteral|1|2.0]" {
		t.Errorf("number variants %v", ms)
	}
}

// TestNotNilOfOtherReceiver: inside if a.Err != nil, b.Err is another error
// (the same field of another variable): what is returned beside it is
// mutated; beside a.Err it is not.
func TestNotNilOfOtherReceiver(t *testing.T) {
	got := mutantsOf(instrumentSrc(t, `package p

type Box struct{ Err error }

func Other(a, b Box) (int, error) {
	if a.Err != nil {
		return 7, b.Err
	}
	return 0, nil
}

func Same(a Box) (int, error) {
	if a.Err != nil {
		return 7, a.Err
	}
	return 0, nil
}
`, nil))
	var ms []string
	for k := range got {
		if strings.Contains(k, "|NumberLiteral|7|") {
			ms = append(ms, k)
		}
	}
	slices.Sort(ms)
	if fmt.Sprint(ms) != "[Other|NumberLiteral|7|6 Other|NumberLiteral|7|8]" {
		t.Errorf("variants of 7 %v", ms)
	}
}

// TestContinueInSwitch: a continue inside a switch or select is the loop's:
// it becomes break, which leaves the switch (x++ runs), also in a function's
// final for (the break is not the for's: it still terminates). A break there
// is the switch's: left alone.
func TestContinueInSwitch(t *testing.T) {
	res := instrumentSrc(t, `package p

func Switch(n int) int {
	x := 0
	for i := range n {
		switch i {
		case 0:
			continue
		case 1:
			break
		}
		x++
	}
	return x
}

func Select(c chan int) int {
	x := 0
	for range 3 {
		select {
		case <-c:
			continue
		default:
		}
		x++
	}
	return x
}

func Final(c chan int) int {
	x := 0
	for {
		switch {
		case x > 3:
			return x
		case x == 1:
			continue
		}
		x++
	}
}
`, nil)
	var got []string
	for _, m := range res.Mutants {
		if m.Mutator == "LoopControl" {
			got = append(got, fmt.Sprintf("%s %s->%s", m.Func, m.Original, m.Replacement))
		}
	}
	if want := "[Switch continue->break Select continue->break Final continue->break]"; fmt.Sprint(got) != want {
		t.Errorf("loop control %v, want %s", got, want)
	}
}

// TestRegisterQuotesPath: the file's path is written into the instrumented
// file as a Go string: a quote or a line break in a file name is escaped.
func TestRegisterQuotesPath(t *testing.T) {
	const rel = "p/a\"b\nc.go"
	src := "package p\n\nfunc F(a, b int) int { return a + b }\n"
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rel, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := newInfo()
	pkg, err := (&types.Config{Importer: importer.Default()}).Check("example.com/m/p", fset, []*ast.File{f}, info)
	if err != nil {
		t.Fatal(err)
	}
	res := Instrument(&Package{Fset: fset, Types: pkg, Info: info, Files: []*SourceFile{{Rel: rel, Src: []byte(src), AST: f}}}, &Options{RTImport: rtImport, Module: "example.com/m"})[0]
	if _, err := parser.ParseFile(token.NewFileSet(), "out.go", res.Out, 0); err != nil {
		t.Errorf("instrumented file does not parse: %v\n%s", err, res.Out)
	}
	if !strings.Contains(string(res.Out), ".Register("+strconv.Quote(rel)+", ") {
		t.Errorf("no Register of %q:\n%s", rel, res.Out)
	}
}

// TestCopiesOnTheWayToCaller: a function from which the package's own calls
// reach runtime.Caller (or another reader of the stack) gets no copy: the
// reader sees its frame, by name. The others keep theirs.
func TestCopiesOnTheWayToCaller(t *testing.T) {
	res := instrumentSrc(t, `package p

import (
	"runtime"
	"runtime/debug"
)

type T struct{ n int }

func where() string {
	pc, _, _, _ := runtime.Caller(1)
	return runtime.FuncForPC(pc).Name() + "x"
}

func Name(n int) string { return where() + "y" }

func Outer(n int) string { return Name(n+1) + "z" }

func (t T) Method() string { return Outer(t.n + 1) }

func Stack(n int) int { return len(debug.Stack()) + n }

func Double(x int) int { return x * 2 }
`, nil)
	var withCopy []string
	for _, l := range strings.Split(string(res.Out), "\n") {
		if strings.HasPrefix(l, "func ") && strings.Contains(l, ".Off(") {
			withCopy = append(withCopy, strings.Fields(l)[1])
		}
	}
	if fmt.Sprint(withCopy) != "[Double(x]" {
		t.Errorf("copies of %v, want Double only", withCopy)
	}
}
