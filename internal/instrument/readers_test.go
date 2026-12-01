package instrument

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"testing"
)

// TestQuiet: which initializers only make their values, once mutated too:
// constants, conversions of basic values, len and cap, the index of a map,
// what a function literal does (it does not run); not a call, a receive, nor
// what can panic.
func TestQuiet(t *testing.T) {
	src := `package p

type T struct{ X int }

type S string

var (
	n, d, sh int
	u        uint
	f, g     float64
	s, r     string
	sl       []int
	m        map[string]int
	p        *int
	ch       chan int
	i, j     any
	tt       T
	fn       func() int
)

var (
	constant     = 1 + 2
	conversion   = int64(n)
	named        = S(s)
	notBasic     = T(tt)
	length       = len(s)
	capacity     = cap(sl)
	call         = fn()
	mapIndex     = m["a"]
	sliceIndex   = sl[0]
	slicing      = sl[1:]
	assertion    = i.(int)
	deref        = *p
	receive      = <-ch
	negation     = -n
	byConstant   = n / 2
	byVariable   = n / d
	remainder    = n % d
	floats       = f / g
	shift        = n << 2
	shiftByVar   = n << sh
	times        = n * 2
	timesVar     = n * d
	floatTimes   = f * g
	strings      = s == r
	interfaces   = i == j
	closure      = func() int { return sl[0] }
	literal      = []int{n}
	pointerTypes = []*int{nil}
	nested       = len(sl[1:])
	unsigned     = u / 2
)
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := newInfo()
	if _, err := (&types.Config{Importer: importer.Default()}).Check("p", fset, []*ast.File{f}, info); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"constant": true, "conversion": true, "named": true, "notBasic": false, "length": true, "capacity": true,
		"call": false, "mapIndex": true, "sliceIndex": false, "slicing": false, "assertion": false, "deref": false,
		"receive": false, "negation": true, "byConstant": true, "byVariable": false, "remainder": false, "floats": true,
		"shift": true, "shiftByVar": false, "times": true, "timesVar": false, "floatTimes": true, "strings": true,
		"interfaces": false, "closure": true, "literal": true, "pointerTypes": true, "nested": false, "unsigned": true,
	}
	seen := 0
	for _, d := range f.Decls {
		for _, spec := range d.(*ast.GenDecl).Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok || len(vs.Values) == 0 {
				continue
			}
			name := vs.Names[0].Name
			w, ok := want[name]
			if !ok {
				t.Fatalf("no expectation for %s", name)
			}
			seen++
			if got := quiet(info, typeSets{}, vs.Values); got != w {
				t.Errorf("%s: quiet %v, want %v", name, got, w)
			}
		}
	}
	if seen != len(want) {
		t.Errorf("checked %d of %d", seen, len(want))
	}
	// Several initializers are quiet only if all are.
	var all []ast.Expr
	for _, d := range f.Decls[2:] {
		for _, spec := range d.(*ast.GenDecl).Specs {
			all = append(all, spec.(*ast.ValueSpec).Values...)
		}
	}
	if quiet(info, typeSets{}, all[:2]) != true || quiet(info, typeSets{}, all) != false {
		t.Error("several initializers")
	}
}
