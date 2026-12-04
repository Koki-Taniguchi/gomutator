package instrument

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/scanner"
	"go/token"
	"go/types"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/gomutator/internal/rtsrc"
	"path"
	"sync"
)

const rtImport = "example.com/m/gomutatorrt"

type testImporter struct {
	fset *token.FileSet
	std  types.Importer
	rt   *types.Package
}

func (im *testImporter) Import(path string) (*types.Package, error) {
	if path != rtImport {
		return im.std.Import(path)
	}
	if im.rt != nil {
		return im.rt, nil
	}
	f, err := parser.ParseFile(im.fset, "rt.go", rtsrc.Source(), 0)
	if err != nil {
		return nil, err
	}
	conf := types.Config{Importer: im.std}
	im.rt, err = conf.Check(rtImport, im.fset, []*ast.File{f}, nil)
	return im.rt, err
}

func newInfo() *types.Info {
	return &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Implicits:  map[ast.Node]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
		Scopes:     map[ast.Node]*types.Scope{},
	}
}

// fileDecls has, for the text of an instrumented file, the file of its
// package's variables (Instrument's second result), which a build of the
// text needs beside it, as the package's first file.
var fileDecls sync.Map

// declsName is the name the tests give that file: before the others. The
// file of the call that gives the runtime the system calls (Instrument's
// third result) follows it, as sysName.
const (
	declsName = "0!gomutator.go"
	sysName   = "0!gomutator_sys.go"
)

// withDecls adds to files, a module's by their paths, the files of the
// variables of the instrumented files among them.
func withDecls(files map[string]string) map[string]string {
	for name, text := range files {
		if d, ok := fileDecls.Load(text); ok {
			files[path.Join(path.Dir(name), declsName)] = string(d.([]byte))
		}
	}
	return files
}

// instrumentSrc type-checks src as package p, instruments it and checks that
// the output type-checks too.
func instrumentSrc(t *testing.T, src string, opts *Options) *FileResult {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p/p.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	im := &testImporter{fset: fset, std: importer.Default()}
	info := newInfo()
	conf := types.Config{Importer: im}
	pkg, err := conf.Check("example.com/m/p", fset, []*ast.File{f}, info)
	if err != nil {
		t.Fatal(err)
	}
	if opts == nil {
		opts = &Options{}
	}
	opts.RTImport = rtImport
	if opts.Module == "" {
		opts.Module = "example.com/m"
	}
	results, decls, _ := Instrument(&Package{Fset: fset, Types: pkg, Info: info, Files: []*SourceFile{{Rel: "p/p.go", Src: []byte(src), AST: f}}}, opts)
	res := results[0]
	fileDecls.Store(string(res.Out), decls)

	fset2 := token.NewFileSet()
	f2, err := parser.ParseFile(fset2, "p/p.go", res.Out, 0)
	if err != nil {
		t.Fatalf("instrumented output does not parse: %v\n%s", err, res.Out)
	}
	d2, err := parser.ParseFile(fset2, "p/"+declsName, decls, 0)
	if err != nil {
		t.Fatalf("the file of the variables does not parse: %v\n%s", err, decls)
	}
	im2 := &testImporter{fset: fset2, std: importer.Default()}
	conf2 := types.Config{Importer: im2}
	info2 := newInfo()
	if _, err := conf2.Check("example.com/m/p", fset2, []*ast.File{d2, f2}, info2); err != nil {
		t.Fatalf("instrumented output does not type-check: %v\n%s\n%s", err, decls, res.Out)
	}
	// The names of the universe the output uses are the source's and the
	// ones the instrumentation may add (MayEmit), and a mutant's are those
	// of the declaration it is in: the engine leaves a package as it is when
	// a test file declares, for the package, one the instrumentation may
	// add, and a declaration when one its code uses (Package.Hidden), and
	// has no other to look for. The one other is min for max and max for
	// min, which the mutator leaves out where Hidden has it.
	allowed := map[string]bool{}
	for id, obj := range info.Uses {
		if obj.Parent() == types.Universe {
			allowed[id.Name] = true
		}
	}
	other := map[string]string{"min": "max", "max": "min"}
	for id, obj := range info2.Uses {
		if obj.Parent() == types.Universe && !allowed[id.Name] && !allowed[other[id.Name]] && !MayEmit(id.Name) {
			t.Errorf("the output uses %s of the universe, which the source does not:\n%s", id.Name, res.Out)
		}
	}
	for _, m := range res.Mutants {
		names := map[string]bool{}
		for _, decl := range f.Decls {
			if fset.Position(decl.Pos()).Line <= m.Line && m.Line <= fset.Position(decl.End()).Line {
				ast.Inspect(decl, func(n ast.Node) bool {
					if id, ok := n.(*ast.Ident); ok {
						names[id.Name] = true
					}
					return true
				})
			}
		}
		var sc scanner.Scanner
		sc.Init(token.NewFileSet().AddFile("", -1, len(m.Replacement)), []byte(m.Replacement), nil, 0)
		for {
			_, tok, w := sc.Scan()
			if tok == token.EOF {
				break
			}
			if tok == token.IDENT && types.Universe.Lookup(w) != nil && !names[w] && !names[other[w]] && !MayEmit(w) {
				t.Errorf("the mutant %s at line %d has %s of the universe, which its declaration does not: %s", m.Mutator, m.Line, w, m.Replacement)
			}
		}
	}
	// The uninstrumented copies of the functions follow the line that uses
	// the runtime's import.
	out := string(res.Out)
	use := regexp.MustCompile(`\nvar _ \*_gm\w*rt\.File\n`).FindAllStringIndex(out, -1)
	if use == nil {
		t.Fatalf("no line that uses the runtime's import:\n%s", out)
	}
	end := use[len(use)-1][1]
	want := strings.Count(src, "\n") + 1
	if !strings.HasSuffix(src, "\n") {
		want++ // the line break the file lacks
	}
	if got := strings.Count(out[:end], "\n"); got != want {
		t.Errorf("line count = %d, want %d (lines must be kept)", got, want)
	}
	switched(t, res)
	return res
}

