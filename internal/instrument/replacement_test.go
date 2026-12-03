package instrument

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"strconv"
	"strings"
	"testing"
	"time"
)

// replacementSrc has sites whose replacements, written as they are shown,
// would not be the mutants: spaces in a literal, an operator of a nested
// operation that binds less, operands and calls over two lines (the line a
// call is on, at() sees, and those of the code after the site, After's).
const replacementSrc = `package p

import (
	"errors"
	"runtime"
	"strings"
)

var (
	Seen []int
	_    = strings.ToUpper // used without TrimSpace too
	_    = errors.Is       // and without New
)

func at() bool {
	_, _, line, _ := runtime.Caller(1)
	Seen = append(Seen, line)
	return true
}

func Spaces(s string) bool { return (s == "a  b") && (s == "a b") }

func Nested(a, b, c bool) bool { return a && b && c }

func Lines() bool {
	return at() &&
		at()
}

func Trim(s string) string {
	return strings.TrimSpace(
		s,
	)
}

func Not(b bool) bool {
	return !
	b
}

func Empty() []int {
	return []int{
		1,
	}
}

func Minus(x int) int { return x-0 }

func Err(fail bool) (string, error) {
	if fail {
		return "a  b", errors.New("x")
	}
	return "", nil
}

func After() int {
	_, _, line, _ := runtime.Caller(0)
	return line
}
`

// TestReplacementsApply: every mutant whose replacement is code, written
// over its site's source by hand (Line:Col to EndLine:EndCol), builds and
// does what the mutant does when the instrumented program activates it.
func TestReplacementsApply(t *testing.T) {
	if testing.Short() {
		t.Skip("builds programs")
	}
	res := instrumentSrc(t, replacementSrc, nil)
	const main = `package main

import (
	"fmt"

	"example.com/m/p"
)

func main() {
	fmt.Println(p.Spaces("a  b"), p.Spaces("a b"))
	for _, a := range []bool{false, true} {
		for _, b := range []bool{false, true} {
			for _, c := range []bool{false, true} {
				fmt.Print(p.Nested(a, b, c), " ")
			}
		}
	}
	fmt.Println(p.Lines(), p.Seen, p.After())
	fmt.Printf("%q %v %v %v\n", p.Trim(" x "), p.Not(true), p.Empty(), p.Minus(5))
	fmt.Println(p.Err(true))
}
`
	instrumented := buildProgram(t, map[string]string{"p/p.go": string(res.Out), "main.go": main})
	src := []byte(replacementSrc)
	at := func(line, col int) int {
		off := 0
		for range line - 1 {
			off += bytes.IndexByte(src[off:], '\n') + 1
		}
		return off + col - 1
	}
	symbolic := map[string]bool{"CallStatement": true, "AssignmentStatement": true, "BlockStatement": true, "FnValue": true}
	tried := map[string]int{}
	for _, m := range res.Mutants {
		// at's own mutants change which frame it reads, where the
		// instrumented code has frames of its own (a site is a function
		// literal).
		if symbolic[m.Mutator] || m.Func == "at" {
			continue
		}
		tried[m.Func]++
		want, err := instrumented("GOMUTATOR_ACTIVE=p/p.go#" + strconv.Itoa(m.Local))
		if err != nil {
			t.Errorf("%s %s %q: the instrumented program: %v\n%s", m.Func, m.Mutator, m.Replacement, err, want)
			continue
		}
		a, b := at(m.Line, m.Col), at(m.EndLine, m.EndCol)
		mutated := string(src[:a]) + m.Replacement + string(src[b:])
		got, err := buildProgram(t, map[string]string{"p/p.go": mutated, "main.go": main})()
		if err != nil || got != want {
			t.Errorf("%s %s %q written by hand: %q, %v; the mutant: %q", m.Func, m.Mutator, m.Replacement, got, err, want)
		}
	}
	for _, f := range []string{"Spaces", "Nested", "Lines", "Trim", "Not", "Empty", "Minus", "Err"} {
		if tried[f] == 0 {
			t.Errorf("no mutant of %s", f)
		}
	}
}

