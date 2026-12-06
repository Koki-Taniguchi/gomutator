package instrument

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// mutantsOf returns "Func|Mutator|Original|Replacement" for every mutant.
func mutantsOf(res *FileResult) map[string]bool {
	got := map[string]bool{}
	for _, m := range res.Mutants {
		got[m.Func+"|"+m.Mutator+"|"+m.Original+"|"+m.Replacement] = true
	}
	return got
}

// TestCallTablesInReadme: README's row of MethodExpression lists the
// functions of callSwaps and callDrops, as written here from the tables.
func TestCallTablesInReadme(t *testing.T) {
	readme, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	list := func(names map[string][]string) string { // by package
		var parts []string
		for _, pkg := range slices.Sorted(maps.Keys(names)) {
			slices.Sort(names[pkg])
			parts = append(parts, "`"+pkg+"`: "+strings.Join(names[pkg], ", "))
		}
		return strings.Join(parts, "; ")
	}
	swaps, drops := map[string][]string{}, map[string][]string{}
	for full, to := range callSwaps {
		pkg, name, _ := strings.Cut(full, ".")
		switch back := callSwaps[pkg+"."+to]; {
		case back != name:
			swaps[pkg] = append(swaps[pkg], "`"+name+"`→`"+to+"`")
		case name < to:
			swaps[pkg] = append(swaps[pkg], "`"+name+"`↔`"+to+"`")
		}
	}
	for full := range callDrops {
		pkg, name, _ := strings.Cut(full, ".")
		drops[pkg] = append(drops[pkg], "`"+name+"`")
	}
	for _, want := range []string{list(swaps), list(drops)} {
		if !strings.Contains(string(readme), want) {
			t.Errorf("README.md's row of MethodExpression does not have, as the tables do:\n%s", want)
		}
	}
}

// TestCallTablesSameProgram asks Go itself, for every function of callSwaps
// and callDrops and every value written in place of an argument after the
// first, whether the mutant is the same program: the same result, a nil
// slice for a nil one, whatever the other arguments tried. Where it is, no
// mutant is written.
func TestCallTablesSameProgram(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a program")
	}
	// What is written for an argument, by its type, and what the other
	// arguments are then given: each text written, alone, before and after
	// another one and around it, which tells a prefix from a suffix and a
	// first place from a last.
	tried := map[string][]string{
		"string": {`""`, `"a"`, `" a "`, `"aba"`},
		"[]byte": {`nil`, `[]byte("")`, `[]byte{}`, `[]byte("a")`, `[]byte(" a ")`, `[]byte("aba")`},
		"int":    {`0`, `1`, `2`},
		"byte":   {`'a'`},
	}
	given := map[string][]string{"string": {`""`, `"b"`}, "[]byte": {`nil`, `[]byte{}`, `[]byte("b")`}, "int": tried["int"], "byte": tried["byte"]}
	for _, s := range []string{"a", " a ", "aba"} {
		for _, v := range []string{s, s + "b", "b" + s, s + "b" + s} {
			given["string"] = append(given["string"], strconv.Quote(v))
			given["[]byte"] = append(given["[]byte"], "[]byte("+strconv.Quote(v)+")")
		}
	}
	type call struct {
		orig, to   string // strings.TrimLeft(p0, ""), and TrimRight where there is a swap
		swap, drop bool
	}
	var calls []call
	var src, ask strings.Builder
	pkgs := map[string]bool{}
	names := slices.Collect(maps.Keys(callSwaps))
	for full := range callDrops {
		if _, ok := callSwaps[full]; !ok {
			names = append(names, full)
		}
	}
	slices.Sort(names)
	for _, full := range names {
		path, name, _ := strings.Cut(full, ".")
		pkg, err := importer.Default().Import(path)
		if err != nil {
			t.Fatal(err)
		}
		sig := pkg.Scope().Lookup(name).Type().(*types.Signature)
		var params []string
		for v := range sig.Params().Variables() {
			params = append(params, types.TypeString(v.Type(), nil))
		}
		known := sig.TypeParams() == nil && !sig.Variadic()
		for _, p := range params {
			known = known && tried[p] != nil
		}
		if !known || len(params) < 2 {
			continue // no argument to write a value for, or none of a type tried
		}
		pkgs[path] = true
		res := types.TypeString(sig.Results().At(0).Type(), nil)
		for j := 1; j < len(params); j++ {
			for _, lit := range tried[params[j]] {
				i := len(calls)
				var decl, args, loops []string
				for k, p := range params {
					arg := "p" + strconv.Itoa(k)
					if k == j {
						args = append(args, lit)
						continue
					}
					args = append(args, arg)
					decl = append(decl, arg+" "+p)
					loops = append(loops, "for _, "+arg+" := range []"+p+"{"+strings.Join(given[p], ", ")+"} {")
				}
				c := call{orig: full + "(" + strings.Join(args, ", ") + ")", to: callSwaps[full], swap: callSwaps[full] != "", drop: callDrops[full]}
				calls = append(calls, c)
				fmt.Fprintf(&src, "func F%d(%s) %s { return %s }\n\n", i, strings.Join(decl, ", "), res, c.orig)
				fmt.Fprintf(&ask, "\t{\n\t\tswap, drop := true, true\n\t\t%s\n\t\t\torig := %s\n", strings.Join(loops, " "), c.orig)
				if c.swap {
					fmt.Fprintf(&ask, "\t\t\tswap = swap && eq(orig, %s.%s(%s))\n", path, c.to, strings.Join(args, ", "))
				}
				if c.drop {
					fmt.Fprintf(&ask, "\t\t\tdrop = drop && eq(orig, p0)\n")
				}
				fmt.Fprintf(&ask, "\t\t%s\n\t\tfmt.Println(swap, drop)\n\t}\n", strings.Repeat("}", len(loops)))
			}
		}
	}
	imports := "import (\n\t\"" + strings.Join(slices.Sorted(maps.Keys(pkgs)), "\"\n\t\"") + "\"\n)\n\n"
	pkgs["bytes"], pkgs["fmt"] = true, true
	dir := t.TempDir()
	prog := "package main\n\nimport (\n\t\"" + strings.Join(slices.Sorted(maps.Keys(pkgs)), "\"\n\t\"") + "\"\n)\n\n" +
		"// eq: the same result, and for slices nil for nil.\nfunc eq(a, b any) bool {\n\tx, ok := a.([]byte)\n\tif !ok {\n\t\treturn a == b\n\t}\n" +
		"\ty := b.([]byte)\n\treturn bytes.Equal(x, y) && (x == nil) == (y == nil)\n}\n\nfunc main() {\n" + ask.String() + "}\n"
	for name, text := range map[string]string{"go.mod": "module example.com/same\n\ngo 1.27\n", "main.go": prog} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := exec.Command("go", "run", ".")
	run.Dir = dir
	run.Env = append(cleanEnv(), "GOWORK=off", "GOFLAGS=")
	out, err := run.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, prog)
	}
	same := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(same) != len(calls) {
		t.Fatalf("%d answers for %d calls:\n%s", len(same), len(calls), out)
	}
	written := map[string][]string{} // by function
	for _, m := range instrumentSrc(t, "package p\n\n"+imports+src.String(), nil).Mutants {
		if m.Mutator == "MethodExpression" {
			written[m.Func] = append(written[m.Func], m.Replacement)
		}
	}
	// A mutant is written where Go tells the two programs apart, and only
	// there.
	left, made := 0, 0
	for i, c := range calls {
		swapSame, dropSame, _ := strings.Cut(same[i], " ")
		got := written["F"+strconv.Itoa(i)]
		for _, m := range []struct {
			to                string
			in, written, same bool
		}{
			{c.to, c.swap, slices.ContainsFunc(got, func(repl string) bool { return repl != "p0" }), swapSame == "true"},
			{"p0", c.drop, slices.Contains(got, "p0"), dropSame == "true"},
		} {
			switch {
			case !m.in:
			case m.written && m.same:
				t.Errorf("%s -> %s is the same program", c.orig, m.to)
			case !m.written && !m.same:
				t.Errorf("%s -> %s is another program, and no mutant is written", c.orig, m.to)
			case m.written:
				made++
			default:
				left++
			}
		}
	}
	if left == 0 || made == 0 {
		t.Errorf("%d calls: %d left alone as the same program, %d mutants written", len(calls), left, made)
	}
}

