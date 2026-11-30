package instrument

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"sort"
	"strings"
	"testing"
)

// TestTerminalStmts: the statements that must stay terminating are the
// lines marked T: the last statement of a function with results and,
// through blocks, branches, clauses and labels, the last ones inside it.
func TestTerminalStmts(t *testing.T) {
	src := `package p

func A(x int) int {
	x++
	if x > 0 { // T
		x++
		return 1 // T
	} else if x < 0 { // T
		return -1 // T
	} else { // T
		x--
		{ // T
			return 0 // T
		}
	}
}

func B(v any) (n int) {
	switch v.(type) { // T
	case int:
		n++
		return 1 // T
	default:
		return 2 // T
	}
}

func C(c chan int) int {
	select { // T
	case x := <-c:
		return x // T
	}
}

func D() int {
L: // T
	for { // T
		continue L
	}
}

func E() {
	if true {
		return
	}
	_ = func() {
		x := 0
		x++
	}
	_ = func() int {
		x := 0
		switch x { // T
		case 1:
			return 1 // T
		default:
			return 0 // T
		}
	}
}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got, want []int
	for s, terminal := range terminalStmts(f) {
		if terminal {
			got = append(got, fset.Position(s.Pos()).Line)
		}
	}
	for i, line := range strings.Split(src, "\n") {
		if strings.HasSuffix(line, "// T") {
			want = append(want, i+1)
		}
	}
	sort.Ints(got)
	if !slices.Equal(got, want) {
		t.Errorf("terminal statements on lines %v, want %v", got, want)
	}
}

// TestMParam: the name of TestMain's *testing.M, under the name testing is
// imported as; none for other signatures.
func TestMParam(t *testing.T) {
	for _, c := range []struct{ params, testing, want string }{
		{"m *testing.M", "testing", "m"},
		{"mm *tt.M", "tt", "mm"},
		{"m *testing.M", "tt", ""},
		{"*testing.M", "testing", ""},
		{"m testing.M", "testing", ""},
		{"m *testing.T", "testing", ""},
		{"m *M", "testing", ""},
		{"a, b *testing.M", "testing", ""},
		{"", "testing", ""},
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "x_test.go", "package p\n\nfunc TestMain("+c.params+") {}\n", 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := mParam(f.Decls[0].(*ast.FuncDecl).Type, c.testing); got != c.want {
			t.Errorf("TestMain(%s) with testing as %s: %q, want %q", c.params, c.testing, got, c.want)
		}
	}
}