// TestReplacementsEdgeCases: hand-applying Replacement compiles and matches
// the instrumented mutant for operator precedence, adjacent operator tokens,
// named dynamic types, shadowed true/false, dropped sole uses of imports and
// local variables, negative constant indices, and multiline [...] arrays.
func TestReplacementsEdgeCases(t *testing.T) {
	if testing.Short() {
		t.Skip("builds programs")
	}
	cases := []struct {
		name, src, main string
	}{
		{
			name: "precedence_and_tokens",
			src: `package p

import (
	"runtime"
	"strings"
)

var _ = strings.ToUpper

func BitLeft(a, b, c int) int { return a+b|c }

func BitRight(a, b, c int) int { return a|b<<uint(c) }

func TrimSlice(a, b string) string { return strings.TrimPrefix(a+b, "q")[1:] }

func AdjMinus(a, b int) int { return a+-b }

func AdjPlus(a, b int) int { return a-+b }

func AdjStar(a int, p *int) int { return a**p }

func NegIdx(s []int) int { return s[0] }

func Ellipsis() [2]int {
	return [/*gap
*/...]int{8, 9}
}

func After() int {
	_, _, line, _ := runtime.Caller(0)
	return line
}
`,
			main: `package main

import (
	"fmt"

	"example.com/m/p"
)

func main() {
	x := 2
	fmt.Println(p.BitLeft(1, 2, 4), p.BitRight(1, 2, 1), p.TrimSlice("q", "ab"))
	fmt.Println(p.AdjMinus(5, 3), p.AdjPlus(5, 3), p.AdjStar(6, &x), p.Ellipsis(), p.After())
	func() {
		defer func() {
			if r := recover(); r != nil {
				fmt.Println("panic")
			}
		}()
		fmt.Println(p.NegIdx([]int{42, 7}))
	}()
}
`,
		},
		{
			name: "types_and_shadowed_bool",
			src: `package p

type Count uint16
type Flag bool

const N Count = 3

func Id[T any](v T) T { return v }

func Pick[A, B any](a A, b B) B { return b }

func DynCount() any { return N }

func AnyCount() any { return any(N) }

func InferCount() any { return Id(N) }

func PartialInferCount() any { return Pick[int](0, N) }

func DynFlag(x Flag) any { return x || false }

func DynFlagCmp(x Flag, a, b int) any { return x && (a == b) }

func DynFlagNot(x Flag) any { return x || !true }

func Shadowed(a, b bool) bool {
	true := false
	false := true
	_, _ = true, false
	if a &&
		b {
		return a
	}
	return b
}
`,
			main: `package main

import (
	"fmt"

	"example.com/m/p"
)

func main() {
	fmt.Printf("%T:%v %T:%v %T:%v %T:%v %T:%v %T:%v %T:%v %v %v\n",
		p.DynCount(), p.DynCount(),
		p.AnyCount(), p.AnyCount(),
		p.InferCount(), p.InferCount(),
		p.PartialInferCount(), p.PartialInferCount(),
		p.DynFlag(false), p.DynFlag(false),
		p.DynFlagCmp(true, 1, 1), p.DynFlagCmp(true, 1, 1),
		p.DynFlagNot(false), p.DynFlagNot(false),
		p.Shadowed(true, false), p.Shadowed(true, true))
}
`,
		},
		{
			name: "const_bounds_div_make_and_boundary_op",
			src: `package p

func ArrIdx() int {
	var a [1]int
	a[0] = 9
	return a[0]
}

func DivOne(x int) int { return x / 1 }

func MakeSlice() int { return len(make([]int, 1, 1)) }

func BoundaryUnary(a, b int) int { return a-^-b }
`,
			main: `package main

import (
	"fmt"

	"example.com/m/p"
)

func run(f func() int) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Println("panic")
		}
	}()
	fmt.Println(f())
}

func main() {
	run(p.ArrIdx)
	run(func() int { return p.DivOne(10) })
	run(p.MakeSlice)
	run(func() int { return p.BoundaryUnary(5, 3) })
}
`,
		},
		{
			name: "sole_import_and_local_use",
			src: `package p

import (
	"errors"
	"strings"
)

func SoleTrim(s string) string { return strings.TrimSpace(s) }

func SoleLocal(a bool) bool {
	b := true
	return a && b
}

func AssignedOnlyLocal(a bool) bool {
	b := true
	b = false
	return a && b
}

func SoleErr(fail bool) error {
	e := errors.New("boom")
	if fail {
		return e
	}
	return nil
}
`,
			main: `package main

import (
	"fmt"

	"example.com/m/p"
)

func main() {
	fmt.Printf("%q %v %v %v\n", p.SoleTrim(" x "), p.SoleLocal(true), p.AssignedOnlyLocal(true), p.SoleErr(true))
}
`,
		},
		{
			name: "sole_dot_import_use",
			src: `package p

import . "strings"

func HasA(s string) bool {
	if HasPrefix(s, "a") {
		return true
	}
	return false
}
`,
			main: `package main

import (
	"fmt"

	"example.com/m/p"
)

func main() {
	fmt.Println(p.HasA("abc"), p.HasA("xyz"))
}
`,
		},
		{
			name: "generic_array_redecl_and_dot_field",
			src: `package p

import (
	. "image"
	q "image"
)

func ArrParam[T ~[1]int](x T) int { return x[0] }

func RedeclLocal(a bool) bool {
	b := true
	b, k := false, 1
	_ = k
	return a && b
}

func DotField(x int) bool {
	p := q.Point{X: x}
	_ = p
	if p == Pt(0, 0) {
		return true
	}
	return false
}
`,
			main: `package main

import (
	"fmt"

	"example.com/m/p"
)

func runInt(f func() int) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Println("panic")
		}
	}()
	fmt.Println(f())
}

func main() {
	runInt(func() int { return p.ArrParam([1]int{7}) })
	fmt.Println(p.RedeclLocal(true), p.DotField(0), p.DotField(1))
}
`,
		},
	}
	symbolic := map[string]bool{"CallStatement": true, "AssignmentStatement": true, "BlockStatement": true, "FnValue": true}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := instrumentSrc(t, tc.src, nil)
			instrumented := buildProgram(t, map[string]string{"p/p.go": string(res.Out), "main.go": tc.main})
			src := []byte(tc.src)
			at := func(line, col int) int {
				off := 0
				for range line - 1 {
					off += bytes.IndexByte(src[off:], '\n') + 1
				}
				return off + col - 1
			}
			checked := 0
			for _, m := range res.Mutants {
				if symbolic[m.Mutator] {
					continue
				}
				checked++
				want, err := instrumented("GOMUTATOR_ACTIVE=p/p.go#" + strconv.Itoa(m.Local))
				if err != nil {
					t.Errorf("%s %s %q: instrumented failed: %v\n%s", m.Func, m.Mutator, m.Replacement, err, want)
					continue
				}
				a, b := at(m.Line, m.Col), at(m.EndLine, m.EndCol)
				mutated := string(src[:a]) + m.Replacement + string(src[b:])
				got, err := buildProgram(t, map[string]string{"p/p.go": mutated, "main.go": tc.main})()
				if err != nil || got != want {
					t.Errorf("%s %s %q hand-applied: %q, %v; instrumented: %q", m.Func, m.Mutator, m.Replacement, got, err, want)
				}
			}
			if checked == 0 {
				t.Fatal("no mutants checked")
			}
		})
	}
}

