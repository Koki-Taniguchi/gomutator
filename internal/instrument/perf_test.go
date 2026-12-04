package instrument

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"math"
	"strings"
	"testing"
	"time"
)

// nestedLits returns a package whose function holds depth function
// literals, each called at once inside the one before.
func nestedLits(tb testing.TB, depth int) *Package {
	tb.Helper()
	src := "package p\n\nfunc F() int { return " + strings.Repeat("func() int { return ", depth) + "1" + strings.Repeat(" }()", depth) + " }\n"
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p/p.go", src, parser.SkipObjectResolution)
	if err != nil {
		tb.Fatal(err)
	}
	info := newInfo()
	pkg, err := (&types.Config{Importer: importer.Default()}).Check("example.com/m/p", fset, []*ast.File{f}, info)
	if err != nil {
		tb.Fatal(err)
	}
	return &Package{Fset: fset, Types: pkg, Info: info, Files: []*SourceFile{{Rel: "p/p.go", AST: f}}}
}

// TestFramesSeenLinear: framesSeen walks nested function literals once each,
// not each again inside every literal around it: eight times as deep takes
// about eight times as long (sixty-four, walked again; the margin between
// is for the race detector and a loaded machine).
func TestFramesSeenLinear(t *testing.T) {
	if testing.Short() {
		t.Skip("timing")
	}
	best := func(depth int) time.Duration {
		pkg := nestedLits(t, depth)
		d := time.Duration(math.MaxInt64)
		for range 7 {
			start := time.Now()
			for range 10 {
				framesSeen(pkg)
			}
			d = min(d, time.Since(start))
		}
		return d
	}
	small, large := best(200), best(1600)
	t.Logf("depth 200: %v, depth 1600: %v", small, large)
	if large > 32*max(small, time.Millisecond) {
		t.Error("more than 32 times as long")
	}
}

func BenchmarkFramesSeenNested(b *testing.B) {
	pkg := nestedLits(b, 600)
	for b.Loop() {
		framesSeen(pkg)
	}
}

// wideConstraint returns the type parameter of G[T interface{ C1; C2 }],
// where C1 and C2 both list n defined types of the same underlying type.
func wideConstraint(tb testing.TB, n int) *types.TypeParam {
	tb.Helper()
	var b strings.Builder
	b.WriteString("package p\n\n")
	var names []string
	for i := range n {
		fmt.Fprintf(&b, "type N%d int\n", i)
		names = append(names, fmt.Sprintf("N%d", i))
	}
	u := strings.Join(names, " | ")
	fmt.Fprintf(&b, "type C1 interface{ %s }\ntype C2 interface{ %s }\nfunc G[T interface{ C1; C2 }]() {}\n", u, u)
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", b.String(), 0)
	if err != nil {
		tb.Fatal(err)
	}
	pkg, err := (&types.Config{}).Check("p", fset, []*ast.File{f}, nil)
	if err != nil {
		tb.Fatal(err)
	}
	return pkg.Scope().Lookup("G").Type().(*types.Signature).TypeParams().At(0)
}

// TestTypeSetsOncePerPackage: a constraint's type set is computed once for
// the package, not again at every operator on its type parameter.
func TestTypeSetsOncePerPackage(t *testing.T) {
	tp := wideConstraint(t, 90)
	sets := typeSets{}
	if _, ok := sets.basicsOf(tp); !ok {
		t.Fatal("not basic")
	}
	if n := testing.AllocsPerRun(10, func() { sets.basicsOf(tp) }); n != 0 {
		t.Errorf("%v allocations again", n)
	}
}

// BenchmarkBasicsOfWide: an operator on the type parameter, once the
// package has met its constraint.
func BenchmarkBasicsOfWide(b *testing.B) {
	tp := wideConstraint(b, 90)
	sets := typeSets{}
	b.ReportAllocs()
	for b.Loop() {
		sets.basicsOf(tp)
	}
}

// BenchmarkBasicsOfWideFirst: the first operator on it in the package.
func BenchmarkBasicsOfWideFirst(b *testing.B) {
	tp := wideConstraint(b, 90)
	b.ReportAllocs()
	for b.Loop() {
		typeSets{}.basicsOf(tp)
	}
}

// sharedStructs returns type Nd of a package where N0 is int and each Ni is
// struct{ A, B [0]Ni-1 }: depth types, each holding the one before twice.
func sharedStructs(tb testing.TB, depth int) types.Type {
	tb.Helper()
	var b strings.Builder
	b.WriteString("package p\n\ntype N0 int\n")
	for i := 1; i <= depth; i++ {
		fmt.Fprintf(&b, "type N%d struct{ A, B [0]N%d }\n", i, i-1)
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", b.String(), 0)
	if err != nil {
		tb.Fatal(err)
	}
	pkg, err := (&types.Config{}).Check("p", fset, []*ast.File{f}, nil)
	if err != nil {
		tb.Fatal(err)
	}
	return pkg.Scope().Lookup(fmt.Sprintf("N%d", depth)).Type()
}

// TestStrictLinear: whether a type is strictly comparable is decided once
// per type it holds, not again along every path to it: twice as deep takes
// about twice as long (2^8 times, walked along every path).
func TestStrictLinear(t *testing.T) {
	if testing.Short() {
		t.Skip("timing")
	}
	best := func(depth int) time.Duration {
		typ := sharedStructs(t, depth)
		d := time.Duration(math.MaxInt64)
		for range 7 {
			start := time.Now()
			if !strict(typ) {
				t.Fatal("not strictly comparable")
			}
			d = min(d, time.Since(start))
		}
		return d
	}
	small, large := best(8), best(16)
	t.Logf("depth 8: %v, depth 16: %v", small, large)
	if large > 20*small+100*time.Microsecond {
		t.Error("more than 20 times as long")
	}
}

func BenchmarkStrictShared(b *testing.B) {
	typ := sharedStructs(b, 20)
	for b.Loop() {
		strict(typ)
	}
}
