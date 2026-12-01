package instrument

import (
	"bytes"
	"strconv"
	"testing"
)

// replacementSrc has sites whose replacements, written as they are shown,
// would not be the mutants: spaces in a literal, an operator of a nested
// operation that binds less, operands and calls over two lines (the line a
// call is on, at() sees, and those of the code after the site, After's).
const replacementSrc = `package p

import (
	"errors"
	"runtime"
	"strings"
)

var (
	Seen []int
	_    = strings.ToUpper // used without TrimSpace too
	_    = errors.Is       // and without New
)

func at() bool {
	_, _, line, _ := runtime.Caller(1)
	Seen = append(Seen, line)
	return true
}

func Spaces(s string) bool { return (s == "a  b") && (s == "a b") }

func Nested(a, b, c bool) bool { return a && b && c }

func Lines() bool {
	return at() &&
		at()
}

func Trim(s string) string {
	return strings.TrimSpace(
		s,
	)
}

func Not(b bool) bool {
	return !
	b
}

func Empty() []int {
	return []int{
		1,
	}
}

func Minus(x int) int { return x-0 }

func Err(fail bool) (string, error) {
	if fail {
		return "a  b", errors.New("x")
	}
	return "", nil
}

func After() int {
	_, _, line, _ := runtime.Caller(0)
	return line
}
`

// TestReplacementsApply: every mutant whose replacement is code, written
// over its site's source by hand (Line:Col to EndLine:EndCol), builds and
// does what the mutant does when the instrumented program activates it.
func TestReplacementsApply(t *testing.T) {
	if testing.Short() {
		t.Skip("builds programs")
	}
	res := instrumentSrc(t, replacementSrc, nil)
	const main = `package main

import (
	"fmt"

	"example.com/m/p"
)

func main() {
	fmt.Println(p.Spaces("a  b"), p.Spaces("a b"))
	for _, a := range []bool{false, true} {
		for _, b := range []bool{false, true} {
			for _, c := range []bool{false, true} {
				fmt.Print(p.Nested(a, b, c), " ")
			}
		}
	}
	fmt.Println(p.Lines(), p.Seen, p.After())
	fmt.Printf("%q %v %v %v\n", p.Trim(" x "), p.Not(true), p.Empty(), p.Minus(5))
	fmt.Println(p.Err(true))
}
`
	instrumented := buildProgram(t, map[string]string{"p/p.go": string(res.Out), "main.go": main})
	src := []byte(replacementSrc)
	at := func(line, col int) int {
		off := 0
		for range line - 1 {
			off += bytes.IndexByte(src[off:], '\n') + 1
		}
		return off + col - 1
	}
	symbolic := map[string]bool{"CallStatement": true, "AssignmentStatement": true, "BlockStatement": true, "FnValue": true}
	tried := map[string]int{}
	for _, m := range res.Mutants {
		// at's own mutants change which frame it reads, where the
		// instrumented code has frames of its own (a site is a function
		// literal).
		if symbolic[m.Mutator] || m.Func == "at" {
			continue
		}
		tried[m.Func]++
		want, err := instrumented("GOMUTATOR_ACTIVE=p/p.go#" + strconv.Itoa(m.Local))
		if err != nil {
			t.Errorf("%s %s %q: the instrumented program: %v\n%s", m.Func, m.Mutator, m.Replacement, err, want)
			continue
		}
		a, b := at(m.Line, m.Col), at(m.EndLine, m.EndCol)
		mutated := string(src[:a]) + m.Replacement + string(src[b:])
		got, err := buildProgram(t, map[string]string{"p/p.go": mutated, "main.go": main})()
		if err != nil || got != want {
			t.Errorf("%s %s %q written by hand: %q, %v; the mutant: %q", m.Func, m.Mutator, m.Replacement, got, err, want)
		}
	}
	for _, f := range []string{"Spaces", "Nested", "Lines", "Trim", "Not", "Empty", "Minus", "Err"} {
		if tried[f] == 0 {
			t.Errorf("no mutant of %s", f)
		}
	}
}
