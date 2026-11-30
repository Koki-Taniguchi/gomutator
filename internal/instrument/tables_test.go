package instrument

import (
	"slices"
	"sort"
	"strings"
	"testing"
)

// mutantsOf returns "Func|Mutator|Original|Replacement" for every mutant.
func mutantsOf(res *FileResult) map[string]bool {
	got := map[string]bool{}
	for _, m := range res.Mutants {
		got[m.Func+"|"+m.Mutator+"|"+m.Original+"|"+m.Replacement] = true
	}
	return got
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

// TestCallSwaps: each swap of MethodExpression, both ways.
func TestCallSwaps(t *testing.T) {
	got := mutantsOf(instrumentSrc(t, `package p

import (
	"bytes"
	"math"
	"strings"
)

func Swaps(s, u string, b []byte, x, y float64, i, j int) (bool, bool, string, string, int, int, bool, bool, float64, float64, float64, float64, int, int) {
	return strings.HasPrefix(s, u), strings.HasSuffix(s, u), strings.ToUpper(s), strings.ToLower(s), strings.Index(s, u), strings.LastIndex(s, u),
		bytes.HasPrefix(b, b), bytes.HasSuffix(b, b), math.Min(x, y), math.Max(x, y), math.Floor(x), math.Ceil(x), min(i, j), max(i, j)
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
	} {
		for _, k := range []string{"Swaps|MethodExpression|" + pair[0] + "|" + pair[1], "Swaps|MethodExpression|" + pair[1] + "|" + pair[0]} {
			if !got[k] {
				t.Errorf("no %s", k)
			}
		}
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

func Kept(f *os.File, w *bufio.Writer, mu *sync.RWMutex, wg *sync.WaitGroup, bb *bytes.Buffer, ctx context.Context, other func()) {
	_, cancel := context.WithCancel(ctx)
	cancel()
	f.Close()
	f.Sync()
	w.Flush()
	mu.Unlock()
	mu.RUnlock()
	wg.Done()
	bb.Grow(1)
	bb.Reset()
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
	if strings.Join(removed, ",") != "bb.Reset(),other()" {
		t.Errorf("call statements removed: %v, want bb.Reset() and other()", removed)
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
// other results set to their zero values.
func TestFnValueCandidates(t *testing.T) {
	got := mutantsOf(instrumentSrc(t, `package p

type point struct{ x int }
type flag bool

func B() bool { return true }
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
		"B: return false", // not true: what it returns already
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
		"U: return 0",
		"U: return 1",
	}
	if !slices.Equal(fn, want) {
		t.Errorf("FnValue:\n%s\nwant:\n%s", strings.Join(fn, "\n"), strings.Join(want, "\n"))
	}
}
