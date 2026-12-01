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
// testNames are the identifiers the package's tests use.
func framed(t *testing.T, src string, testsReadFrames bool, testNames ...string) []string {
	names, _ := framedReaching(t, src, testsReadFrames, testNames...)
	return names
}

// framedReaching is framed, with the Package's Reaching.
func framedReaching(t *testing.T, src string, testsReadFrames bool, testNames ...string) (names, reaching []string) {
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
	used := map[string]bool{}
	for _, n := range testNames {
		used[n] = true
	}
	p := &Package{Fset: fset, Types: pkg, Info: info, Files: []*SourceFile{{Rel: "p/p.go", AST: f}}, TestsReadFrames: testsReadFrames, TestNames: used}
	for fn := range framesSeen(p) {
		names = append(names, fn.Name())
	}
	slices.Sort(names)
	return names, p.Reaching
}

// TestFramesThroughValues: a reader of the stack can be reached through any
// function value or interface method: once one may hold a reader (a named
// function or a method referred to as a value, a function literal, a method
// reading the stack, a test of the package), every function that calls one
// (a variable, a field, a parameter, an interface method, reflect) sees
// frames, whatever value it holds at run time; with none, no call through
// one counts.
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
		name, src string
		tests     bool
		want      string
	}{
		{"a literal in a variable", `
var via = func() string {
	pc, _, _, _ := runtime.Caller(1)
	return runtime.FuncForPC(pc).Name()
}
`, false, dynamic},
		{"a literal in a literal", `
var via = func() func() string {
	return func() string {
		pc, _, _, _ := runtime.Caller(1)
		return runtime.FuncForPC(pc).Name()
	}
}()
`, false, dynamic},
		{"a literal a function returns", `
func mk() func() string {
	return func() string {
		pc, _, _, _ := runtime.Caller(1)
		return runtime.FuncForPC(pc).Name()
	}
}

var via = mk()
`, false, "[Arg ByIface Field Name mk]"},
		{"a literal init sets", `
var via func() string

func init() {
	via = func() string {
		pc, _, _, _ := runtime.Caller(1)
		return runtime.FuncForPC(pc).Name()
	}
}
`, false, "[Arg ByIface Field Name init]"},
		{"a method through an interface", `
var via func() string

type L struct{}

func (L) Where() string {
	pc, _, _, _ := runtime.Caller(1)
	return runtime.FuncForPC(pc).Name()
}
`, false, "[Arg ByIface Field Name Where]"},
		{"a method value", `
type L struct{}

func (L) Where() string {
	pc, _, _, _ := runtime.Caller(1)
	return runtime.FuncForPC(pc).Name()
}

var via = L{}.Where
`, false, "[Arg ByIface Field Name Where]"},
		{"reflect", `
func where() string {
	pc, _, _, _ := runtime.Caller(2)
	return runtime.FuncForPC(pc).Name()
}

var via = where

func ByReflect(fn any) string { return reflect.ValueOf(fn).Call(nil)[0].String() }
`, false, "[Arg ByIface ByReflect Field Name where]"},
		{"a test that reads the stack", `
var via func() string
`, true, dynamic},
		{"no reader", `
var via = func() string { return "x" }

type L struct{}

func (L) Where() string { return "x" }
`, false, "[]"},
	} {
		src := "package p\n\nimport (\n\t\"reflect\"\n\t\"runtime\"\n)\n\nvar (\n\t_ = reflect.ValueOf\n\t_ = runtime.NumGoroutine\n)\n" + c.src + calls
		if got := fmt.Sprint(framed(t, src, c.tests)); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// TestFramesThroughTests: a test file that names a function of the package
// from which a reader of the stack is reached may put it into a value (via =
// where) or call it from a function the package calls through one: every
// function that calls one then sees frames, as when a test reads the stack
// itself. Names of other functions do not count.
func TestFramesThroughTests(t *testing.T) {
	const src = `package p

import "runtime"

func where() string {
	pc, _, _, _ := runtime.Caller(1)
	return runtime.FuncForPC(pc).Name()
}

func helper() string { return where() }

func plain() string { return "x" }

var via func() string

func Name(n int) string {
	if n > 0 {
		return via()
	}
	return ""
}

func Arg(g func() string) string { return g() }

func Double(x int) int { return x * 2 }
`
	for _, c := range []struct {
		names []string
		want  string
	}{
		{nil, "[helper where]"},
		{[]string{"where"}, "[Arg Name helper where]"},
		{[]string{"p", "helper"}, "[Arg Name helper where]"},
		{[]string{"plain", "Double", "via", "Name", "Arg", "runtime"}, "[helper where]"},
	} {
		got, reaching := framedReaching(t, src, false, c.names...)
		if fmt.Sprint(got) != c.want {
			t.Errorf("tests naming %v: %s, want %s", c.names, got, c.want)
		}
		// What the names count against, whatever they are.
		if fmt.Sprint(reaching) != "[helper where]" {
			t.Errorf("tests naming %v: reaching %v", c.names, reaching)
		}
	}
}

// TestReadsFrames: whether a file (a test file, which the package's
// instrumentation does not see) refers to a reader of the stack, however
// runtime or runtime/debug is imported.
func TestReadsFrames(t *testing.T) {
	for _, c := range []struct {
		src  string
		want bool
	}{
		{`import "runtime"; func f() { runtime.Caller(0) }`, true},
		{`import rt "runtime"; func f() { rt.Callers(0, nil) }`, true},
		{`import "runtime/debug"; func f() { debug.Stack() }`, true},
		{`import d "runtime/debug"; func f() { d.PrintStack() }`, true},
		{`import . "runtime"; func f() { Stack(nil, false) }`, true},
		{`import "runtime"; var caller = runtime.Caller`, true},
		{`import "runtime"; func f() { runtime.GC() }`, false},
		{`import "runtime/debug"; func f() { debug.SetGCPercent(1) }`, false},
		{`import other "example.com/runtime"; func f() { other.Caller(0) }`, false},
		{`func f() {}`, false},
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "p_test.go", "package p\n\n"+c.src+"\n", 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := ReadsFrames(f); got != c.want {
			t.Errorf("%s: %v, want %v", c.src, got, c.want)
		}
	}
}