// vCall is a switch over mutants in the instrumented code: V(b, n) checks
// mutants b..b+n-1.
var vCall = regexp.MustCompile(`\.V\((\d+), (\d+)\)`)

// switched checks that the instrumented code checks every mutant it
// reports (but those left out as not compiling): a mutant that no V covers
// cannot be activated.
func switched(t *testing.T, res *FileResult) {
	t.Helper()
	on := map[int]bool{}
	for _, m := range vCall.FindAllStringSubmatch(string(res.Out), -1) {
		b, _ := strconv.Atoi(m[1])
		n, _ := strconv.Atoi(m[2])
		for i := b; i < b+n; i++ {
			on[i] = true
		}
	}
	for _, m := range res.Mutants {
		if !m.CompileError && !on[m.Local] {
			t.Errorf("mutant %d (%s %q -> %q) has no switch in the output", m.Local, m.Mutator, m.Original, m.Replacement)
		}
	}
}

func mutators(res *FileResult) map[string]int {
	m := map[string]int{}
	for _, x := range res.Mutants {
		m[x.Mutator]++
	}
	return m
}

func TestInstrumentCompiles(t *testing.T) {
	src := `package p

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"
)

type Celsius float64

type point struct{ x, y int }

var table = map[string]int{"a": 1}

const limit = 10

func Add(a, b int) int { return a + b }

func Clamp(x, lo, hi int) int {
	if x < lo {
		return lo
	}
	if x > hi && hi >= 0 {
		return hi
	}
	return x
}

func Warm(c Celsius) bool { return c > 20.5 }

func Wait(n int) time.Duration { return time.Duration(n) * time.Second }

func Name(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New("empty")
	}
	if strings.HasPrefix(s, "x") {
		slog.Info("x prefix", "s", s)
	}
	return strings.ToUpper(s) + "!", nil
}

func Sum(xs []int) (total int) {
	for i := 0; i < len(xs); i++ {
		total += xs[i]
	}
	return
}

func Shift(n uint) int64 { return 1 << n }

func Neg(x int, ok bool) int {
	if !ok {
		return -x
	}
	return x % 3
}

func Max(a, b float64) float64 { return math.Max(a, b) }

func Pt(p *point) int {
	if p != nil && p.x > 0 {
		return p.x
	}
	return min(p.y, limit)
}

func Log(err error) {
	if err != nil {
		slog.Error("failed", "err", err)
	}
}

var seen []string

func record(s string) { seen = append(seen, s) }

func Print(s string) {
	fmt.Println(s)
	println(s)
	record(s)
	s += "x"
	_ = s
}

func Generic[T int | float64](a, b T) T { return a + b }

func Recover() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%v", r)
		}
	}()
	return nil
}
`
	res := instrumentSrc(t, src, nil)
	got := mutators(res)
	for _, m := range []string{"ArithmeticOperator", "EqualityOperator", "LogicalOperator", "ConditionalExpression", "UnaryOperator", "BooleanLiteral", "StringLiteral", "MethodExpression", "AssignmentOperator", "FnValue", "BitwiseOperator", "CallStatement"} {
		if got[m] == 0 {
			t.Errorf("no %s mutant: %v\n%s", m, got, res.Out)
		}
	}
	for _, m := range res.Mutants {
		if m.Func == "Log" {
			t.Errorf("logging-only function mutated: %+v", m)
		}
		if m.Mutator == "StringLiteral" && m.Original == `"empty"` {
			t.Errorf("error message mutated: %+v", m)
		}
	}
	keys := map[string]bool{}
	for _, m := range res.Mutants {
		if keys[m.Key] {
			t.Errorf("duplicate key %s", m.Key)
		}
		keys[m.Key] = true
	}
}

func TestKeysArePositionIndependent(t *testing.T) {
	a := `package p

func F(a, b int) int { return a + b }

func G(x int) bool { return x > 0 }
`
	b := `package p

// a comment that moves everything down

func G(x int) bool {
	return x > 0
}

func F(a, b int) int {
	return a + b
}
`
	ra := instrumentSrc(t, a, nil)
	rb := instrumentSrc(t, b, nil)
	ka, kb := map[string]bool{}, map[string]bool{}
	for _, m := range ra.Mutants {
		ka[m.Key] = true
	}
	for _, m := range rb.Mutants {
		kb[m.Key] = true
	}
	if len(ka) == 0 || len(ka) != len(kb) {
		t.Fatalf("mutant counts differ: %d vs %d", len(ka), len(kb))
	}
	for k := range ka {
		if !kb[k] {
			t.Errorf("key %s changed after moving code", k)
		}
	}
	sa, sb := map[string]string{}, map[string]string{}
	for _, s := range ra.Scopes {
		sa[s.Key] = s.Hash
	}
	for _, s := range rb.Scopes {
		sb[s.Key] = s.Hash
	}
	for k, h := range sa {
		if sb[k] != h {
			t.Errorf("scope hash of %s changed with formatting only", k)
		}
	}
}

