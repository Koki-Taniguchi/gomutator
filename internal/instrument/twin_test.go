package instrument

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

// A function with mutants gets an uninstrumented copy that keeps the source
// positions of its body; functions whose copy a test could tell apart get
// none.
func TestFastPathCopies(t *testing.T) {
	src := `package p

import "runtime"

type T struct{ n int }

func Add(a, b int) int {
	return a + b
}

func (t *T) Inc(by ...int) {
	t.n += len(by)
}

func Gen[X any](x X, n int) int { return n + 1 }

var g = 1

func Blank(_ int, b int) int { return b + 1 }

func Unnamed(int) int { return g + 1 }

func Recovers(n int) (r int) {
	defer func() { recover() }()
	return n + 1
}

func Caller(n int) int {
	_, _, line, _ := runtime.Caller(1)
	return line + n
}
`
	res := instrumentSrc(t, src, nil)
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p/p.go", res.Out, 0)
	if err != nil {
		t.Fatal(err)
	}
	twins := map[string]*ast.FuncDecl{}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && strings.HasPrefix(fd.Name.Name, "_gmT") {
			twins[fd.Name.Name] = fd
		}
	}
	if len(twins) != 2 {
		t.Fatalf("%d copies, want 2 (Add, Inc):\n%s", len(twins), res.Out)
	}
	out := string(res.Out)
	for _, want := range []string{"return _gmT", "(t, by...); return }"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	lines := map[int]bool{}
	for _, fd := range twins {
		lines[fset.Position(fd.Body.Lbrace).Line] = true
	}
	if !lines[7] || !lines[11] {
		t.Errorf("copies' bodies start on lines %v, want 7 and 11", lines)
	}
}