// TestMutatorsListed: Mutators, which --exclude-mutator is checked against,
// names exactly the mutators there are.
func TestMutatorsListed(t *testing.T) {
	res := instrumentSrc(t, `package p

import (
	"errors"
	"strings"
)

const limit = 3

var errBad = errors.New("bad")

func record(int) {}

func All(xs []int, s string, ok bool) (int, error) {
	n := 0
	for _, x := range xs {
		if x > limit && ok || !ok {
			n += x * 2
			n++
			n = n &^ 1
			record(n)
			xs = []int{n}
			continue
		} else {
			n--
		}
		break
	}
	if strings.HasPrefix(s, "a") {
		return -n, errBad
	}
	return n, nil
}
`, nil)
	got := map[string]bool{}
	for _, m := range res.Mutants {
		got[m.Mutator] = true
	}
	var names []string
	for m := range got {
		names = append(names, m)
	}
	sort.Strings(names)
	want := slices.Clone(Mutators)
	sort.Strings(want)
	if !slices.Equal(names, want) {
		t.Errorf("mutators made: %v\nMutators: %v", names, want)
	}
}

// TestCallSwaps: each swap of MethodExpression, both ways, with the type
// arguments written out; none where it is the same call (an empty prefix or
// suffix).
func TestCallSwaps(t *testing.T) {
	res := instrumentSrc(t, "package p\n\nimport (\n\t\"bytes\"\n\t\"slices\"\n\t\"strings\"\n)\n\n"+
		"func Typed(xs []int) int { return slices.Min[[]int](xs) }\n\n"+
		"func Empty(s string) (string, bool, string) { return strings.TrimPrefix(s, \"\"), strings.HasSuffix(s, \"\"), strings.Trim(s, \"\") }\n\n"+
		"func NilFunc(s string) string { return strings.TrimFunc(s, nil) }\n\n"+
		// Not known to be empty: what a call gives, a field.
		"func Given(b []byte, v struct{ pre []byte }) (bool, bool, bool) {\n\treturn bytes.HasPrefix(b, of(\"\")), bytes.HasPrefix(b, none()), bytes.HasPrefix(b, v.pre)\n}\n\n"+
		"func of(string) []byte { return nil }\n\nfunc none() []byte { return nil }\n", nil)
	var calls []string
	for _, m := range res.Mutants {
		if m.Mutator == "MethodExpression" {
			calls = append(calls, m.Func+"|"+m.Replacement)
		}
	}
	if fmt.Sprint(calls) != `[Typed|slices.Max[[]int](xs) NilFunc|s Given|bytes.HasSuffix(b, of("")) Given|bytes.HasSuffix(b, none()) Given|bytes.HasSuffix(b, v.pre)]` {
		t.Errorf("calls %v", calls)
	}
	got := mutantsOf(instrumentSrc(t, `package p

import (
	"bytes"
	"math"
	"slices"
	"strings"
)

func Swaps(s, u string, b []byte, x, y float64, i, j int) (bool, bool, string, string, int, int, bool, bool, float64, float64, float64, float64, int, int) {
	return strings.HasPrefix(s, u), strings.HasSuffix(s, u), strings.ToUpper(s), strings.ToLower(s), strings.Index(s, u), strings.LastIndex(s, u),
		bytes.HasPrefix(b, b), bytes.HasSuffix(b, b), math.Min(x, y), math.Max(x, y), math.Floor(x), math.Ceil(x), min(i, j), max(i, j)
}

func More(s, u string, b []byte, xs []int) (int, int, int, int, string, string, []byte, []byte, int, int, []byte, []byte, int, int) {
	return strings.IndexByte(s, 'a'), strings.LastIndexByte(s, 'a'), strings.IndexAny(s, u), strings.LastIndexAny(s, u),
		strings.TrimPrefix(s, u), strings.TrimSuffix(s, u), bytes.ToUpper(b), bytes.ToLower(b), bytes.Index(b, b), bytes.LastIndex(b, b),
		bytes.TrimPrefix(b, b), bytes.TrimSuffix(b, b), slices.Min(xs), slices.Max(xs)
}
`, nil))
	for _, pair := range [][2]string{
		{"strings.HasPrefix(s, u)", "strings.HasSuffix(s, u)"},
		{"strings.ToUpper(s)", "strings.ToLower(s)"},
		{"strings.Index(s, u)", "strings.LastIndex(s, u)"},
		{"bytes.HasPrefix(b, b)", "bytes.HasSuffix(b, b)"},
		{"math.Min(x, y)", "math.Max(x, y)"},
		{"math.Floor(x)", "math.Ceil(x)"},
		{"min(i, j)", "max(i, j)"},
		{"strings.IndexByte(s, 'a')", "strings.LastIndexByte(s, 'a')"},
		{"strings.IndexAny(s, u)", "strings.LastIndexAny(s, u)"},
		{"strings.TrimPrefix(s, u)", "strings.TrimSuffix(s, u)"},
		{"bytes.ToUpper(b)", "bytes.ToLower(b)"},
		{"bytes.Index(b, b)", "bytes.LastIndex(b, b)"},
		{"bytes.TrimPrefix(b, b)", "bytes.TrimSuffix(b, b)"},
		{"slices.Min(xs)", "slices.Max(xs)"},
	} {
		for _, k := range []string{"|MethodExpression|" + pair[0] + "|" + pair[1], "|MethodExpression|" + pair[1] + "|" + pair[0]} {
			if !got["Swaps"+k] && !got["More"+k] {
				t.Errorf("no %s", k)
			}
		}
	}
}

// TestCallSiteEdges: min and max with one argument, or with the other one
// hidden by a declaration, are not swapped; a list of type arguments is
// kept; Index with an empty string is swapped (0 and len(s) differ); a
// method named like a package function is not one; the call left out is
// weak unless its second argument has side effects or it is TrimFunc (whose
// function may).
func TestCallSiteEdges(t *testing.T) {
	res := instrumentSrc(t, `package p

import (
	"slices"
	"strings"
	"unicode"
)

type T struct{}

func (T) HasPrefix(s, p string) bool { return false }

func One(a int) int { return min(a) }

func Hidden(a, b int) int {
	max := 0
	_ = max
	return min(a, b)
}

func Typed(xs []int) int { return slices.Min[[]int, int](xs) }

func Index(s string) int { return strings.Index(s, "") }

func Method(t T, s string) bool { return t.HasPrefix(s, "x") }

func Drops(s string, f func() string) (string, string, string) {
	return strings.TrimSpace(f()), strings.Trim(s, f()), strings.TrimFunc(s, unicode.IsSpace)
}
`, nil)
	var calls []string
	for _, m := range res.Mutants {
		if m.Mutator == "MethodExpression" {
			calls = append(calls, fmt.Sprintf("%s|%s|%s|%v", m.Func, m.Original, m.Replacement, m.Weak))
		}
	}
	want := []string{
		"Typed|slices.Min[[]int, int](xs)|slices.Max[[]int, int](xs)|true",
		`Index|strings.Index(s, "")|strings.LastIndex(s, "")|true`,
		"Drops|strings.TrimSpace(f())|f()|true",
		"Drops|strings.Trim(s, f())|s|false",
		"Drops|strings.TrimFunc(s, unicode.IsSpace)|func() string { if false { _ = strings.TrimFunc(s, unicode.IsSpace) }; return s }()|false",
	}
	if !slices.Equal(calls, want) {
		t.Errorf("calls\n%s\nwant\n%s", strings.Join(calls, "\n"), strings.Join(want, "\n"))
	}
}