// TestSitesAt: a position in the instrumented code (of a compiler error)
// names the mutants of the innermost site whose text holds it, past the
// imports added on the package clause's line; outside any site, none.
func TestSitesAt(t *testing.T) {
	res := instrumentSrc(t, "package p\n\nfunc F(a, b, c int) int {\n\treturn a + b*c\n}\n", nil)
	keys := map[string][]string{}
	first := map[string]int{}
	for _, m := range res.Mutants {
		if m.Original == "a + b*c" || m.Original == "b*c" {
			if _, ok := first[m.Original]; !ok {
				first[m.Original] = m.Local
			}
			keys[m.Original] = append(keys[m.Original], m.Key)
		}
	}
	if len(keys) != 2 {
		t.Fatalf("sites %v", keys)
	}
	for orig, want := range keys {
		off := bytes.Index(res.Out, fmt.Appendf(nil, ".V(%d, ", first[orig]))
		line := 1 + bytes.Count(res.Out[:off], []byte{'\n'})
		col := off - bytes.LastIndexByte(res.Out[:off], '\n')
		got := res.SitesAt(line, col)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s at %d:%d: %v, want %v", orig, line, col, got, want)
		}
	}
	if got := res.SitesAt(1, 1); got != nil {
		t.Errorf("the package clause: %v", got)
	}
	if got := res.SitesAt(1000, 1); got != nil {
		t.Errorf("past the end: %v", got)
	}
}

// TestFileEnds: a file without a final line break still gets the
// registration on a line of its own; a site whose type is of a package the
// file does not import gets the import.
func TestFileEnds(t *testing.T) {
	res := instrumentSrc(t, "package p\n\nimport \"net/http\"\n\nfunc F() int64 { return int64(http.DefaultClient.Timeout * 2) }", nil)
	first, _, _ := strings.Cut(string(res.Out), "\n")
	if !strings.Contains(first, ` "time"`) {
		t.Errorf("no import of time on the first line: %s", first)
	}
}

// TestAliasImports: a type the instrumented code writes, of a package the
// file does not import by a name (a dot import, or none), gets an alias
// import, which is all that needs it in each file: a composite literal's, a
// literal's, the zero value FnValue returns, and a constant operand's,
// written on its own (instrumentSrc type-checks the code). A type that
// cannot be written where it is needed (a declaration hides it) leaves
// FnValue out, and the sites of such a type, or with such a constant
// operand.
func TestAliasImports(t *testing.T) {
	for _, c := range []struct{ src, want string }{
		{`import . "net/url"

func Comp() any { return Values{"a": nil} }`, "Comp|CompositeLiteral|Values{\"a\": nil}|Values{}"},
		{`import "net/http"

func Lit(c *http.Client) { c.Timeout = 5 }`, "Lit|NumberLiteral|5|6"},
		{`import . "net/url"

func Zero(u *URL) (URL, error) { return *u, nil }`, "Zero|FnValue|func Zero|return *new(_gmq0.URL), errors.New(\"gomutator\")"},
		{`import "net/http"

func Operand(c *http.Client) bool {
	return c.Timeout > (5 +
		2)
}`, "Operand|EqualityOperator|c.Timeout > (5 + 2)|c.Timeout >= (5 +\n\t\t2)"},
		// An operand of && evaluated late has the type of the result.
		{`import "encoding/asn1"

func Flags(a, b asn1.Flag, n int) asn1.Flag { return a && (b || n > 0) }`, "Flags|LogicalOperator|a && (b || n > 0)|a || (b || n > 0)"},
	} {
		if got := mutantsOf(instrumentSrc(t, "package p\n\n"+c.src+"\n", nil)); !got[c.want] {
			t.Errorf("no %s", c.want)
		}
	}
	got := mutantsOf(instrumentSrc(t, `package p

type kind int

const big kind = 10

type point struct{ x int }

func mk(int) point { return point{} }

func Hidden(point int) (point, error) { return mk(point), nil }

func Dropped(k kind, kind int) bool {
	return k > (big +
		1)
}

func Local(a, b kind) kind {
	kind := 3
	_ = kind
	return a + b + 1
}

func Inline(k kind, kind int) bool { return k > big }
`, nil))
	for k := range got {
		if strings.HasPrefix(k, "Hidden|FnValue|") || strings.HasPrefix(k, "Dropped|EqualityOperator|") ||
			strings.HasPrefix(k, "Local|") && !strings.HasPrefix(k, "Local|FnValue|") {
			t.Errorf("%s: its type cannot be written", k)
		}
	}
	if !got["Local|FnValue|func Local|return 0"] {
		t.Errorf("Local: no FnValue (kind is written before the local kind)")
	}
	if !got["Inline|EqualityOperator|k > big|k >= big"] {
		t.Errorf("Inline: the constant, written inline, needs no type")
	}
}

