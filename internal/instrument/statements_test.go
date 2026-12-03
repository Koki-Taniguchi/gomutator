package instrument

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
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

// TestIsM: which names the file shows to be a *testing.M: parameters, under
// the name testing is imported as (. for a dot import), or an alias of the
// file; variables declared with the type, or with such a value. Not what it
// does not show: a struct field, an interface, a name of another file.
func TestIsM(t *testing.T) {
	for _, c := range []struct{ params, body, testing, want string }{
		{"m *testing.M", "", "testing", "[m]"},
		{"mm *tt.M", "", "tt", "[mm]"},
		{"m *testing.M", "", "tt", "[]"},
		{"*testing.M", "", "testing", "[]"},
		{"m testing.M", "", "testing", "[]"},
		{"m *testing.T", "", "testing", "[]"},
		{"m *M", "", "testing", "[]"},
		{"m *M", "", ".", "[m]"},
		{"m *testing.M", "", ".", "[]"},
		{"m *Main", "", "testing", "[m]"}, // type Main = testing.M
		{"a, b *testing.M", "", "testing", "[a b]"},
		{"n int, m *testing.M", "", "testing", "[m]"},
		{"", "", "testing", "[]"},
		{"m *testing.M", "m2 := m; var m3 = (m2); var m4 *testing.M; n, m5 := 1, m", "testing", "[m m2 m3 m4 m5]"},
		{"m *testing.M", "m2, ok := any(m).(*testing.M); _ = ok", "testing", "[m]"},
		{"m *testing.M", "var i interface{ Run() int } = m; s := struct{ m *testing.M }{m}; m2 := s.m; m3 := other", "testing", "[m]"},
		{"m *testing.M", "m2 := *m; m3 := &m2", "testing", "[m]"},
	} {
		alias := c.testing + ".M"
		if c.testing == "." {
			alias = "M"
		}
		src := "package p\n\ntype Main = " + alias + "\n\nfunc run(" + c.params + ") { " + c.body + " }\n"
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "x_test.go", src, 0)
		if err != nil {
			t.Fatal(err)
		}
		off := func(p token.Pos) int { return fset.Position(p).Offset }
		pkgs := map[string]bool{}
		if c.testing != "" {
			pkgs[c.testing] = true
		}
		tt := testingTypesOf(f, pkgs, declsOf(f, []byte(src), off), off)
		var got []string
		ast.Inspect(f.Decls[1], func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && tt.decls[off(id.Pos())] != nil && !slices.Contains(got, id.Name) && isM(id, tt) {
				got = append(got, id.Name)
			}
			return true
		})
		if fmt.Sprint(got) != c.want {
			t.Errorf("run(%s) { %s } with testing as %s: %v, want %s", c.params, c.body, c.testing, got, c.want)
		}
	}
}

// TestFits: whether an integer constant is a value of a type.
func TestFits(t *testing.T) {
	big := func(s string) constant.Value { return constant.MakeFromLiteral(s, token.INT, 0) }
	for _, c := range []struct {
		v    string
		t    types.Type
		want bool
	}{
		{"127", types.Typ[types.Int8], true},
		{"128", types.Typ[types.Int8], false},
		{"-128", types.Typ[types.Int8], true},
		{"-129", types.Typ[types.Int8], false},
		{"255", types.Typ[types.Uint8], true},
		{"256", types.Typ[types.Uint8], false},
		{"-1", types.Typ[types.Uint8], false},
		{"32767", types.Typ[types.Int16], true},
		{"32768", types.Typ[types.Int16], false},
		{"65535", types.Typ[types.Uint16], true},
		{"65536", types.Typ[types.Uint16], false},
		{"2147483647", types.Typ[types.Int32], true},
		{"2147483648", types.Typ[types.Int32], false},
		{"4294967295", types.Typ[types.Uint32], true},
		{"4294967296", types.Typ[types.Uint32], false},
		{"9223372036854775807", types.Typ[types.Int], true},
		{"9223372036854775808", types.Typ[types.Int64], false},
		{"18446744073709551615", types.Typ[types.Uint64], true},
		{"18446744073709551616", types.Typ[types.Uint], false},
		{"9223372036854775808", types.Typ[types.UntypedInt], false}, // as int
		{"1", types.Typ[types.Float64], true},
		{"1", types.Typ[types.Complex128], true},
		{"1", types.Typ[types.String], false},
		{"1", types.NewSlice(types.Typ[types.Int]), false},
	} {
		v := big(strings.TrimPrefix(c.v, "-"))
		if strings.HasPrefix(c.v, "-") {
			v = constant.UnaryOp(token.SUB, v, 0)
		}
		if got := fits(v, c.t); got != c.want {
			t.Errorf("fits(%s, %s) = %v, want %v", c.v, c.t, got, c.want)
		}
	}
}

// TestMoreStatementMutators: the other assignment operators, -- and the
// clauses of a select.
func TestMoreStatementMutators(t *testing.T) {
	got := mutantsOf(instrumentSrc(t, `package p

func Ops(x int, c chan int, d chan string) int {
	n := 10
	n -= x
	n *= x
	n /= x
	n--
	select {
	case v := <-c:
		n += v
	case s := <-d:
		n += len(s)
	default:
	}
	return n
}
`, nil))
	for _, k := range []string{
		"Ops|AssignmentOperator|n -= x|n += x",
		"Ops|AssignmentOperator|n *= x|n /= x",
		"Ops|AssignmentOperator|n /= x|n *= x",
		"Ops|UpdateOperator|n--|n++",
		"Ops|BlockStatement|case v := <-c: n += v|case v := <-c:",
		"Ops|BlockStatement|case s := <-d: n += len(s)|case s := <-d:",
	} {
		if !got[k] {
			t.Errorf("no %s", k)
		}
	}
}