// TestKeptCalls: the call statements that are not removed: those that
// release or finish something (Close, Unlock, Done, a context's cancel, ...),
// those that end the program or the goroutine, and the builtins that print or
// panic.
func TestKeptCalls(t *testing.T) {
	res := instrumentSrc(t, `package p

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"runtime"
	"sync"
)

func Kept(f *os.File, w *bufio.Writer, mu *sync.RWMutex, wg *sync.WaitGroup, bb *bytes.Buffer, ctx context.Context, other func(), m map[string]int, e error) {
	_, cancel := context.WithCancel(ctx)
	cancel()
	f.Close()
	f.Sync()
	w.Flush()
	mu.Unlock()
	mu.RUnlock()
	wg.Done()
	bb.Grow(1)
	defer func() { recover() }()
	bb.Reset()
	delete(m, "k")
	e.Error()
	other()
	println("x")
	print("x")
	if f == nil {
		os.Exit(1)
		runtime.Goexit()
		panic("x")
	}
}
`, nil)
	var removed []string
	for _, m := range res.Mutants {
		if m.Mutator == "CallStatement" {
			removed = append(removed, m.Original)
		}
	}
	sort.Strings(removed)
	if strings.Join(removed, ",") != `bb.Reset(),delete(m, "k"),e.Error(),other()` {
		t.Errorf("call statements removed: %v, want bb.Reset(), delete, e.Error() and other()", removed)
	}
}

// TestPureBuiltinsWeak: a condition over the builtins that have no side
// effect is decided weakly; one that calls a function is not.
func TestPureBuiltinsWeak(t *testing.T) {
	res := instrumentSrc(t, `package p

func Pure(s []int, a, b int, c complex128, x, y float64, g func() int) int {
	n := 0
	if len(s) > 0 {
		n++
	}
	if cap(s) > 0 {
		n++
	}
	if min(a, b) > 0 {
		n++
	}
	if max(a, b) > 0 {
		n++
	}
	if real(c) > 0 {
		n++
	}
	if imag(c) > 0 {
		n++
	}
	if complex(x, y) == 0 {
		n++
	}
	if g() > 0 {
		n++
	}
	return n
}
`, nil)
	weak := map[string]bool{}
	for _, m := range res.Mutants {
		if m.Mutator == "ConditionalExpression" {
			weak[m.Original] = m.Weak
		}
	}
	for cond, want := range map[string]bool{
		"len(s) > 0": true, "cap(s) > 0": true, "min(a, b) > 0": true, "max(a, b) > 0": true,
		"real(c) > 0": true, "imag(c) > 0": true, "complex(x, y) == 0": true, "g() > 0": false,
	} {
		if w, ok := weak[cond]; !ok || w != want {
			t.Errorf("%s: weak %v (found %v), want %v", cond, w, ok, want)
		}
	}
}

// TestFnValueCandidates: what FnValue returns for each result type, the
// other results set to their zero values; not what a literal mutant of a
// function that returns one constant returns.
func TestFnValueCandidates(t *testing.T) {
	got := mutantsOf(instrumentSrc(t, `package p

type point struct{ x int }
type flag bool

func B() bool { return true }
func Zero() int { return 0 }
func Three() int { return 3 }
func Str() string { return "" }
func I(x int) int { return x + 1 }
func U(x uint) uint { return x + 1 }
func F(x float64) float64 { return x + 1 }
func S(s string) string { return s + "a" }
func P(p *point) *point { return p }
func E(err error) error { return err }
func StE(p point) (point, error) { return p, nil }
func GE[T any](x T) (T, error) { return x, nil }
func Arr(a [2]int) ([2]int, error) { return a, nil }
func Ref(p *point) (*point, []int, map[int]int, chan int, func(), any, error) { return p, nil, nil, nil, nil, nil, nil }
func Named(f flag, s string, u uint8, c complex128) (flag, string, uint8, complex128, error) { return f, s, u, c, nil }
`, nil))
	var fn []string
	for k := range got {
		if strings.Contains(k, "|FnValue|") {
			f, _, _ := strings.Cut(k, "|")
			fn = append(fn, f+": "+k[strings.LastIndex(k, "|")+1:])
		}
	}
	sort.Strings(fn)
	want := []string{
		"Arr: return *new([2]int), errors.New(\"gomutator\")",
		// not B's return false, Zero's return 1 and -1, Str's return "gomutator":
		// the literal mutants; nor B's return true, Zero's return 0, Str's
		// return "": what they return already
		"E: return errors.New(\"gomutator\")",
		"E: return nil",
		"F: return 0",
		"F: return 1",
		"GE: return *new(T), errors.New(\"gomutator\")",
		"I: return -1",
		"I: return 0",
		"I: return 1",
		"Named: return false, \"\", 0, 0, errors.New(\"gomutator\")",
		"Named: return false, \"\", 0, 0, nil",
		"Named: return true, \"\", 0, 0, nil",
		"P: return nil",
		"Ref: return nil, nil, nil, nil, nil, nil, errors.New(\"gomutator\")",
		"Ref: return nil, nil, nil, nil, nil, nil, nil",
		"S: return \"\"",
		"S: return \"xyzzy\"",
		"StE: return *new(point), errors.New(\"gomutator\")",
		"Str: return \"xyzzy\"",
		"Three: return -1",
		"Three: return 0",
		"Three: return 1",
		"U: return 0",
		"U: return 1",
	}
	if !slices.Equal(fn, want) {
		t.Errorf("FnValue:\n%s\nwant:\n%s", strings.Join(fn, "\n"), strings.Join(want, "\n"))
	}
	// Without the literal mutant, FnValue makes it.
	got = mutantsOf(instrumentSrc(t, "package p\n\nfunc B() bool { return true }\n", &Options{ExcludeMutators: map[string]bool{"BooleanLiteral": true}}))
	if !got["B|FnValue|func B|return false"] {
		t.Errorf("without BooleanLiteral: %v", got)
	}
}

// TestFnValueWhere: which functions FnValue applies to: not init, main or
// TestMain (but methods so named), nor an empty body, one that only logs or
// only returns; a function without results returns at once. A body of one
// return of several values, or of more than a return, takes every
// candidate, three at most, but what the one return returns.
func TestFnValueWhere(t *testing.T) {
	res := instrumentSrc(t, `package p

import "log/slog"

var global int

type R struct{}

func init()                 { global = 1 }
func main()                 { global = 2 }
func TestMain()             { global = 3 }
func (R) init() int         { return global + 1 }
func (R) main() int         { return global + 2 }
func Logs()                 { slog.Info("x") }
func Empty()                {}
func NoResults(x int)       { global = x }
func Pair() (int, int)      { return 1, 2 }
func Two(x int) (int, bool) { return x, x > 0 }
func Body(x int) int {
	y := x * 2
	return y
}
func WithErr(x int) (int, error) {
	y := x * 2
	return y, nil
}
func Bare()                     { return }
func ZeroNil() (int, error)     { return 0, nil }
func Dead() int {
	return 1
	panic("unreachable")
}
`, nil)
	var fn []string
	for _, m := range res.Mutants {
		if m.Mutator == "FnValue" {
			fn = append(fn, m.Func+": "+m.Replacement)
		}
	}
	sort.Strings(fn)
	want := []string{
		"Body: return -1", "Body: return 0", "Body: return 1",
		"Dead: return -1", "Dead: return 0", "Dead: return 1",
		"NoResults: return",
		"Pair: return -1, 0", "Pair: return 0, 0", "Pair: return 1, 0",
		"R.init: return -1", "R.init: return 0", "R.init: return 1",
		"R.main: return -1", "R.main: return 0", "R.main: return 1",
		"Two: return -1, false", "Two: return 0, false", "Two: return 1, false",
		"WithErr: return 0, errors.New(\"gomutator\")", "WithErr: return 0, nil", "WithErr: return 1, nil",
		"ZeroNil: return -1, nil", "ZeroNil: return 0, errors.New(\"gomutator\")", "ZeroNil: return 1, nil",
	}
	if !slices.Equal(fn, want) {
		t.Errorf("FnValue:\n%s\nwant:\n%s", strings.Join(fn, "\n"), strings.Join(want, "\n"))
	}
}

