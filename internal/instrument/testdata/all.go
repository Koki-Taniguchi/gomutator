package p

import (
	"errors"
	"strings"
)

const limit = 3

var errBad = errors.New("bad")

type T struct{ n int }

func (t *T) Inc() { t.n++ }

func (t *T) Reset() {
	t.n = 0
}

func record(int) {}

func Div(a, b int) int { return a / b }

func Logic(a, b bool) bool { return a && b || !a }

func Compare(x int) bool { return x > limit }

func Neg(f float64) float64 { return -f }

func Text(s string) (string, error) {
	if strings.HasPrefix(s, "a") {
		return "", errBad
	}
	if s == "" {
		return "", errors.New("empty")
	}
	return strings.TrimSpace(s) + "!", nil
}

func Loop(xs []int, p *T) (n int) {
	for _, x := range xs {
		if x < 0 {
			continue
		}
		n += x * 2
		n++
		record(n)
		if n > 100 || p.n == 1 {
			break
		}
	}
	return n
}

func Kinds(m map[string]int, xs []float64, ch chan int, s string, u uint) (float64, string, error) {
	total := 0.5
	for i := range xs {
		total += xs[i] / 2.0
	}
	switch v := m[s]; {
	case v > 10:
		total *= 1.5
	case v%2 == 0:
		total -= float64(v << 1)
	default:
		total = -total
	}
	select {
	case n := <-ch:
		total += float64(n)
	default:
	}
	defer record(len(s))
	go record(0)
	f := func(x int) int { return x &^ 1 }
	if _, ok := m["k"]; !ok && u>>2 != 0 {
		return total, "", nil
	}
	label := s + "-" + strings.Repeat("x", f(int(u)))
	if len(label) >= limit {
		return 0, "", errors.New("too long: " + label)
	}
	return total, label, nil
}

// Ignored keeps its code: no mutants.
//
//gomutator:ignore
func Ignored(x int) int { return x + 1 }

func Generic[V int | float64](xs []V) V {
	var sum V
	for _, x := range xs {
		sum += x
	}
	return sum
}

func Nil(p *T) int {
	if p == nil {
		return -1
	}
	return p.n % 3
}

var table = []int{1, 2, 3}

var size = len(table) * 2

var Exported = "e" + "x"

func Lookup(i int) int { return table[i] + size }

func key() string { return "k" }

// Statements whose parts cannot hold a site of their own: a for loop's
// post statement, a deferred or started call, the left side of an
// assignment that calls or spans lines.
func Statements(xs []int, m map[string]int, s string) (n int) {
	for i := 0; i < len(xs); i++ {
		n += xs[i]
	}
	for i := 0; i < len(xs); i += 2 {
		n -= xs[i]
	}
	for i := 0; i < len(xs); record(i) {
		i++
	}
	for {
		if n > 10 {
			break
		}
		n++
	}
	defer strings.ToUpper(s)
	go strings.ToLower(s)
	m[key()] += 1
	xs[min(0,
		n)] += 2
	a, b := n, len(s)
	a, b = b, a
	return a - b
}

// Contains calls a function that is neither swapped nor left out: its
// condition is the only site.
func Contains(s string) int {
	if strings.Contains(s, "a") {
		return 1
	}
	return 0
}

// Flag is a condition on a variable, written inline.
func Flag(ok bool) int {
	if ok {
		return 1
	}
	return 0
}

// Concat: s += t right after s := "" is s = t, the only variant there would
// be: no site. An operand over lines is not written twice.
func Concat(t string, xs []int) string {
	s := ""
	s += t
	xs[len(xs)-
		1]++
	return s
}