func TestDisabledSiteIsLeftOut(t *testing.T) {
	src := `package p

func F(a, b int) int { return a + b }
`
	res := instrumentSrc(t, src, nil)
	var key string
	for _, m := range res.Mutants {
		if m.Mutator == "ArithmeticOperator" {
			key = m.Key
		}
	}
	res2 := instrumentSrc(t, src, &Options{Disabled: map[string]bool{key: true}})
	found := false
	for _, m := range res2.Mutants {
		if m.Key == key {
			found = true
			if !m.CompileError || m.Local != -1 {
				t.Errorf("disabled mutant: compile error %v, local %d", m.CompileError, m.Local)
			}
		}
	}
	if !found {
		t.Errorf("disabled mutant missing from results")
	}
	if strings.Contains(string(res2.Out), "_gm0 + _gm1") || strings.Contains(string(res2.Out), "(a) + (b)") {
		t.Errorf("disabled site still instrumented:\n%s", res2.Out)
	}
}

func TestIgnoreComment(t *testing.T) {
	src := `package p

func F(a, b int) int {
	return a + b // gomutator:ignore
}

// gomutator:ignore equivalent
func G(a, b int) int { return a - b }
`
	res := instrumentSrc(t, src, nil)
	for _, m := range res.Mutants {
		if m.Mutator != "FnValue" || m.Func == "G" {
			t.Errorf("ignored code mutated: %+v", m)
		}
	}
}

func TestLogOnlyComputation(t *testing.T) {
	src := `package p

import "log/slog"

func save(x int) bool { return x > 0 }

func Stats(xs []int) {
	n, sum := 0, 0
	for _, x := range xs {
		if x > 10 {
			n++
		}
		sum += x * 2
	}
	slog.Info("stats", "n", n, "sum", sum)
}

func Count(xs []int) int {
	n := 0
	for _, x := range xs {
		if x > 10 {
			n++
		}
	}
	slog.Info("count", "n", n)
	return n
}

func Step(n int) error {
	if err := do(n + 2); err != nil {
		slog.Warn("step failed", "err", err)
	}
	return nil
}

func do(n int) error { return nil }

func Saved(xs []int) {
	n := 0
	for _, x := range xs {
		if save(x) {
			n++
		}
	}
	slog.Info("saved", "n", n)
}
`
	got := map[string]map[string]int{}
	for _, m := range instrumentSrc(t, src, nil).Mutants {
		if got[m.Func] == nil {
			got[m.Func] = map[string]int{}
		}
		got[m.Func][m.Mutator]++
	}
	if len(got["Stats"]) > 0 {
		t.Errorf("Stats only computes what it logs, but is mutated: %v", got["Stats"])
	}
	// The error only gets logged; the call that returns it still is mutated.
	if got["Step"]["ConditionalExpression"] > 0 || got["Step"]["EqualityOperator"] > 0 || got["Step"]["ArithmeticOperator"] == 0 {
		t.Errorf("Step mutants = %v", got["Step"])
	}
	if got["Count"]["UpdateOperator"] == 0 || got["Count"]["EqualityOperator"] == 0 {
		t.Errorf("Count returns its counter, mutants = %v", got["Count"])
	}
	// The condition calls save, which a mutant could skip; the counter only feeds the log.
	if got["Saved"]["ConditionalExpression"] == 0 || got["Saved"]["UpdateOperator"] > 0 {
		t.Errorf("Saved mutants = %v", got["Saved"])
	}
	for _, m := range instrumentSrc(t, src, &Options{AridCallees: []string{"example.com/m/p.save"}}).Mutants {
		if m.Func == "save" {
			t.Errorf("save is logging (--arid-callee), but mutated: %+v", m)
		}
	}
}