// TestAridStatements: a function that only logs, or only computes what it
// logs, has no mutants; one that does anything else has. Logging is print,
// println, fmt.Fprint* to os.Stderr, the log and log/slog packages but for
// log's Fatal* and Panic*, and the --arid-callee patterns; not what prints
// to stdout.
func TestAridStatements(t *testing.T) {
	src := `package p

import (
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
)

type logger struct{}

func (l *logger) Logf(string)    {}
func (l logger) Other(string)    {}
func helper() int                { return 1 }

func Print()               { print("x") }
func Println()             { println("x") }
func FmtPrint()            { fmt.Print("x") }
func FmtPrintf()           { fmt.Printf("x") }
func FmtPrintln()          { fmt.Println("x") }
func Log()                 { log.Print("x") }
func Slog()                { slog.Info("x") }
func Stderr()              { fmt.Fprintln(os.Stderr, "x") }
func Stdout()              { fmt.Fprintf(os.Stdout, "x") }
func Writer(w io.Writer)   { fmt.Fprintln(w, "x") }
func Stdin()               { fmt.Fprintln(os.Stdin, "x") }
func Deferred()            { defer log.Println("x") }
func Go()                  { go log.Println("x") }
func Block()               { { log.Println("x") } }
func LogIf(ok bool)        { if ok { log.Println("a") } else { log.Println("b") } }
func MixedIf(ok bool)      { if ok { log.Println("a") } else { helper() } }
func FatalIf(ok bool)      { if ok { log.Fatal("x") } }
func PanicIf(ok bool)      { if ok { log.Panicf("x") } }
func LoggerFatalIf(l *log.Logger, ok bool) { if ok { l.Fatalln("x") } }
func LoggerIf(l *log.Logger, ok bool) { if ok { l.Println("x") } }
func Custom(l *logger)     { l.Logf("x") }
func NotCustom(l *logger)  { l.Other("x") }
func Iface(l interface{ Log(string) }) { l.Log("x") }

func Counts(xs []int) {
	var n int
	var m = 0
	for _, x := range xs {
		n += x
		m++
	}
	for i := 0; i < len(xs); i++ {
		m += i
	}
	{
		n++
	}
	_ = m
	log.Println(n, m)
}

func Kept(xs []int) int {
	n := 0
	for _, x := range xs {
		n += x
	}
	log.Println(n)
	return n
}

func Init(f func() error) error {
	if err := f(); err != nil {
		return err
	}
	return nil
}
`
	res := instrumentSrc(t, src, &Options{AridCallees: []string{"example.com/m/p.logger.Logf", "example.com/m/p.?.Log"}})
	has := map[string]bool{}
	conds := map[string]bool{}
	for _, m := range res.Mutants {
		if m.Mutator != "FnValue" {
			has[m.Func] = true
		}
		if m.Func == "Init" && m.Mutator == "ConditionalExpression" {
			conds[m.Original] = true
		}
	}
	for fn, want := range map[string]bool{
		"Print": false, "Println": false, "FmtPrint": true, "FmtPrintf": true, "FmtPrintln": true,
		"Log": false, "Slog": false, "Stderr": false, "Stdout": true, "Writer": true, "Stdin": true,
		"Deferred": false, "Go": false, "Block": false, "LogIf": false, "MixedIf": true,
		"FatalIf": true, "PanicIf": true, "LoggerFatalIf": true, "LoggerIf": false,
		"Custom": false, "NotCustom": true, "Iface": false, "Counts": false, "Kept": true,
	} {
		if has[fn] != want {
			t.Errorf("%s: mutants %v, want %v", fn, has[fn], want)
		}
	}
	if !conds["err != nil"] {
		t.Error("Init: the condition of an if that does not only log is not mutated")
	}
}

// TestLiteralsBesideErrors: a literal returned with an error that is not nil
// (a new one, a package-level variable with a value, one made of err inside
// if err != nil) is not mutated: a caller that checks the error does not
// look at it. Beside an error that may be nil (a variable without a value,
// another error than the one checked), a nil error or a bool, it is; so is
// the count of an io method (Read), which holds with the error.
func TestLiteralsBesideErrors(t *testing.T) {
	res := instrumentSrc(t, `package p

import (
	"errors"
	"fmt"
)

const unknown = -1

var errEmpty = errors.New("empty")

func Parse(s string) (int, string, error) {
	if s == "" {
		return 0, "none", errEmpty
	}
	if s == "?" {
		return unknown, "?", fmt.Errorf("bad %s", s)
	}
	if s == "x" {
		return 1, "x", nil
	}
	return 2, s, nil
}

func Pair() (string, bool) { return "a", false }

func Maybe(f func() error) (int, error) {
	err := f()
	if err != nil && f != nil {
		if true {
			return 3, wrap(err)
		}
	}
	if err != nil || f == nil {
		return 4, err
	}
	if err := f(); err != nil {
		return 5, &E{}
	}
	return 6, err
}

type E struct{}

func (*E) Error() string { return "" }

func wrap(err error) error { return err }

type R struct{}

func (R) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 1, errEmpty
	}
	return 0, nil
}

var errUnset error

func Unset() (int, error) { return 7, errUnset }

func Other(a, b error) (int, error) {
	if a != nil {
		return 8, b
	}
	return 9, nil
}
`, nil)
	byLine := map[int]int{}
	for _, m := range res.Mutants {
		switch m.Mutator {
		case "StringLiteral", "NumberLiteral", "NamedConstant", "BooleanLiteral":
			byLine[m.Line]++
		}
	}
	for line, want := range map[int]bool{14: false, 17: false, 20: true, 25: true, 31: false, 35: true, 38: false, 40: true, 53: true, 60: true, 64: true} {
		if (byLine[line] > 0) != want {
			t.Errorf("line %d: %d literal mutants, want some: %v", line, byLine[line], want)
		}
	}
}

// TestStartingIn: the sites that start within a range, both ends included,
// from sites sorted by their start.
func TestStartingIn(t *testing.T) {
	var byStart []*site
	for _, start := range []int{1, 3, 3, 5, 8} {
		byStart = append(byStart, &site{start: start})
	}
	for _, c := range []struct {
		a, b int
		want string
	}{
		{0, 0, "[]"}, {1, 1, "[1]"}, {2, 5, "[3 3 5]"}, {3, 3, "[3 3]"}, {6, 7, "[]"}, {5, 100, "[5 8]"}, {9, 9, "[]"},
	} {
		var got []int
		for _, s := range startingIn(byStart, c.a, c.b) {
			got = append(got, s.start)
		}
		if fmt.Sprint(got) != c.want {
			t.Errorf("%d..%d: %v, want %s", c.a, c.b, got, c.want)
		}
	}
}

// TestGenericOperators: in generic code, an operator is mutated when the
// replacement is valid for every type of the type set (the intersection of
// its elements); FnValue returns values of every type of it.
func TestGenericOperators(t *testing.T) {
	got := mutantsOf(instrumentSrc(t, `package p

type Stringer interface{ String() string }

type Ints interface {
	comparable
	~int | ~int64
}

func Any[T any](a T) T { return a }

func Concat[T ~int | ~string](a, b T) T { return a + b }

func Rem[T Ints](a, b T) T { return a % b }

func Quo[T ~int | ~float64](a, b T) T { return a / b }

func Bits[T interface{ ~uint8; Stringer }](a, b T) T { return a & b }

func Words[T ~string](a, b T) T { return a + b }

func Mixed[T ~int | ~[]byte](a T) T { return a }

func Narrowed[T interface {
	~int | ~[]byte
	~int
}](a, b T) T {
	return a - b
}

func Embedded[T interface{ Ints }](a, b T) T { return a % b }

func Both[T interface {
	~int | ~string
	~int
}](a, b T) T {
	return a - b
}
`, nil))
	var ops []string
	for k := range got {
		if !strings.Contains(k, "|FnValue|") {
			ops = append(ops, k)
		}
	}
	sort.Strings(ops)
	want := "[Bits|BitwiseOperator|a & b|a | b Both|ArithmeticOperator|a - b|a + b Embedded|ArithmeticOperator|a % b|a * b Narrowed|ArithmeticOperator|a - b|a + b Quo|ArithmeticOperator|a / b|a * b Rem|ArithmeticOperator|a % b|a * b]"
	if fmt.Sprint(ops) != want {
		t.Errorf("operators:\n%v\nwant:\n%s", ops, want)
	}
	for _, k := range []string{"Words|FnValue|func Words|return \"xyzzy\"", "Rem|FnValue|func Rem|return 1"} {
		if !got[k] {
			t.Errorf("missing %s", k)
		}
	}
	for k := range got {
		if strings.HasPrefix(k, "Any|") || strings.HasPrefix(k, "Concat|FnValue") || strings.HasPrefix(k, "Mixed|") {
			t.Errorf("a value not of every type: %s", k)
		}
	}
}

