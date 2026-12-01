package instrument

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"testing/quick"
)

// TestTypeSetsAsGoTypes: for random constraints (unions with and without ~,
// named types alike underneath, constraints as terms, any, comparable, types
// that are not comparable or not strictly so, intersections), what allBasic
// says a type parameter's types all are is what go/types
// lets generic code do with it: integers take %, numbers -, strings + "x",
// booleans !. allBasic decides which operators a mutant may write and which
// mutants are weak; one it says yes to that Go rejects is a mutant that does
// not compile (or a weak one that is not), one it says no to that Go takes,
// a mutant left out.
func TestTypeSetsAsGoTypes(t *testing.T) {
	terms := []string{"int", "~int", "int8", "~int8", "uint", "float64", "~float64", "complex128",
		"string", "~string", "bool", "~bool", "A", "B", "C", "D", "E", "[]int", "~[]byte", "map[int]int",
		"*int", "struct{ x any }", "struct{ x int }"}
	ops := []struct {
		info types.BasicInfo
		body string
	}{
		{types.IsInteger, "return a % b"},
		{types.IsNumeric, "return a - b"},
		{types.IsString, `return a + "x"`},
		{types.IsBoolean, "return !a"},
	}
	comparables := 0 // samples with comparable whose type set allows an operator
	f := func(seed uint64) bool {
		r := rand.New(rand.NewPCG(seed, 0))
		var b strings.Builder
		b.WriteString("package p\n\ntype A string\ntype B string\ntype C int\ntype D float64\ntype E bool\ntype All interface{ any }\n")
		n := 1 + r.IntN(4)
		for i := range n {
			var elems []string
			for range 1 + r.IntN(2) {
				if r.IntN(5) == 0 {
					elems = append(elems, "comparable")
					continue
				}
				var union []string
				for range 1 + r.IntN(3) {
					switch k := r.IntN(10); {
					case k == 0:
						union = append(union, "All")
					case k == 1 && i > 0:
						union = append(union, fmt.Sprintf("I%d", r.IntN(i)))
					default:
						union = append(union, terms[r.IntN(len(terms))])
					}
				}
				elems = append(elems, strings.Join(union, " | "))
			}
			fmt.Fprintf(&b, "type I%d interface{ %s }\n", i, strings.Join(elems, "; "))
		}
		decls := b.String()
		last := fmt.Sprintf("I%d", n-1)
		check := func(src string) (*types.Package, error) {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "p.go", src, 0)
			if err != nil {
				t.Fatal(err)
			}
			return (&types.Config{}).Check("p", fset, []*ast.File{file}, nil)
		}
		pkg, err := check(decls + "func G[T " + last + "]() {}\n")
		if err != nil {
			return true // overlapping terms, a cycle: not Go
		}
		tp := pkg.Scope().Lookup("G").Type().(*types.Signature).TypeParams().At(0)
		var goSays []bool
		for _, op := range ops {
			sig := "(a, b T) T"
			if op.info != types.IsInteger && op.info != types.IsNumeric {
				sig = "(a T) T"
			}
			_, err := check(decls + "func F[T " + last + "]" + sig + " { " + op.body + " }\n")
			goSays = append(goSays, err == nil)
		}
		if goSays[0] && goSays[1] && goSays[2] && goSays[3] {
			return true // an empty type set: Go takes anything
		}
		if strings.Contains(decls, "comparable") && slices.Contains(goSays, true) {
			comparables++
		}
		for i, op := range ops {
			if got := (typeSets{}).allBasic(tp, op.info); got != goSays[i] {
				t.Logf("%s%s: allBasic(%s) %v, go/types %v", decls, last, op.body, got, goSays[i])
				return false
			}
		}
		return true
	}
	if err := quick.Check(f, quickConfig(t, quick.Config{MaxCount: 300})); err != nil {
		t.Error(err)
	}
	if comparables < 10 {
		t.Errorf("%d constraints with comparable that allow an operator", comparables)
	}
}

// TestComparableConstraints: comparable keeps the strictly comparable terms
// of what it meets (go/types' intersectTermLists): interface{ comparable;
// ~int | ~[]byte } is ~int, whose x + y becomes x - y.
func TestComparableConstraints(t *testing.T) {
	got := mutantsOf(instrumentSrc(t, `package p

type C1 interface {
	comparable
	~int | ~[]byte
}

type C2 interface {
	~map[string]int | ~int
	comparable
}

type Cmp interface{ comparable }

type C3 interface {
	Cmp
	int | []byte | struct{ x any }
}

func Add1[T C1](x, y T) T { return x + y }

func Add2[T C2](x, y T) T { return x + y }

func Add3[T C3](x, y T) T { return x + y }
`, nil))
	for _, fn := range []string{"Add1", "Add2", "Add3"} {
		if want := fn + "|ArithmeticOperator|x + y|x - y"; !got[want] {
			t.Errorf("no %s", want)
		}
	}
}

// TestTypeParameterAliases: type U = T is T: its zero put into a field is
// the field's zero, and its arithmetic is swapped as T's.
func TestTypeParameterAliases(t *testing.T) {
	got := mutantsOf(instrumentSrc(t, `package p

func Zero[T ~int]() T {
	type U = T
	v := struct{ V U }{V: 0}
	return v.V
}

func Elem[T ~int]() [1]T {
	type U = T
	return [1]U{0}
}

func Add[T ~int](x, y T) T {
	type U = T
	var a, b U = x, y
	return a + b
}

type A string

type B string

type JustInt interface {
	A | ~int
	B | ~int
}

func AddInt[T JustInt](x, y T) T { return x + y }

type StringOrInt interface {
	A | ~int
	~string | ~int
}

func AddSome[T StringOrInt](x, y T) T { return x + y }
`, nil))
	for _, want := range []string{"Add|ArithmeticOperator|a + b|a - b", "AddInt|ArithmeticOperator|x + y|x - y"} {
		if !got[want] {
			t.Errorf("no %s", want)
		}
	}
	for k := range got {
		if strings.Contains(k, "|CompositeLiteral|") || strings.HasPrefix(k, "AddSome|ArithmeticOperator|") {
			t.Errorf("made %s", k)
		}
	}
}