func TestTestFile(t *testing.T) {
	src := `package p

import "testing"

func helper(t *testing.T) { t.Helper() }

func TestA(t *testing.T) {
	t.Parallel()
	t.Run("sub", func(t *testing.T) { helper(t) })
}

func ExampleA() {}

func BenchmarkA(b *testing.B) {}

func TestMain(m *testing.M) { m.Run() }
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p/p_test.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	res := InstrumentTestFile(fset, "p/p_test.go", []byte(src), f, rtImport, nil)
	out := string(res.Out)
	for _, want := range []string{"{_gmrt.Enter(t);  t.Helper()", "t.Parallel(); _gmrt.Enter(t)", "_gmrt.EnterName(\"ExampleA\")", "{_gmrt.Main(m, _gmrt.Driver()); defer _gmrt.Flush(_gmrt.Driver());  _gmrt.Ran(m.Run()) }"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if _, err := parser.ParseFile(token.NewFileSet(), "x_test.go", res.Out, 0); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tf := range res.Tests {
		names = append(names, tf.Name)
	}
	if strings.Join(names, ",") != "TestA,ExampleA" || !res.HasTestMain {
		t.Errorf("tests = %v, TestMain = %v", names, res.HasTestMain)
	}
}

func TestEvaluationKept(t *testing.T) {
	src := `package p

import "strings"

func next() string { return "x" }

func ok() bool { return true }

func F(on bool, s string) bool {
	defer strings.ToUpper(next())
	go strings.ToLower(next())
	_ = strings.TrimPrefix(s, next())
	return on && ok()
}

func G(a, b int) int {
	return a +
		b
}

func H(on, x bool) bool { return on && x }

func Marker() {}
`
	res := instrumentSrc(t, src, nil)
	out := string(res.Out)
	for _, kept := range []string{"defer strings.ToUpper(next())", "go strings.ToLower(next())"} {
		if !strings.Contains(out, kept) {
			t.Errorf("deferred or go call wrapped: no %q in\n%s", kept, out)
		}
	}
	// The dropped call returns s before next() is evaluated.
	if !strings.Contains(out, "if _gmk == 2 { return (s) }; _gm1 := next()") {
		t.Errorf("drop variant does not return before the other arguments:\n%s", out)
	}
	weak := map[string]bool{}
	for _, m := range res.Mutants {
		weak[m.Func+" "+m.Mutator+" "+m.Replacement] = m.Weak
	}
	for k, want := range map[string]bool{
		"F LogicalOperator on || ok()":         false, // skips ok()
		"F MethodExpression s":                 false, // skips next()
		"H LogicalOperator on || x":            true,
		"G ArithmeticOperator a - b":           true,
		"F MethodExpression strings.HasSuffix": false,
	} {
		got, ok := weak[k]
		if !ok {
			continue
		}
		if got != want {
			t.Errorf("%s: weak = %v, want %v", k, got, want)
		}
	}
	lines := strings.Split(out, "\n")
	srcLines := strings.Split(src, "\n")
	for i, l := range srcLines {
		if sig, _, ok := strings.Cut(l, "{"); ok && strings.HasPrefix(l, "func ") && !strings.HasPrefix(lines[i], sig) {
			t.Errorf("line %d moved: %q is now %q", i+1, l, lines[i])
		}
	}
}

func TestGeneratedNamesAvoidUserNames(t *testing.T) {
	src := `package p

var _gmF_x = 1

func F(_gmk, _gmrt int) int { return _gmk + _gmrt }
`
	res := instrumentSrc(t, src, nil)
	if !strings.Contains(string(res.Out), "_gm1xk :=") || strings.Contains(string(res.Out), "_gmk :=") {
		t.Errorf("generated names clash with the file's:\n%s", res.Out)
	}
}

// TestVariableReaders: a package-level variable that only its package reads,
// through variables whose initializers only make their values, is local to
// the functions that read them.
func TestVariableReaders(t *testing.T) {
	res := instrumentSrc(t, `package p

var table = map[string]int{"a": 1}

var size = len(table)

var unused = "u"

var hidden = "h"

var Shown = hidden

var get = func(k string) int { return record(table[k]) }

var idx = table["a"]

var conv = int64(size)

var limit = 42

var registered = record(limit)

var list = []int{1}

var first = list[0]

var zero int

var product = 2 * zero

func Get(k string) int { return get(k) }

func Size() int { return size }

func record(n int) int { return n }

func Zed() int { return table["z"] + table["y"] }

func Abc() int { return table["a"] }

var d1 = table["d"]

var d2 = d1 + 1

var d3 = d1 + 2

var d4 = d2 + d3

var _ = table["b"]

var base = 1

var loud = record(base)

var calm = base + 1
`, nil)
	scopes := map[string]Scope{}
	for _, s := range res.Scopes {
		scopes[s.Name] = s
	}
	// Each reader and variable once (d4 is reached twice), sorted; _ is not
	// a variable that is read.
	tbl := scopes["var:table"]
	if !tbl.Local || strings.Join(tbl.Readers, ",") != "p/p.go#Abc,p/p.go#Get,p/p.go#Size,p/p.go#Zed" ||
		strings.Join(tbl.Vars, ",") != "conv,d1,d2,d3,d4,get,idx,size,table" {
		t.Errorf("table: %+v", tbl)
	}
	// One initializer that is not quiet is enough, before a quiet one.
	if b := scopes["var:base"]; b.Local {
		t.Errorf("base: %+v", b)
	}
	// What a call is given, it can keep; an index of a slice can panic, and
	// so can 2 / zero, a mutant of 2 * zero.
	for _, name := range []string{"var:limit", "var:registered", "var:list", "var:first", "var:product"} {
		if sc, ok := scopes[name]; !ok || sc.Local {
			t.Errorf("%s: %+v, found %v", name, sc, ok)
		}
	}
	if u := scopes["var:unused"]; !u.Local || len(u.Readers) != 0 {
		t.Errorf("unused: %+v", u)
	}
	if h := scopes["var:hidden"]; h.Local {
		t.Errorf("a variable read by an exported one is local: %+v", h)
	}
	if f := scopes["Get"]; f.Local || f.Readers != nil {
		t.Errorf("function scope: %+v", f)
	}
}

// TestNoProbesWithoutWeakVariants: a logical site whose right operand has
// side effects, and a call left out whose other argument has, have no weak
// variant: equal values decide nothing, and the dry run gets no infection
// probe for them.
func TestNoProbesWithoutWeakVariants(t *testing.T) {
	res := instrumentSrc(t, `package p

import "strings"

func And(a bool, f func() bool) bool { return a && f() }

func Trim(s string, f func() string) string { return strings.Trim(s, f()) }
`, nil)
	for _, m := range res.Mutants {
		if m.Weak {
			t.Errorf("weak: %s %q -> %q", m.Mutator, m.Original, m.Replacement)
		}
	}
	if strings.Contains(string(res.Out), ".I(") {
		t.Errorf("infection probes:\n%s", res.Out)
	}
}

// TestWeakOnlyWhereEqualityObserves: the dry run decides infection with !=,
// so a site is weak only for types whose == tells apart what a test can:
// not []byte (no ==), not floats (-0.0 == 0.0).
func TestWeakOnlyWhereEqualityObserves(t *testing.T) {
	res := instrumentSrc(t, `package p

import "bytes"

func Clean(b []byte) []byte { return bytes.TrimSpace(b) }

func Neg(x float64) float64 { return -x }

func Less(x, y float64) bool { return x < y }

func Inc(n int) int { return n + 1 }
`, nil)
	weak := map[string]bool{}
	for _, m := range res.Mutants {
		if m.Mutator != "FnValue" {
			disp := m.Display
			if disp == "" {
				disp = m.Replacement
			}
			weak[m.Func+" "+disp] = m.Weak
		}
	}
	for k, want := range map[string]bool{"Clean b": false, "Neg x": false, "Less x <= y": true, "Inc n - 1": true} {
		if got, ok := weak[k]; !ok || got != want {
			t.Errorf("%s: weak %v (found %v), want %v", k, got, ok, want)
		}
	}
}

// TestIgnoreDirectiveInDocComment: "//gomutator:ignore" without a space is a
// directive to go/ast, which Doc.Text() drops.
func TestIgnoreDirectiveInDocComment(t *testing.T) {
	res := instrumentSrc(t, `package p

//gomutator:ignore
// Add adds.
func Add(a, b int) int {
	return a + b
}
`, nil)
	if len(res.Mutants) != 0 {
		t.Errorf("%d mutants in an ignored function", len(res.Mutants))
	}
}

// TestReceiveIsNotWeak: a variant that skips a receive changes what the
// program does even when the values agree, so it is never decided from the
// dry run (found surviving by running gomutator on itself).
func TestReceiveIsNotWeak(t *testing.T) {
	res := instrumentSrc(t, `package p

func And(on bool, ch chan bool) bool { return on && <-ch }
`, nil)
	for _, m := range res.Mutants {
		if m.Mutator == "LogicalOperator" && m.Weak {
			t.Errorf("%s %s -> %s is weak", m.Func, m.Original, m.Replacement)
		}
	}
}

// TestPanicGuardOnlyWherePanics: the dry run's deferred probe (panicGuard)
// goes only where the original can panic and a weak variant need not; a
// closure with a defer is not inlined.
func TestPanicGuardOnlyWherePanics(t *testing.T) {
	src := `package p

import (
	"slices"
	"strings"
)

type pair struct{ n int }

func Add(a, b int) int { return a + b }
func Div(a, b int) int { return a / b }
func Rem(a, b int) int { return a % b }
func FloatDiv(p bool, x, y float64) bool { return p && x/y > 0 }
func Neg(p bool, a int) bool { return p && -a > 0 }
func Field(p bool, s pair) bool { return p && s.n > 0 }
func Ptr(p bool, s *pair) bool { return p && s.n > 0 }
func Deref(p bool, q *int) bool { return p && *q > 0 }
func Index(p bool, xs []int) bool { return p && xs[0] > 0 }
func Iface(p bool, a, b any) bool { return p && a == b }
func Shift(p bool, a int) bool { return p && a<<1 > 0 }
func IntDiv(p bool, a, b int) bool { return p && a/b > 0 }
func Trim(s, u string) string { return strings.TrimPrefix(s, u) }
func TrimIndex(s string, xs []string) string { return strings.TrimPrefix(s, xs[0]) }
func IndexLeft(b bool, xs []int) bool { return xs[0] > 0 && b }
func SMin(xs []int) int { return slices.Min(xs) }
func SMax(xs []int) int { return slices.Max(xs) }
func Lower(s string) string { return strings.ToLower(s) }
func Cond(a, b int) int {
	if a > b { return 1 }
	if a/b > 0 { return 2 }
	return 0
}
`
	res := instrumentSrc(t, src, nil)
	out := strings.Split(string(res.Out), "\n")
	guarded := map[string]bool{
		"Add": false, "Div": true, "Rem": true, "FloatDiv": false, "Neg": false, "Field": false,
		"Ptr": true, "Deref": true, "Index": true, "Iface": true, "Shift": true, "IntDiv": true,
		"Trim": false, "TrimIndex": true, "IndexLeft": true, "SMin": true, "SMax": true, "Lower": false, "a > b": false, "a/b > 0": true,
	}
	for i, l := range strings.Split(src, "\n") {
		for name, want := range guarded {
			if strings.HasPrefix(l, "func "+name+"(") || strings.HasPrefix(strings.TrimSpace(l), "if "+name+" {") {
				if got := strings.Contains(out[i], "defer"); got != want {
					t.Errorf("%s: guarded %v, want %v:\n%s", name, got, want, out[i])
				}
			}
		}
	}
}

// TestIgnoreMutatorNames: mutator names after gomutator:ignore limit it to
// those mutators; other words are a reason, and it ignores every mutator.
// FnValue then returns the values the ignored literal mutants would have.
func TestIgnoreMutatorNames(t *testing.T) {
	res := instrumentSrc(t, `package p

func F(a, b int) bool {
	return a+b > 0 // gomutator:ignore ArithmeticOperator
}

func Zero() int {
	return 0 // gomutator:ignore NumberLiteral
}

func G(a, b int) bool {
	return a+b > 0 // gomutator:ignore only logs
}

// gomutator:ignore EqualityOperator, FnValue
func H(a, b int) bool {
	return a+b > 0
}
`, nil)
	got := map[string]int{}
	for _, m := range res.Mutants {
		got[m.Func+" "+m.Mutator]++
	}
	for k, want := range map[string]int{
		"F ArithmeticOperator": 0, "F EqualityOperator": 2,
		"G ArithmeticOperator": 0, "G EqualityOperator": 0,
		"H ArithmeticOperator": 1, "H EqualityOperator": 0, "H FnValue": 0,
		"Zero NumberLiteral": 0, "Zero FnValue": 2,
	} {
		if got[k] != want {
			t.Errorf("%s: %d mutants, want %d (%v)", k, got[k], want, got)
		}
	}
}

// TestStatementMutators: where the statement and number mutators apply, and
// where they must not (the output would not compile, or a final return
// would be lost).
func TestStatementMutators(t *testing.T) {
	src := `package p

import "errors"

var errOdd = errors.New("odd")

func Assign(x int) int {
	y := x
	y = y + 1
	_ = y
	return y
}

func Else(x int) int {
	n := 0
	if x > 0 {
		n = 1
	} else {
		n = 2
	}
	return n
}

func Range(xs []int) int {
	n := 0
	for _, x := range xs {
		n += x
	}
	return n
}

func Cases(x int) int {
	n := 0
	switch x {
	case 1:
		n = 1
		fallthrough
	case 2:
		n = 2
	}
	return n
}

func Final(x int) int {
	switch x {
	case 1:
		return 1
	default:
		return 2
	}
}

func Loops(xs []int) int {
	n := 0
	for _, x := range xs {
		if x < 0 {
			continue
		}
		switch x {
		case 9:
			break
		}
		if x > 5 {
			break
		}
		n++
	}
	return n
}

func Forever(c chan int) int {
	for {
		if <-c > 0 {
			continue
		}
		return 1
	}
}

func Check(x int) (int, error) {
	if x%2 == 1 {
		return 0, errOdd
	}
	return x, nil
}

func Numbers(b uint8, xs []int) int {
	m := make([]int, 0, 8)
	a := [3]int{1: 7}
	if b == 255 {
		return len(m) + a[2]
	}
	return xs[3] + 3
}
`
	res := instrumentSrc(t, src, nil)
	got := map[string]bool{}
	for _, m := range res.Mutants {
		got[m.Func+" "+m.Mutator+" "+m.Original+" -> "+m.Replacement] = true
	}
	for k, want := range map[string]bool{
		"Assign AssignmentStatement y = y + 1 -> (removed)":         true,
		"Assign AssignmentStatement _ = y -> (removed)":             false,
		"Else BlockStatement { n = 2 } -> {}":                       true,
		"Range BlockStatement { n += x } -> {}":                     true,
		"Cases BlockStatement case 2: n = 2 -> case 2:":             true,
		"Cases BlockStatement case 1: n = 1 fallthrough -> case 1:": false,
		"Final BlockStatement case 1: return 1 -> case 1:":          false, // the switch ends the function
		"Loops LoopControl continue -> break":                       true,
		"Loops LoopControl break -> continue":                       true,  // the loop's break
		"Forever LoopControl continue -> break":                     false, // the for ends the function
		"Check ErrorReturn return 0, errOdd -> return 0, nil":       true,
		"Check ErrorReturn return x, nil -> return x, nil":          false,
		"Numbers NumberLiteral 255 -> 254":                          true,
		"Numbers NumberLiteral 255 -> 256":                          false, // not a uint8
		"Numbers NumberLiteral 8 -> 9":                              false, // a capacity
		"Numbers NumberLiteral 1 -> 2":                              false, // an array index
		"Numbers NumberLiteral 3 -> 4":                              true,
	} {
		if got[k] != want {
			t.Errorf("%s: %v, want %v", k, got[k], want)
		}
	}
	breaks := 0
	for _, m := range res.Mutants {
		if m.Func == "Loops" && m.Mutator == "LoopControl" && m.Original == "break" {
			breaks++
		}
	}
	if breaks != 1 {
		t.Errorf("Loops: %d breaks swapped, want 1 (not the switch's)", breaks)
	}
}

// TestNamedConstants: the use of a constant the module declares is mutated
// as its value written as a literal would be; constants of other modules, a
// constant expression, an array literal's index and a capacity are not.
func TestNamedConstants(t *testing.T) {
	src := `package p

import (
	"errors"
	"time"
)

type Status int

const (
	Active Status = iota + 1
	Closed
)

const (
	limit  = 3
	prefix = "id-"
	debug  = false
	twice  = limit * 2
)

var names = [...]string{Active: "active", Closed: "closed"}

func Over(n int) bool { return n > limit }

func Name(s Status) string {
	switch s {
	case Active:
		return "a"
	case Closed:
		return prefix
	}
	return ""
}

func First() string { return names[Active] }

func Wait() time.Duration {
	if debug {
		return 0
	}
	return time.Second
}

func Double() int { return twice + 1 }

func Buf() []int { return make([]int, 0, limit) }

func Fail() error { return errors.New(prefix) }
`
	res := instrumentSrc(t, src, nil)
	got := map[string]bool{}
	for _, m := range res.Mutants {
		if m.Mutator != "NamedConstant" {
			continue
		}
		got[m.Func+" "+m.Original+" -> "+m.Replacement] = true
		if m.Line == 22 || m.Original == "time.Second" {
			t.Errorf("%s %s -> %s mutated", m.Func, m.Original, m.Replacement)
		}
	}
	for k, want := range map[string]bool{
		"Over limit -> 4":    true,
		"Over limit -> 2":    true,
		"Name Active -> 0":   true,
		"Name Active -> 2":   false, // the other case
		"Name Closed -> 3":   true,
		"Name Closed -> 1":   false, // the other case
		`Name prefix -> ""`:  true,
		"First Active -> 2":  true,
		"Wait debug -> true": true,
		"Double twice -> 7":  false, // a constant expression
		"Buf limit -> 4":     false, // a capacity
		`Fail prefix -> ""`:  false, // an error message
	} {
		if got[k] != want {
			t.Errorf("%s: %v, want %v", k, got[k], want)
		}
	}
}

// TestPermissionsAndUsageKept: a file permission and a flag's usage text are
// not mutated: one more permission bit, or another help text, is noise.
func TestPermissionsAndUsageKept(t *testing.T) {
	res := instrumentSrc(t, `package p

import (
	"flag"
	"os"
)

func Setup(fs *flag.FlagSet) (*string, int) {
	name := fs.String("name", "def", "the usage")
	flag.Bool("b", false, "more usage")
	_ = os.MkdirAll("d", 0o755)
	_ = os.WriteFile("f", nil, 0o644)
	return name, 0o755
}
`, nil)
	got := map[string]bool{}
	for _, m := range res.Mutants {
		if m.Mutator == "StringLiteral" || m.Mutator == "NumberLiteral" {
			got[strconv.Itoa(m.Line)+" "+m.Original+" -> "+m.Replacement] = true
		}
	}
	for k, want := range map[string]bool{
		`9 "name" -> ""`:        true,
		`9 "def" -> ""`:         true,
		`10 "b" -> ""`:          true,
		`9 "the usage" -> ""`:   false,
		`10 "more usage" -> ""`: false,
		"11 0o755 -> 494":       false, // an os.FileMode
		"12 0o644 -> 421":       false,
		"13 0o755 -> 494":       true, // an int
	} {
		if got[k] != want {
			t.Errorf("%s: %v, want %v", k, got[k], want)
		}
	}
}

// TestCaseLiteralsStayDistinct: a literal in a case list is not mutated into
// the value of another case (a duplicate case is not a valid program).
func TestCaseLiteralsStayDistinct(t *testing.T) {
	res := instrumentSrc(t, `package p

func Num(x int) int {
	switch x {
	case -1:
		return 1
	case 0:
		return 2
	case 5:
		return 3
	}
	return 0
}

func Str(s string) int {
	switch s {
	case "":
		return 1
	case "a":
		return 2
	}
	return 0
}
`, nil)
	byLine := map[int][]string{}
	for _, m := range res.Mutants {
		if m.Mutator == "NumberLiteral" || m.Mutator == "StringLiteral" {
			byLine[m.Line] = append(byLine[m.Line], m.Replacement)
		}
	}
	for line, want := range map[int][]string{
		5:  nil,             // case -1: a constant expression
		7:  {"1"},           // case 0: not -1
		9:  {"4", "6"},      // case 5
		17: {`"gomutator"`}, // case ""
		19: nil,             // case "a": not ""
	} {
		got := byLine[line]
		sort.Strings(got)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("line %d: %q, want %q", line, got, want)
		}
	}
}

// TestDisabledSites: a site with a disabled mutant (one that did not
// compile) is left out whole: its mutants are compile errors without a local
// index, and the others are numbered from 0 without a gap, which the file
// registers.
func TestDisabledSites(t *testing.T) {
	src := "package p\n\nfunc Add(a, b int) int { return a + b*2 }\n"
	var disabled string
	for _, m := range instrumentSrc(t, src, nil).Mutants {
		if m.Mutator == "ArithmeticOperator" && m.Original == "a + b*2" {
			disabled = m.Key
		}
	}
	res := instrumentSrc(t, src, &Options{Disabled: map[string]bool{disabled: true}})
	var locals []int
	compileErrors := 0
	for _, m := range res.Mutants {
		switch {
		case m.Original == "a + b*2" && m.Mutator == "ArithmeticOperator":
			if !m.CompileError || m.Local != -1 {
				t.Errorf("a mutant of the disabled site: %+v", m)
			}
			compileErrors++
		case m.CompileError:
			t.Errorf("another site disabled: %+v", m)
		default:
			locals = append(locals, m.Local)
		}
	}
	sort.Ints(locals)
	for i, l := range locals {
		if l != i {
			t.Fatalf("local indices %v", locals)
		}
	}
	decls, _ := fileDecls.Load(string(res.Out))
	if compileErrors == 0 || !strings.Contains(string(res.Out), "}\nvar _ *_gmrt.File\n") || !strings.Contains(string(decls.([]byte)), fmt.Sprintf(`_gmrt.File{Key: "p/p.go", Mutants: %d, `, len(locals))) {
		t.Errorf("%d compile errors, output:\n%s", compileErrors, res.Out)
	}
}