// TestLogicalOperands: each operand of && and || alone, besides the swap;
// for f() || f() too (two calls, which can tell where they are), none for
// a || a (the same program). The right operand alone is weak only when the
// left one, left out, has no side effects.
func TestLogicalOperands(t *testing.T) {
	res := instrumentSrc(t, "package p\n\nfunc F(a, b bool) bool { return a && b }\n\nfunc G(a bool) bool { return a || a }\n\n"+
		"func H(f func() bool) bool { return f() || f() }\n\nfunc L(f func() bool, b bool) bool { return f() && b }\n", nil)
	var got []string
	for _, m := range res.Mutants {
		if m.Mutator == "LogicalOperator" {
			got = append(got, fmt.Sprintf("%s|%s|%v", m.Original, m.Shown(), m.Weak))
		}
	}
	sort.Strings(got)
	want := "[a && b|a || b|true a && b|a|true a && b|b|true f() && b|b|false f() && b|f() || b|true f() && b|f()|true f() || f()|f() && f()|false f() || f()|left operand: f()|false f() || f()|right operand: f()|false]"
	if fmt.Sprint(got) != want {
		t.Errorf("logical mutants:\n%v\nwant:\n%s", got, want)
	}
}

// TestAssignmentOperators: a compound assignment's operator swapped as the
// binary operator's would be, and the right side alone (x += y → x = y),
// but for a shift and where it is the same (x &= 0, x *= 0 of an integer,
// right after var n int or t := ""); nothing that does not fit the types.
func TestAssignmentOperators(t *testing.T) {
	got := mutantsOf(instrumentSrc(t, `package p

func F(x, y int, f float64, s string, u uint) {
	x %= y
	x &= y
	x |= y
	x ^= y
	x &^= y
	x <<= u
	x >>= u
	f /= 2
	s += "a"
	x *= 0
	f *= 0
	x &= 0
	x |= 0
}

func G(y int, f float64, s string) (int, string, float64, int) {
	var n int
	n += y
	t := ""
	t += s
	z := 0.0
	z += f
	var o int
	o |= y
	var q int
	q ^= y
	w := 0
	w -= y
	return n, t, z, o + q + w
}
`, nil))
	var as []string
	for k := range got {
		if strings.Contains(k, "|AssignmentOperator|") {
			as = append(as, k[strings.Index(k, "|AssignmentOperator|")+len("|AssignmentOperator|"):])
		}
	}
	sort.Strings(as)
	want := "[f *= 0|f = 0 f /= 2|f *= 2 f /= 2|f = 2 n += y|n -= y o |= y|o &= y q ^= y|q |= y s += \"a\"|s = \"a\" w -= y|w += y w -= y|w = y x %= y|x *= y x %= y|x = y x &= 0|x |= 0 " +
		"x &= y|x = y x &= y|x |= y x &^= y|x &= y x &^= y|x = y x <<= u|x >>= u x >>= u|x <<= u x ^= y|x = y x ^= y|x |= y x |= 0|x &= 0 x |= 0|x = 0 x |= y|x &= y x |= y|x = y z += f|z -= f z += f|z = f]"
	if fmt.Sprint(as) != want {
		t.Errorf("assignments:\n%v\nwant:\n%s", as, want)
	}
}

// TestFloatLiterals: a float literal plus and minus one, unless that rounds
// to itself (in float32 for a float32); FnValue returns no value the
// function returns already or a literal mutant does (return 1.0: not return
// 1, return 0). A float literal of an integer type changes as an integer
// does, within the type (255.0 as a uint8: 254, not 256); one of a complex
// type is left alone.
func TestFloatLiterals(t *testing.T) {
	got := mutantsOf(instrumentSrc(t, "package p\n\nfunc Half(x float64) float64 { return x * 0.5 }\n\nfunc One() float64 { return 1.0 }\n\nfunc Big() float64 { return 1e300 }\n\nfunc Byte() uint8 { return 255.0 }\n\nfunc Single() float32 { return 100000000.0 }\n\nfunc Complex(x complex128) complex128 { return x * 1.5 }\n", nil))
	var ks []string
	for k := range got {
		if strings.Contains(k, "|NumberLiteral|") || strings.HasPrefix(k, "Big|FnValue|") || strings.HasPrefix(k, "One|FnValue|") {
			ks = append(ks, k)
		}
	}
	sort.Strings(ks)
	want := "[Big|FnValue|func Big|return 0 Big|FnValue|func Big|return 1 Byte|NumberLiteral|255.0|254 Half|NumberLiteral|0.5|-0.5 Half|NumberLiteral|0.5|1.5 One|NumberLiteral|1.0|0.0 One|NumberLiteral|1.0|2.0]"
	if fmt.Sprint(ks) != want {
		t.Errorf("mutants:\n%v\nwant:\n%s", ks, want)
	}
}

// TestCompositeLiterals: a composite literal with elements and a type
// written out is emptied, as its type is written ([...]T{a, b} → [2]T{});
// not under &, not with its type elided, not beside an error that is not
// nil, not a struct or an array of zero values (the same value; a slice of
// them has a length). Sites inside it stay.
func TestCompositeLiterals(t *testing.T) {
	got := mutantsOf(instrumentSrc(t, `package p

import "errors"

type T struct{ X int }

func F(a, b int) (int, error) {
	xs := []int{a + b}
	m := map[string]int{"a": 1}
	ts := []T{{X: 1}}
	p := &T{X: 2}
	arr := [...]string{"a", "b"}
	if a > b {
		return 0, errors.New("x")
	}
	_ = []int{}
	zs := []int{0}
	z := T{X: 0}.X + len([2]string{"", ""}[0])
	return len(xs) + len(m) + len(ts) + p.X + len(arr) + T{X: 3}.X + len(zs) + z, nil
}
`, nil))
	var cl []string
	for k := range got {
		if strings.Contains(k, "|CompositeLiteral|") {
			cl = append(cl, k[strings.Index(k, "|CompositeLiteral|")+len("|CompositeLiteral|"):])
		}
	}
	sort.Strings(cl)
	want := `[T{X: 3}|T{} [...]string{"a", "b"}|[2]string{} []T{{X: 1}}|[]T{} []int{0}|[]int{} []int{a + b}|[]int{} map[string]int{"a": 1}|map[string]int{}]`
	if fmt.Sprint(cl) != want {
		t.Errorf("composite literals:\n%v\nwant:\n%s", cl, want)
	}
	if !got["F|ArithmeticOperator|a + b|a - b"] {
		t.Error("the site inside a composite literal is gone")
	}
}

// TestMutateNoise: with MutateNoise, logging (but for the arid callees
// given), messages and literals beside an error are mutated too.
func TestMutateNoise(t *testing.T) {
	src := `package p

import (
	"errors"
	"log"
)

type logger struct{}

func (logger) Logf(string) {}

func F(x int) (int, error) {
	if x < 0 {
		log.Printf("negative %d", x)
		println("x")
		return 1, errors.New("negative")
	}
	return x, nil
}

func G(l logger) { l.Logf("x") }
`
	for _, noise := range []bool{false, true} {
		got := mutantsOf(instrumentSrc(t, src, &Options{AridCallees: []string{"example.com/m/p.logger.Logf"}, MutateNoise: noise}))
		for _, k := range []string{"F|CallStatement|log.Printf(\"negative %d\", x)|(removed)", "F|CallStatement|println(\"x\")|(removed)",
			"F|StringLiteral|\"negative\"|\"\"", "F|NumberLiteral|1|2"} {
			if got[k] != noise {
				t.Errorf("noise %v: %s made %v", noise, k, got[k])
			}
		}
		for k := range got {
			if strings.HasPrefix(k, "G|") && !strings.Contains(k, "|FnValue|") {
				t.Errorf("noise %v: an arid callee given mutated: %s", noise, k)
			}
		}
	}
}

