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

// TestUnionWithAnyType: a union's term that restricts nothing (All, an
// interface of any) makes the union any type: its other terms do not
// narrow what an element after it allows (float64 here).
func TestUnionWithAnyType(t *testing.T) {
	res := instrumentSrc(t, `package p

type All interface{ any }

type M interface {
	All | ~int
	~int | ~float64
}

type I interface {
	All | ~int
	~int | ~int8
}

func Neg[T M](a T) T { return -a }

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

// TestNestedUnions: a constraint met again through another one is walked
// once: A_i = L_i | R_i, each of which embeds A_{i-1}, has 2^i paths to A0
// (the type checker itself takes time in 2^i, so i stays small).
func TestNestedUnions(t *testing.T) {
	var b strings.Builder
	b.WriteString("package p\n\ntype A0 interface{ ~int }\n")
	const depth = 14
	for i := 1; i <= depth; i++ {
		fmt.Fprintf(&b, "type L%d interface{ A%d }\ntype R%d interface{ A%d }\ntype A%d interface{ L%d | R%d }\n", i, i-1, i, i-1, i, i, i)
	}
	fmt.Fprintf(&b, "func Neg[T A%d](a T) T { return -a }\n", depth)
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", b.String(), 0)
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := (&types.Config{}).Check("p", fset, []*ast.File{f}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tp := pkg.Scope().Lookup("Neg").Type().(*types.Signature).TypeParams().At(0)
	if !(typeSets{}).allBasic(tp, types.IsInteger) || (typeSets{}).allBasic(tp, types.IsUnsigned) {
		t.Error("not ints only")
	}
	// Walked once, the 3·14+1 interfaces take a few allocations each; by
	// every path, 2^14 visits.
	if n := testing.AllocsPerRun(10, func() { typeSets{}.basicsOf(tp) }); n > 500 {
		t.Errorf("%v allocations", n)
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

// TestZeroElementsOfTypeParameters: a type parameter is no interface: what
// it holds is a value of a type in its set, so a zero put into a field of
// its type is the field's zero value for each of them (S[T]{V: 0} is
// S[T]{}); a field of an interface type in a generic struct is still one.
func TestZeroElementsOfTypeParameters(t *testing.T) {
	got := mutantsOf(instrumentSrc(t, `package p

type S[T ~int | ~float64] struct{ V T }

type P[T any] struct {
	V any
	W T
}

func Param[T ~int | ~float64]() S[T] { return S[T]{V: 0} }

func Strings[T ~string]() [1]T { return [1]T{""} }

func Iface[T any]() P[T] { return P[T]{V: 0} }
`, nil))
	var emptied []string
	for k := range got {
		if strings.Contains(k, "|CompositeLiteral|") {
			emptied = append(emptied, strings.Split(k, "|")[0])
		}
	}
	slices.Sort(emptied)
	if fmt.Sprint(emptied) != "[Iface]" {
		t.Errorf("emptied %v, want Iface", emptied)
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

// TestFileKeyQuoted: the file's path is written into the instrumented
// file as a Go string: a quote or a line break in a file name is escaped.
func TestFileKeyQuoted(t *testing.T) {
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
	results, decls, _ := Instrument(&Package{Fset: fset, Types: pkg, Info: info, Files: []*SourceFile{{Rel: rel, Src: []byte(src), AST: f}}}, &Options{RTImport: rtImport, Module: "example.com/m"})
	for name, out := range map[string][]byte{"out.go": results[0].Out, "decls.go": decls} {
		if _, err := parser.ParseFile(token.NewFileSet(), name, out, 0); err != nil {
			t.Errorf("%s does not parse: %v\n%s", name, err, out)
		}
	}
	if !strings.Contains(string(decls), "rt.File{Key: "+strconv.Quote(rel)+", ") {
		t.Errorf("no variable of the file %q:\n%s", rel, decls)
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

// TestCopiesOnTheWayToCallerByValue: a reader of the stack may be called
// through any function value: every function that calls one (Name through
// via, Field through a field, Arg through a parameter) gets no copy, whether
// the package's files show it holding a reader of theirs or not (one of
// another package's, which a test sets).
func TestCopiesOnTheWayToCallerByValue(t *testing.T) {
	copies := func(src string) string {
		res := instrumentSrc(t, src, nil)
		var withCopy []string
		for _, l := range strings.Split(string(res.Out), "\n") {
			if strings.HasPrefix(l, "func ") && strings.Contains(l, ".Off(") {
				withCopy = append(withCopy, strings.Fields(l)[1])
			}
		}
		return fmt.Sprint(withCopy)
	}
	const funcs = `
type S struct{ f func() string }

func Field(s S, n int) string { return s.f() + "y" }

func Arg(g func() string, n int) string { return g() + "y" }

func Conv(b []byte, n int) string { return string([]byte(string(b))) + "y" }

func Double(x int) int { return x * 2 }
`
	if got := copies(`package p

import "runtime"

func where() string {
	pc, _, _, _ := runtime.Caller(1)
	return runtime.FuncForPC(pc).Name() + "x"
}

var via = where

func Name(n int) string { return via() + "y" }
` + funcs); got != "[Conv(b Double(x]" {
		t.Errorf("a reader as a value: copies of %v, want Conv and Double", got)
	}
	if got := copies(`package p

import "runtime"

var caller = runtime.Caller

func where(n int) string {
	pc, _, _, _ := caller(n)
	return runtime.FuncForPC(pc).Name() + "x"
}
` + funcs); got != "[Conv(b Double(x]" {
		t.Errorf("runtime.Caller as a value: copies of %v, want Conv and Double", got)
	}
	if got := copies(`package p

func where() string { return "x" }

var via = where

func Name(n int) string { return via() + "y" }
` + funcs); got != "[where() Conv(b Double(x]" {
		t.Errorf("no reader of the package: copies of %v, want where, Conv and Double", got)
	}
}

// TestOperandsShownAlike: the operands of (s == "a  b") && (s == "a b")
// show alike (white space collapsed, in the literals too), but they are
// different code: the left one alone and the right one alone are two
// mutants, with two keys.
func TestOperandsShownAlike(t *testing.T) {
	res := instrumentSrc(t, `package p

func F(s string) bool { return (s == "a  b") && (s == "a b") }
`, nil)
	keys := map[string]bool{}
	logical := 0
	for _, m := range res.Mutants {
		if keys[m.Key] {
			t.Errorf("key %s twice (%s -> %q)", m.Key, m.Mutator, m.Replacement)
		}
		keys[m.Key] = true
		if m.Mutator == "LogicalOperator" {
			logical++
		}
	}
	if logical != 3 {
		t.Errorf("%d LogicalOperator mutants, want 3", logical)
	}
	// The two that show alike get their role in the key, under a part no
	// earlier key had: neither the key they shared before numbers (plain),
	// nor the numbered ones of 6824146 (the second "1") or of 9951b27 ("1",
	// "2") name either of them, so that an accepted one is told gone rather
	// than moved to the other operand. Their texts tell them apart too.
	key := func(display string, n ...string) string {
		// the return's operand in F (ast.Inspect's child indices)
		return hashKey(append([]string{"p/p.go", "F", "0.2.0.0", "LogicalOperator", tokenHash([]byte(`(s == "a  b") && (s == "a b")`)), display}, n...)...)
	}
	if !keys[key(`(s == "a b") || (s == "a b")`)] {
		t.Fatal("the swap's key is not as the test makes it")
	}
	alike := `(s == "a b")`
	for _, old := range [][]string{nil, {"1"}, {"2"}} {
		if keys[key(alike, old...)] {
			t.Errorf("an earlier key of the operands alone, %q, names one", old)
		}
	}
	if !keys[key(alike, "alike", "left")] || !keys[key(alike, "alike", "right")] {
		t.Errorf("keys of the operands alone: left %v, right %v", keys[key(alike, "alike", "left")], keys[key(alike, "alike", "right")])
	}
	// Shown alike, apart by their roles; as code, each operand as it is
	// written (the spaces in its literal).
	shown := map[string]bool{}
	for _, m := range res.Mutants {
		shown[m.Shown()+"|"+m.Replacement] = true
	}
	if !shown[`left operand: (s == "a b")|(s == "a  b")`] || !shown[`right operand: (s == "a b")|(s == "a b")`] {
		t.Errorf("shown and replacements %v", shown)
	}
}

// TestCallsAlikeKeys: two calls written alike, which are apart, give the
// operands alone keys and texts of their own; the texts differ where they
// start, so that a report that cuts them (60 bytes in the text one) shows
// them apart.
func TestCallsAlikeKeys(t *testing.T) {
	long := "atAVeryLongNameForAnOperandThatTheTextReportCuts(1234567890)"
	res := instrumentSrc(t, "package p\n\nvar n int\n\nfunc at() bool { n++; return n > 1 }\n\nfunc F() bool { return at() &&\n\tat() }\n\n"+
		"func "+long[:strings.Index(long, "(")]+"(int) bool { return at() }\n\nfunc G() bool { return "+long+" || "+long+" }\n", nil)
	keys, shown := map[string]bool{}, map[string]bool{}
	var cut []string
	for _, m := range res.Mutants {
		if m.Mutator != "LogicalOperator" {
			continue
		}
		if keys[m.Key] {
			t.Errorf("key %s twice", m.Key)
		}
		keys[m.Key], shown[m.Shown()] = true, true
		if m.Func == "G" && strings.HasSuffix(m.Shown(), long) {
			cut = append(cut, m.Shown()[:20])
		}
		if m.Role != "" && strings.Contains(m.Replacement, "operand") {
			t.Errorf("the role in the replacement %q, which is code", m.Replacement)
		}
	}
	if len(keys) != 6 || !shown["left operand: at()"] || !shown["right operand: at()"] {
		t.Errorf("%d keys, texts %v", len(keys), shown)
	}
	if len(cut) != 2 || cut[0] == cut[1] {
		t.Errorf("the long ones as cut: %q", cut)
	}
}

// TestSemicolons: a semicolon written is a token like one a line break
// inserts. switch f(); {} is not switch f() {} (the first matches true, the
// second f()'s value), nor is x := a / (b)() x := a(b)(); a line break for
// a semicolon, or one left out before a ")" or "}", changes nothing.
func TestSemicolons(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"switch f() { case true: }", "switch f(); { case true: }", false},
		{"x := a\n(b)()", "x := a(b)()", false},
		{"a(); b()", "a()\nb()", true},
		{"{ return x }", "{\n\treturn x\n}", true},
		{"{ return x; }", "{ return x }", true},
		{"f(a /* c */)", "f(a)", true},
	} {
		if got := tokenHash([]byte(c.a)) == tokenHash([]byte(c.b)); got != c.same {
			t.Errorf("tokenHash(%q) == tokenHash(%q) is %v", c.a, c.b, got)
		}
	}
	// The operands are not the same: three logical mutants.
	res := instrumentSrc(t, `package p

func flag() bool { return false }

func F() bool {
	return func() bool { switch flag() { case true: return true }; return false }() && func() bool { switch flag(); { case true: return true }; return false }()
}
`, nil)
	if n := mutators(res)["LogicalOperator"]; n != 3 {
		t.Errorf("%d LogicalOperator mutants, want 3", n)
	}
}

// TestCalleeWithComment: the callee in the generated code is its tokens on
// one line, without a comment that would hide the rest of it.
func TestCalleeWithComment(t *testing.T) {
	res := instrumentSrc(t, `package p

import "slices"

func F(v []int) int {
	return slices.Min[ // the slice type
		[]int](v)
}

func G(v []int) int {
	return slices.Min[[]int, // the slice type
		int](v)
}

func H(v []int) int {
	return slices. // the package
			Min(v)
}
`, nil)
	if n := mutators(res)["MethodExpression"]; n != 3 {
		t.Errorf("%d MethodExpression mutants, want 3 (Min -> Max)", n)
	}
}

// TestCallsWrittenAlike: two calls written alike are two calls, which can
// tell where they are (runtime.Caller): && of them keeps the right one
// alone; operands without a call written alike are one value.
func TestCallsWrittenAlike(t *testing.T) {
	res := instrumentSrc(t, `package p

func at() bool { return true }

func F() bool {
	return at() &&
		at()
}

func G(a, b bool) bool { return a && a || b && b }

func H(p *struct{ ok bool }) bool { return p.ok && p.ok }
`, nil)
	n := map[string]int{}
	for _, m := range res.Mutants {
		if m.Mutator == "LogicalOperator" {
			n[m.Func]++
		}
	}
	// G: a && a and b && b are left out, and their || is a || b: a swap
	// and the two operands alone. H: p.ok may panic, so && stays, without
	// the right operand alone.
	if n["F"] != 3 || n["G"] != 3 || n["H"] != 2 {
		t.Errorf("LogicalOperator mutants by function %v, want F 3, G 3, H 2", n)
	}
}

// TestCalleeWithRawString: a raw string with a line break in a callee is
// written on one line in the generated code, which the code after it keeps
// its lines.
func TestCalleeWithRawString(t *testing.T) {
	src := "package p\n\nimport \"slices\"\n\ntype V[T any] []int\n\nfunc F(v []int) int { return slices.Min[V[[len(`x\ny`)]byte]](v) }\n\nfunc Line() {}\n"
	res := instrumentSrc(t, src, nil)
	if n := mutators(res)["MethodExpression"]; n != 1 {
		t.Errorf("%d MethodExpression mutants, want 1", n)
	}
	line := func(s string) int { return strings.Count(s[:strings.Index(s, "func Line()")], "\n") + 1 }
	if got, want := line(string(res.Out)), line(src); got != want {
		t.Errorf("func Line() on line %d, want %d:\n%s", got, want, res.Out)
	}
}

// TestCode: the tokens of generated code on one line, with their values.
func TestCode(t *testing.T) {
	for in, want := range map[string]string{
		"a . b":               "a.b",
		"f[ // c\n int]":      "f[int]",
		"x - -y":              "x- -y",
		"[len(`a\nb`)]byte":   `[len("a\nb")]byte`,
		"[len(`a\r\nb`)]byte": `[len("a\nb")]byte`, // a raw string has no CR
		"[len(`ab`)]byte":     "[len(`ab`)]byte",
		"f(a, b)":             "f(a, b)",
		"map[string]int":      "map[string]int",
	} {
		if got := code([]byte(in)); got != want {
			t.Errorf("code(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestLineDirectives: positions are the file's own (as Git counts lines),
// not those a //line directive gives; a file with one has no copies of its
// functions (the copy's position would come from the directive before it).
func TestLineDirectives(t *testing.T) {
	res := instrumentSrc(t, `package p

//line views.gotpl:100
func F(x int) int {
	return x + 1
}

//line views.gotpl:200:1
func G(x int) int {
//line views.gotpl:10:1
	return x + 1
}
`, nil)
	for _, m := range res.Mutants {
		if m.Mutator != "ArithmeticOperator" {
			continue
		}
		if want := map[string]int{"F": 5, "G": 11}[m.Func]; m.Line != want || m.EndLine != want {
			t.Errorf("%s: lines %d-%d, want %d", m.Func, m.Line, m.EndLine, want)
		}
	}
	for _, sc := range res.Scopes {
		if sc.Line > sc.EndLine {
			t.Errorf("scope %s: lines %d-%d", sc.Name, sc.Line, sc.EndLine)
		}
	}
	if strings.Contains(string(res.Out), "/*line :") {
		t.Errorf("a copy in a file with line directives:\n%s", res.Out)
	}
}