type importerFunc func(path string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) { return f(path) }

// TestUnimportedConstReplacement checks that mutating a typed constant whose
// named type is declared in another package (not imported by the mutated file)
// preserves the exact dynamic type when hand-applied (e.g. (N - 1) / (N + 1)).
func TestUnimportedConstReplacement(t *testing.T) {
	const depSrc = "package dep\n\ntype Count uint16\n"
	const declSrc = "package p\n\nimport \"example.com/m/dep\"\n\nconst N dep.Count = 3\n"
	const xSrc = "package p\n\nfunc Box() any { return any(N) }\n"
	const mainSrc = `package main

import (
	"fmt"

	"example.com/m/p"
)

func main() {
	v := p.Box()
	fmt.Printf("%T:%v\n", v, v)
}
`
	fset := token.NewFileSet()
	depAST, err := parser.ParseFile(fset, "dep/dep.go", depSrc, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	depPkg, err := (&types.Config{Importer: importer.Default()}).Check("example.com/m/dep", fset, []*ast.File{depAST}, nil)
	if err != nil {
		t.Fatal(err)
	}
	declAST, err := parser.ParseFile(fset, "p/decl.go", declSrc, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	xAST, err := parser.ParseFile(fset, "p/x.go", xSrc, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	info := newInfo()
	imp := importerFunc(func(path string) (*types.Package, error) {
		if path == "example.com/m/dep" {
			return depPkg, nil
		}
		return importer.Default().Import(path)
	})
	pPkg, err := (&types.Config{Importer: imp}).Check("example.com/m/p", fset, []*ast.File{declAST, xAST}, info)
	if err != nil {
		t.Fatal(err)
	}
	results, decls, _ := Instrument(&Package{
		Fset:  fset,
		Types: pPkg,
		Info:  info,
		Files: []*SourceFile{
			{Rel: "p/decl.go", Src: []byte(declSrc), AST: declAST},
			{Rel: "p/x.go", Src: []byte(xSrc), AST: xAST},
		},
	}, &Options{RTImport: rtImport, Module: "example.com/m"})
	res := results[1]
	if len(res.Mutants) == 0 {
		t.Fatal("expected mutants in p/x.go")
	}
	instrumented := buildProgram(t, map[string]string{
		"dep/dep.go":     depSrc,
		"p/decl.go":      string(results[0].Out),
		"p/x.go":         string(res.Out),
		"p/" + declsName: string(decls),
		"main.go":        mainSrc,
	})
	src := []byte(xSrc)
	at := func(line, col int) int {
		off := 0
		for range line - 1 {
			off += bytes.IndexByte(src[off:], '\n') + 1
		}
		return off + col - 1
	}
	symbolic := map[string]bool{"CallStatement": true, "AssignmentStatement": true, "BlockStatement": true, "FnValue": true}
	checked := 0
	for _, m := range res.Mutants {
		if symbolic[m.Mutator] {
			continue
		}
		checked++
		want, err := instrumented("GOMUTATOR_ACTIVE=p/x.go#" + strconv.Itoa(m.Local))
		if err != nil {
			t.Fatalf("%s %q instrumented failed: %v\n%s", m.Mutator, m.Replacement, err, want)
		}
		a, b := at(m.Line, m.Col), at(m.EndLine, m.EndCol)
		mutated := string(src[:a]) + m.Replacement + string(src[b:])
		got, err := buildProgram(t, map[string]string{
			"dep/dep.go": depSrc,
			"p/decl.go":  declSrc,
			"p/x.go":     mutated,
			"main.go":    mainSrc,
		})()
		if err != nil || got != want {
			t.Errorf("%s %q hand-applied: %q, %v; instrumented: %q", m.Mutator, m.Replacement, got, err, want)
		}
	}
	if checked < 2 {
		t.Fatalf("expected >= 2 checked mutants, got %d", checked)
	}
}

// TestDropsOnlyUseLinear checks that deep logical chains (both many distinct
// single-use locals and repeated multi-use locals read outside) do not trigger
// quadratic scans in dropsOnlyUse.
func TestDropsOnlyUseLinear(t *testing.T) {
	const n = 96
	t.Run("distinct_locals", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("package p\n\nfunc Chain(x bool) bool {\n")
		for i := range n {
			fmt.Fprintf(&sb, "\ta%d := x\n", i)
		}
		sb.WriteString("\treturn ")
		for i := range n {
			if i > 0 {
				sb.WriteString(" && ")
			}
			fmt.Fprintf(&sb, "a%d", i)
		}
		sb.WriteString("\n}\n")
		start := time.Now()
		res := instrumentSrc(t, sb.String(), nil)
		if len(res.Mutants) == 0 {
			t.Fatal("expected mutants")
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("instrumenting %d-operand chain took %v", n, d)
		}
	})
	t.Run("repeated_multi_use_locals", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("package p\n\nfunc Repeat(x bool) bool {\n\ta, b := x, !x\n\t_, _ = a, b\n\treturn ")
		for i := range n {
			if i > 0 {
				sb.WriteString(" && ")
			}
			if i%2 == 0 {
				sb.WriteString("a")
			} else {
				sb.WriteString("b")
			}
		}
		sb.WriteString("\n}\n")
		start := time.Now()
		res := instrumentSrc(t, sb.String(), nil)
		if len(res.Mutants) == 0 {
			t.Fatal("expected mutants")
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("instrumenting %d-operand repeated-local chain took %v", n, d)
		}
	})
}