// TestLoggingAndMessages: what only logs (print, println, fmt.Fprint* to
// os.Stderr, the log packages), only feeds logging (variables of the
// function that only logging reads, set by statements without calls), and
// messages (errors.New, fmt.Errorf, panic, a parameter named usage) is not
// mutated; what looks alike but is not, is. With MutateNoise, all of it is.
func TestLoggingAndMessages(t *testing.T) {
	src := `package p

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
)

var global int

func limit(n int) int { return n }

func list(n int) []int { return nil }

func ForFeeds(n int) {
	sum := 0
	for i := 0; i < n; i++ {
		sum += i * 2
	}
	slog.Info("sum", "sum", sum)
}

func ForCondCalls(n int) {
	sum := 0
	for i := 0; i < limit(n); i++ {
		sum += i * 2
	}
	slog.Info("sum", "sum", sum)
}

func ForPostCalls(n int) {
	sum := 0
	for i := 0; i < n; i = limit(i) {
		sum += i * 2
	}
	slog.Info("sum", "sum", sum)
}

func RangeFeeds(xs []int, n int) {
	sum := 0
	for i, v := range xs[n+1:] {
		sum += i * v
	}
	slog.Info("sum", "sum", sum)
}

func RangeOverCall(n int) {
	sum := 0
	for _, v := range list(n + 1) {
		sum += v * 2
	}
	slog.Info("sum", "sum", sum)
}

func RangeKeyNotOwn(xs []int, n int) {
	sum := 0
	for global = range xs[n+1:] {
		sum += 2
	}
	slog.Info("sum", "sum", sum)
}

func RangeValueNotOwn(xs []int, n int) {
	sum := 0
	for _, global = range xs[n+1:] {
		sum += 2
	}
	slog.Info("sum", "sum", sum)
}

func DeclFeeds(n int) {
	var a, b = n * 2, n + 1
	slog.Info("ab", "a", a, "b", b)
}

func DeclCalls(n int) {
	var a = limit(n) * 2
	slog.Info("a", "a", a)
}

func DeclMixed(n int) int {
	var a, keep = n * 2, n + 1
	slog.Info("a", "a", a)
	return keep
}

func TypeInside(n int) {
	x := 0
	if n > 0 {
		type T int
		x += int(T(n))
	}
	slog.Info("x", "x", x)
}

func BlockFeeds(n int) {
	x := 0
	{
		x += n * 2
	}
	slog.Info("x", "x", x)
}

func SetsGlobal(n int) {
	x := n * 2
	global = x
	slog.Info("x", "x", x)
}

func Recv(ch chan int) {
	if len(ch) > 0 {
		<-ch
	}
}

type Cfg struct{ Stderr io.Writer }

func Stderr(n int)          { fmt.Fprintln(os.Stderr, "n", n*2) }
func Stdout(n int)          { fmt.Fprintln(os.Stdout, "n", n*2) }
func Field(c Cfg, n int)    { fmt.Fprintln(c.Stderr, "n", n*2) }
func Writer(w io.Writer, n int) { fmt.Fprintln(w, "n", n*2) }
func Println(n int)         { println("n", n*2) }
func Scan() int {
	var n int
	fmt.Fscan(os.Stderr, &n)
	return n
}

func help(usage string) {}

type S struct{ f func(string) }

func Messages(s S, xs []string, n int) error {
	help("text")
	fmt.Println("a", "b")
	xs = append(xs, "x")
	s.f("y")
	_ = fmt.Sprintf("z")
	if n > 0 {
		panic("p")
	}
	if n < -1 {
		return fmt.Errorf("e %d", n)
	}
	return errors.New("f")
}
`
	count := func(opts *Options) map[string]int {
		got := map[string]int{}
		for _, m := range instrumentSrc(t, src, opts).Mutants {
			if m.Mutator != "FnValue" {
				got[m.Func]++
			}
		}
		return got
	}
	got := count(nil)
	for fn, arid := range map[string]bool{
		"ForFeeds": true, "ForCondCalls": false, "ForPostCalls": false, "RangeFeeds": true, "RangeOverCall": false,
		"RangeKeyNotOwn": false, "RangeValueNotOwn": false, "DeclFeeds": true, "DeclCalls": false, "DeclMixed": false,
		"TypeInside": false, "BlockFeeds": true, "SetsGlobal": false, "Recv": false,
		"Stderr": true, "Stdout": false, "Field": false, "Writer": false, "Println": true, "Scan": false,
	} {
		if (got[fn] == 0) != arid {
			t.Errorf("%s: %d mutants, want arid %v", fn, got[fn], arid)
		}
	}
	var msgs []string
	for _, m := range instrumentSrc(t, src, nil).Mutants {
		if m.Func == "Messages" && m.Mutator == "StringLiteral" {
			msgs = append(msgs, m.Original)
		}
	}
	if fmt.Sprint(msgs) != `["a" "b" "x" "y" "z"]` {
		t.Errorf("message literals mutated: %v", msgs)
	}
	noise := count(&Options{MutateNoise: true})
	for _, fn := range []string{"ForFeeds", "RangeFeeds", "DeclFeeds", "BlockFeeds", "Stderr", "Println"} {
		if noise[fn] == 0 {
			t.Errorf("%s with MutateNoise: no mutants", fn)
		}
	}
}

// TestZeroBefore: x += y is not made x = y right after x is declared with
// its zero value, in a block, a case or a select case; it is when x has
// another value, is declared further up or not by name, or is set by a
// plain assignment.
func TestZeroBefore(t *testing.T) {
	got := mutantsOf(instrumentSrc(t, `package p

type T struct{ n int }

func f() (int, error) { return 0, nil }

func other() {}

func Var(y int) int     { var n int; n += y; return n }
func Define(y int) int  { n := 0; n += y; return n }
func Valued(y int) int  { var n int = 5; n += y; return n }
func Second(y int) int  { var m, n = 3, 0; n += y; return m + n }
func SecondValued(y int) int { var n, m = 0, 3; m += y; return m + n }
func One(y int) int     { n := 1; n += y; return n }
func Plain(y int) int   { n := 2; n = 0; n += y; return n }
func Multi(y int) int   { n, err := f(); _ = err; n += y; return n }
func Pair(y int) int    { x, n := 1, 0; n += y; return x + n }
func Later(y int) int   { var n int; other(); n += y; return n }
func Param(n, y int) int { n += y; return n }
func Field(t T, y int) int { t.n = 0; t.n += y; return t.n }
func Const(y int) int   { n := 1; const k = 0; n += y + k; return n }
func Case(c, y int) int {
	switch c {
	case 1:
		var n int
		n += y
		return n
	}
	return 0
}
func Select(ch chan int, y int) int {
	select {
	case <-ch:
		var n int
		n += y
		return n
	}
}
`, nil))
	for fn, same := range map[string]bool{
		"Var": true, "Define": true, "Valued": false, "Second": true, "One": false,
		"Plain": false, "Multi": false, "Pair": true, "Later": false, "Param": false, "Case": true, "Select": true,
	} {
		if made := got[fn+"|AssignmentOperator|n += y|n = y"]; made == same {
			t.Errorf("%s: n = y made %v, want %v", fn, made, !same)
		}
	}
	for _, k := range []string{"Field|AssignmentOperator|t.n += y|t.n = y", "Const|AssignmentOperator|n += y + k|n = y + k", "SecondValued|AssignmentOperator|m += y|m = y"} {
		if !got[k] {
			t.Errorf("missing %s", k)
		}
	}
}

