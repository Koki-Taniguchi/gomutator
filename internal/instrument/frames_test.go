package instrument

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"testing"
)

// framed returns the names of the functions of src whose frames a reader
// of the stack may see (framesSeen): they get no uninstrumented copy.
func framed(t *testing.T, src string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p/p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := newInfo()
	pkg, err := (&types.Config{Importer: importer.Default()}).Check("example.com/m/p", fset, []*ast.File{f}, info)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for fn := range framesSeen(&Package{Fset: fset, Types: pkg, Info: info, Files: []*SourceFile{{Rel: "p/p.go", AST: f}}}) {
		names = append(names, fn.Name())
	}
	slices.Sort(names)
	return names
}

// TestFramesThroughValues: a function that calls a function value or an
// interface method (a variable, a field, a parameter, reflect) may call a
// reader of the stack, whatever the package's files show it holds (a
// function of another package, one a test sets): it sees frames, and so do
// the functions that reach a reader of the package, through a literal, a
// method or a value.
func TestFramesThroughValues(t *testing.T) {
	const calls = `
type S struct{ f func() string }

type W interface{ Where() string }

func Field(s S) string { return s.f() + "y" }

func Arg(g func() string) string { return g() + "y" }

func ByIface(w W) string { return w.Where() + "y" }

func Conv(b []byte) string { return string(b) + "y" }

func Double(x int) int { return x * 2 }

func Name() string { return via() + "y" }
`
	const dynamic = "[Arg ByIface Field Name]"
	for _, c := range []struct {
		name, src, want string
	}{
		{"a literal in a variable", `
var via = func() string {
	pc, _, _, _ := runtime.Caller(1)
	return runtime.FuncForPC(pc).Name()
}
`, dynamic},
		{"a literal in a literal", `
var via = func() func() string {
	return func() string {
		pc, _, _, _ := runtime.Caller(1)
		return runtime.FuncForPC(pc).Name()
	}
}()
`, dynamic},
		{"a literal a function returns", `
func mk() func() string {
	return func() string {
		pc, _, _, _ := runtime.Caller(1)
		return runtime.FuncForPC(pc).Name()
	}
}

var via = mk()
`, "[Arg ByIface Field Name mk]"},
		{"a literal init sets", `
var via func() string

func init() {
	via = func() string {
		pc, _, _, _ := runtime.Caller(1)
		return runtime.FuncForPC(pc).Name()
	}
}
`, "[Arg ByIface Field Name init]"},
		{"a method through an interface", `
var via func() string

type L struct{}

func (L) Where() string {
	pc, _, _, _ := runtime.Caller(1)
	return runtime.FuncForPC(pc).Name()
}
`, "[Arg ByIface Field Name Where]"},
		{"a method value", `
type L struct{}

func (L) Where() string {
	pc, _, _, _ := runtime.Caller(1)
	return runtime.FuncForPC(pc).Name()
}

var via = L{}.Where
`, "[Arg ByIface Field Name Where]"},
		{"reflect", `
func where() string {
	pc, _, _, _ := runtime.Caller(2)
	return runtime.FuncForPC(pc).Name()
}

var via = where

func ByReflect(fn any) string { return reflect.ValueOf(fn).Call(nil)[0].String() }
`, "[Arg ByIface ByReflect Field Name where]"},
		{"no reader", `
var via = func() string { return "x" }

type L struct{}

func (L) Where() string { return "x" }
`, dynamic},
	} {
		src := "package p\n\nimport (\n\t\"reflect\"\n\t\"runtime\"\n)\n\nvar (\n\t_ = reflect.ValueOf\n\t_ = runtime.NumGoroutine\n)\n" + c.src + calls
		if got := fmt.Sprint(framed(t, src)); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// TestFramesRangeOverFunc: ranging over a function iterator calls a function
// value (which may read runtime.Caller): both the caller and its callers get
// no uninstrumented twin copy.
func TestFramesRangeOverFunc(t *testing.T) {
	src := `package p

func Iter(it func(func(int) bool)) int {
	sum := 0
	for v := range it {
		sum += v
	}
	return sum
}

func Outer(it func(func(int) bool)) int {
	return Iter(it) + 1
}

func Slice(xs []int) int {
	sum := 0
	for _, v := range xs {
		sum += v
	}
	return sum
}
`
	if got := fmt.Sprint(framed(t, src)); got != "[Iter Outer]" {
		t.Errorf("framed %s, want [Iter Outer]", got)
	}
}