// TestCallSites: which calls MethodExpression changes, and which of its
// variants are weak: a drop that skips arguments with side effects, or
// TrimFunc's function, is not; nor are a builtin min or max hidden by a
// local name, one of one argument, a method, a function value, a call with
// a spread argument left out.
func TestCallSites(t *testing.T) {
	res := instrumentSrc(t, `package p

import (
	"strings"
)

type S struct{}

func (S) Index(s string) int { return len(s) }

func cut() string { return "x" }

func Calls(s string, xs []string, a, b int, f func(string) int, v S) (int, string, string, string, int, int, int) {
	n := min(a, b)
	m := max(a)
	trimmed := strings.TrimSpace(s)
	pre := strings.TrimPrefix(s, cut())
	fn := strings.TrimFunc(s, func(r rune) bool { return r == ' ' })
	i := v.Index(s) + f(s)
	{
		min := func(x, y int) int { return x }
		i += min(a, b)
	}
	return n + m, trimmed, pre, fn, i, strings.Index(s, "a"), len(strings.Join(xs, ","))
}
`, nil)
	var got []string
	for _, m := range res.Mutants {
		if m.Mutator == "MethodExpression" {
			got = append(got, fmt.Sprintf("%s|%s|%v", m.Original, m.Replacement, m.Weak))
		}
	}
	sort.Strings(got)
	want := "[min(a, b)|max(a, b)|true strings.Index(s, \"a\")|strings.LastIndex(s, \"a\")|true strings.TrimFunc(s, func(r rune) bool { return r == ' ' })|s|false strings.TrimPrefix(s, cut())|strings.TrimSuffix(s, cut())|true strings.TrimPrefix(s, cut())|s|false strings.TrimSpace(s)|s|true]"
	if fmt.Sprint(got) != want {
		t.Errorf("calls:\n%v\nwant:\n%s", got, want)
	}
}

// TestExprPredicates: what panicFree, sideEffectFree, pure and
// containsRecover make of expressions: p, s, u, r for each, "-" for false.
func TestExprPredicates(t *testing.T) {
	src := `package p

import "os"

type pt struct{ x int }

func (pt) M() int { return 0 }

func g() int { return 0 }

func F[N ~int | ~float64](a, b int, f, h float64, n, m N, p *pt, s pt, ps []pt, xs []int, ch chan int, i any) {
	_ = 1
	_ = (a)
	_ = -a
	_ = -xs[0]
	_ = <-ch
	_ = a / b
	_ = f / h
	_ = n / m
	_ = a << b
	_ = a == b
	_ = a == i
	_ = i == a
	_ = s.x
	_ = p.x
	_ = s.M
	_ = ps[0].x
	_ = xs[0]
	_ = os.Args
	_ = os.Exit
	_ = *p
	_ = func() int { return g() }
	_ = float64(a)
	_ = float64(g())
	_ = len(xs)
	_ = len(xs[g():])
	_ = copy(xs, xs)
	_ = s.M()
	_ = recover() != nil
	_ = func() bool { return recover() != nil }()
	_ = (recover)()
}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p/p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := newInfo()
	pkg, err := (&types.Config{Importer: &testImporter{fset: fset, std: importer.Default()}}).Check("example.com/m/p", fset, []*ast.File{f}, info)
	if err != nil {
		t.Fatal(err)
	}
	c := newCollector(&Package{Fset: fset, Types: pkg, Info: info}, &SourceFile{Rel: "p/p.go", Src: []byte(src), AST: f}, &Options{RTImport: rtImport})
	want := []string{
		"1 psu-", "(a) psu-", "-a ps--", "-xs[0] -s--", "<-ch ----", "a / b -s--", "f / h ps--", "n / m -s--",
		"a << b -s--", "a == b ps--", "a == i -s--", "i == a -s--", "s.x psu-", "p.x -su-", "s.M -s--", "ps[0].x -s--",
		"xs[0] -s--", "os.Args psu-", "os.Exit -s--", "*p -su-", "func() int { return g() } -s--",
		"float64(a) -s--", "float64(g()) ----", "len(xs) -s--", "len(xs[g():]) ----", "copy(xs, xs) ----",
		"s.M() ----", "recover() != nil ---r", "func() bool { return recover() != nil }() ----", "(recover)() ---r",
	}
	var got []string
	for _, st := range f.Decls[len(f.Decls)-1].(*ast.FuncDecl).Body.List {
		e := st.(*ast.AssignStmt).Rhs[0]
		flags := []byte("----")
		for k, b := range []bool{c.panicFree(e), c.sideEffectFree(e), c.pure(e), c.containsRecover(e)} {
			if b {
				flags[k] = "psur"[k]
			}
		}
		got = append(got, c.text(e)+" "+string(flags))
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestSameOperandsAndZero: a && a is left out only when a has no side
// effects and cannot panic; a * 0 is not made a / 0; an expression that
// calls recover is not wrapped (the call would no longer be the deferred
// function's).
func TestSameOperandsAndZero(t *testing.T) {
	got := mutantsOf(instrumentSrc(t, `package p

import "errors"

func Calls(f func() bool) bool { return f() && f() }

func Panics(xs []int) bool { return xs[0] > 0 && xs[0] > 0 }

func Plain(a bool) bool { return a && a }

func Zero(a int) int { return a * 0 }

func R() (err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("x")
		}
	}()
	return nil
}
`, nil))
	for _, k := range []string{
		"Calls|LogicalOperator|f() && f()|f() || f()",
		"Panics|LogicalOperator|xs[0] > 0 && xs[0] > 0|xs[0] > 0 || xs[0] > 0",
	} {
		if !got[k] {
			t.Errorf("no %s", k)
		}
	}
	for k := range got {
		if strings.HasPrefix(k, "Plain|LogicalOperator|") || strings.Contains(k, "|a / 0") || strings.Contains(k, "|recover() != nil|") {
			t.Errorf("%s", k)
		}
	}
}

// TestOperandTypes: an operand written on its own keeps the type it has in
// the expression where := would give it another: a shift of a constant (1
// << n is an int64 in x + 1<<n). Another expression of a constant gets no
// type written (2*k, whose type a parameter hides there), nor does a value
// returned beside the error (written as it is).
func TestOperandTypes(t *testing.T) {
	got := mutantsOf(instrumentSrc(t, `package p

import "errors"

type kind int

func Ret(n uint, kind int) (kind, error) { return 1 << n, errors.New("x") }

func Shl(n uint, x int64) int64 { return x + 1<<n }

func Shr(n uint, x int64) int64 { return x + (1 >> n) }

func Mul(k kind, kind int) bool { return k > 2*k }
`, &Options{ExcludeMutators: map[string]bool{"BitwiseOperator": true, "NumberLiteral": true}}))
	for _, k := range []string{
		"Shl|ArithmeticOperator|x + 1<<n|x - 1<<n",
		"Shr|ArithmeticOperator|x + (1 >> n)|x - (1 >> n)",
		"Mul|EqualityOperator|k > 2*k|k >= 2*k",
		"Ret|ErrorReturn|return 1 << n, errors.New(\"x\")|if false { _ = errors.New(\"x\") }; return 1 << n, nil",
	} {
		if !got[k] {
			t.Errorf("no %s", k)
		}
	}
}

// TestErrorReturnWhere: ErrorReturn applies to a return of values and an
// error that is not nil, on one line (labeled too), of the function it is in
// (a function literal's own); not to a bare return, one over several lines,
// return f() for several results, or return x, nil.
func TestErrorReturnWhere(t *testing.T) {
	res := instrumentSrc(t, `package p

import "errors"

func two() (int, error) { return 0, nil }

func Bare() (err error) {
	err = errors.New("x")
	return
}

func Labeled() error {
	goto L
L:
	return errors.New("x")
}

func Multi() error {
	return errors.New(
		"x")
}

func Call() (int, error) { return two() }

func Nil(x int) (int, error) { return x, nil }

func Yes(x int) (int, error) { return x, errors.New("x") }

func Outer() int {
	f := func(x int) (int, error) { return x, errors.New("x") }
	_, _ = f(1)
	return 0
}
`, nil)
	var got []string
	for _, m := range res.Mutants {
		if m.Mutator == "ErrorReturn" {
			got = append(got, m.Func+": "+m.Replacement)
		}
	}
	sort.Strings(got)
	if want := []string{"Labeled: return nil", "Outer: return x, nil", "Yes: return x, nil"}; !slices.Equal(got, want) {
		t.Errorf("ErrorReturn %q, want %q", got, want)
	}
}

// TestBesideErrors: a literal returned beside an error that is not nil is
// left out; which errors are not nil (a sentinel of another package, a
// composite literal, errors.New, an error checked with != nil, a field of it)
// and which may be (a field of another package's struct, a call of
// anything else, the else branch, a check against another error or of a
// pointer that is not an error); in a function literal of Read, unlike Read
// itself, the count is noise too; and a composite literal that is the error
// itself is mutated.
func TestBesideErrors(t *testing.T) {
	src := `package p

import (
	"errors"
	"io"
	"os"
)

type E struct{ msg string }

func (E) Error() string { return "" }

type T struct{}

type S struct{ err error }

var errOther = errors.New("other")

func wrap(err error) error { return err }

func Sentinel() (int, error) { return 10, io.EOF }

func Value() (int, error) { return 11, E{} }

func Call(err error) (int, error) { return 12, wrap(err) }

func Fn(f func() error) (int, error) { return 13, f() }

func Field(e *os.PathError) (int, error) { return 14, e.Err }

func Swapped(err error) (int, error) {
	if nil != err {
		return 15, err
	}
	return 0, nil
}

func Else(err error) (int, error) {
	if err != nil {
		return 0, errors.New("x")
	} else {
		return 16, err
	}
}

func Against(err error) (int, error) {
	if err != errOther {
		return 17, err
	}
	return 0, nil
}

func Ptr(e *E) (int, error) {
	if e != nil {
		return 18, wrap(e)
	}
	return 0, nil
}

func Own(s S) (int, error) {
	if s.err != nil {
		return 19, s.err
	}
	return 0, nil
}

func NotErr() (int, *T) { return 20, &T{} }

func Itself() (int, error) { return 0, E{msg: "x"} }

type R struct{}

func (R) Read(p []byte) (int, error) {
	f := func() (int, error) { return 21, io.EOF }
	_, _ = f()
	return 22, io.EOF
}
`
	res := instrumentSrc(t, src, nil)
	mutated := map[string]bool{}
	for _, m := range res.Mutants {
		mutated[m.Mutator+" "+m.Original] = true
	}
	for lit, want := range map[string]bool{
		"10": false, "11": false, "12": true, "13": true, "14": true, "15": false, "16": true,
		"17": true, "18": true, "19": false, "20": true, "21": false, "22": true,
	} {
		if mutated["NumberLiteral "+lit] != want {
			t.Errorf("%s: mutated %v, want %v", lit, !want, want)
		}
	}
	if !mutated[`CompositeLiteral E{msg: "x"}`] {
		t.Errorf("the error itself, a composite literal: not mutated")
	}
}

// TestNumbersLeftAlone: an integer is moved by one but where it is a file
// mode (of io/fs, not a type of the same name), the capacity of make or
// the size hint of a map, or a key; the length of make, the arguments of
// other calls and the values of keyed elements are moved.
func TestNumbersLeftAlone(t *testing.T) {
	res := instrumentSrc(t, `package p

import "os"

type FileMode uint32

func g(a, b int) int { return a + b }

func F(n int) ([]int, map[int]int, []int, os.FileMode, int, int, [3]int, map[int]string) {
	return make([]int, 4, 8), make(map[int]int, 16), make([]int, 5), 0o644, g(n, 3), max(n, 1, 2), [3]int{1: 9}, map[int]string{6: "x"}
}

func G() FileMode {
	var m FileMode = 600
	return m
}
`, nil)
	var moved []string
	for _, m := range res.Mutants {
		if m.Mutator == "NumberLiteral" && m.Func != "g" && !slices.Contains(moved, m.Original) {
			moved = append(moved, m.Original)
		}
	}
	if want := []string{"4", "5", "3", "1", "2", "9", "600"}; !slices.Equal(moved, want) {
		t.Errorf("moved %v, want %v", moved, want)
	}
}

// TestLoopControl: an unlabeled break swaps with continue in the innermost
// loop, not in a switch inside it, nor a labeled one, nor fallthrough; a
// continue of a function's final for (no condition) does not become break.
func TestLoopControl(t *testing.T) {
	res := instrumentSrc(t, `package p

func Loops(xs []int, n int) int {
L:
	for _, x := range xs {
		if x == 0 {
			break L
		}
		if x == 1 {
			continue
		}
		switch x {
		case 2:
			break
		case 3:
			fallthrough
		default:
			n++
		}
	}
	for i := 0; i < n; i++ {
		if i == 5 {
			break
		}
		func() {
			for {
				break
			}
		}()
	}
	for {
		if n > 0 {
			continue
		}
		return n
	}
}
`, nil)
	var got []string
	for _, m := range res.Mutants {
		if m.Mutator == "LoopControl" {
			got = append(got, fmt.Sprintf("%d %s->%s", m.Line, m.Original, m.Replacement))
		}
	}
	if want := []string{"10 continue->break", "23 break->continue", "27 break->continue"}; !slices.Equal(got, want) {
		t.Errorf("loop control %v, want %v", got, want)
	}
}

// TestIOCount: the count an io method returns holds beside its error (n
// bytes read, then io.EOF): its literals are mutated there, unlike beside
// the error of another function.
func TestIOCount(t *testing.T) {
	names := []string{"Read", "ReadAt", "Write", "WriteAt", "WriteString", "ReadFrom", "WriteTo", "Other"}
	src := "package p\n\nimport \"io\"\n\ntype T struct{}\n"
	for _, n := range names {
		src += "\nfunc (T) " + n + "() (int, error) { return 3, io.EOF }\n"
	}
	var got []string
	for _, m := range instrumentSrc(t, src, nil).Mutants {
		if m.Mutator == "NumberLiteral" && m.Replacement == "4" {
			got = append(got, m.Func[strings.LastIndexByte(m.Func, '.')+1:])
		}
	}
	if !slices.Equal(got, names[:7]) {
		t.Errorf("literals mutated beside the error in %v, want %v", got, names[:7])
	}
}

// TestLongTexts: the report cuts a text over 120 bytes, at a character; the
// keys and the code use it whole: operands that start alike are not the
// same (a && a), each has its own mutant, and a long callee is written out.
func TestLongTexts(t *testing.T) {
	long := strings.Repeat("x", 120)
	res := instrumentSrc(t, `package p

import "slices"

type T struct{ Aaaaaaaaaaaaaaaa, Bbbbbbbbbbbbbbbbbbbbb, Cccccccccccccccccccccc, Ddddddddddddddddddddd, Eeeeeeeeeeeeeeeeeeeeeeeeee int }

func F(s string) bool {
	return s == "`+long+`a" && s == "`+long+`b"
}

func G(s string) string { return "`+strings.Repeat("あ", 50)+`" + s }

type `+strings.Repeat("I", 120)+` int

func H(xs []`+strings.Repeat("I", 120)+`) `+strings.Repeat("I", 120)+` {
	return slices.Min[[]`+strings.Repeat("I", 120)+`](xs)
}
`, nil)
	keys := map[string]bool{}
	logical, swapped := 0, false
	for _, m := range res.Mutants {
		if keys[m.Key] {
			t.Errorf("key %s twice", m.Key)
		}
		keys[m.Key] = true
		if m.Mutator == "LogicalOperator" {
			logical++
		}
		for _, s := range []string{m.Original, m.Shown()} {
			if !utf8.ValidString(s) || len(s) > 120 {
				t.Errorf("report text %q", s)
			}
		}
		// The replacement is code: whole.
		if m.Func == "F" && m.Mutator == "LogicalOperator" && m.Replacement == `s == "`+long+`a" || s == "`+long+`b"` {
			swapped = true
		}
	}
	if !swapped {
		t.Error("no replacement with the operator swapped in the whole code")
	}
	if logical != 3 {
		t.Errorf("%d LogicalOperator mutants of two long operands that start alike, want 3", logical)
	}
}

// TestCut: a text of 120 bytes at most is shown whole; a longer one is cut
// to 117 bytes and "...", back to the start of the character there.
func TestCut(t *testing.T) {
	x := func(n int) string { return strings.Repeat("x", n) }
	for _, c := range []struct{ in, want string }{
		{x(118), x(118)},
		{x(120), x(120)},
		{x(121), x(117) + "..."},
		{x(116) + "あ" + x(10), x(116) + "..."}, // あ is bytes 116-118
		{x(115) + "あ" + x(10), x(115) + "..."},
		{x(114) + "あ" + x(10), x(114) + "あ..."}, // あ ends at 116
		{x(117) + "あ" + x(10), x(117) + "..."},
	} {
		if got := cut(c.in); got != c.want {
			t.Errorf("cut(%d bytes) = %q, want %q", len(c.in), got, c.want)
		}
	}
}
