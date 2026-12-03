package instrument

import (
	"strings"
	"testing"
)

// lineDirectiveSrc has a site with a line directive between its operands:
// the right operand's panic is at virtual.go:80, and so are the positions
// after it (G's panic, virtual.go:84).
const lineDirectiveSrc = `package p

import (
	"runtime"
	"strconv"
	"strings"
)

func F(v []bool, i int) bool {
	return v[0] || /*line virtual.go:80:1*/ v[i]
}

func G(v []bool, i int) bool {
	return v[i]
}

// Where returns the position of f's panic.
func Where(f func()) (pos string) {
	defer func() {
		recover()
		pcs := make([]uintptr, 32)
		frames := runtime.CallersFrames(pcs[:runtime.Callers(1, pcs)])
		inRuntime := false
		for {
			f, more := frames.Next()
			if strings.HasPrefix(f.Function, "runtime.") {
				inRuntime = true
			} else if inRuntime {
				pos = f.File[strings.LastIndexByte(f.File, '/')+1:] + ":" + strconv.Itoa(f.Line)
				return
			}
			if !more {
				return
			}
		}
	}()
	f()
	return ""
}
`

// TestLineDirectiveInASite: a site that holds a line directive is left as
// it is: the instrumented code would drop the comment, and with it what the
// directive says of the positions after it. The instrumented program shows
// the positions the source does, and no mutant is made of the site.
func TestLineDirectiveInASite(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a program")
	}
	res := instrumentSrc(t, lineDirectiveSrc, nil)
	for _, m := range res.Mutants {
		if m.Func == "F" && m.Mutator == "LogicalOperator" {
			t.Errorf("a mutant of the site with a line directive: %s -> %s", m.Original, m.Replacement)
		}
	}
	main := "package main\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/m/p\"\n)\n\nfunc main() {\n\tfmt.Println(p.Where(func() { p.F([]bool{false}, 1) }), p.Where(func() { p.G(nil, 0) }))\n}\n"
	want, err := buildProgram(t, map[string]string{"p/p.go": lineDirectiveSrc, "main.go": main})()
	if err != nil || want != "virtual.go:80 virtual.go:84\n" {
		t.Fatalf("the source: %q, %v", want, err)
	}
	run := buildProgram(t, map[string]string{"p/p.go": string(res.Out), "main.go": main})
	for _, env := range [][]string{nil, {"GOMUTATOR_NOTWIN=1"}} {
		if got, err := run(env...); err != nil || got != want {
			t.Errorf("%v: %q, %v, want the source's %q", env, got, err, want)
		}
	}
}

// TestLineCommentNotADirective: a //line comment is a directive only where
// its line starts (the compiler's rule); written after code or indented, it
// is a comment that moves nothing (so is one without a :line), and the
// site that holds it has its mutants (the operator swapped, each operand
// alone). The one at column 1 still keeps its site as it is. Either way the
// instrumented program, with the copies and without, shows the positions
// the source does.
func TestLineCommentNotADirective(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a program")
	}
	for _, c := range []struct {
		name, site string
		mutants    int
	}{
		{"after code", "return v[0] || //line virtual.go:80\n\t\tv[i]", 3},
		{"indented", "return v[0] ||\n\t//line virtual.go:80\n\t\tv[i]", 3},
		{"without a line", "return v[0] ||\n//line of reasoning\n\t\tv[i]", 3},
		{"at column 1", "return v[0] ||\n//line virtual.go:80\n\t\tv[i]", 0},
		{"at column 1 CRLF", "return v[0] ||\n//line virtual.go:80\r\n\t\tv[i]", 0},
		{"block comment with CR in filename", "return v[0] || /*line vir\rtual.go:80*/ v[i]", 0},
		{"line comment with CR in filename", "return v[0] ||\n//line vir\rtual.go:80\n\t\tv[i]", 0},
		{"block comment with LF in filename", "return v[0] || /*line vir\ntual.go:80*/ v[i]", 0},
		{"block comment with interior CR", "return v[0] || /*li\rne virtual.go:80*/ v[i]", 3},
		{"line comment with interior CR", "return v[0] ||\n//li\rne virtual.go:80\n\t\tv[i]", 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			src := strings.Replace(lineDirectiveSrc, "return v[0] || /*line virtual.go:80:1*/ v[i]", c.site, 1)
			res := instrumentSrc(t, src, nil)
			n := 0
			for _, m := range res.Mutants {
				if m.Func == "F" && m.Mutator == "LogicalOperator" {
					n++
				}
			}
			if n != c.mutants {
				t.Errorf("%d mutants of F's ||, want %d", n, c.mutants)
			}
			main := "package main\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/m/p\"\n)\n\nfunc main() {\n\tfmt.Println(p.Where(func() { p.F([]bool{false}, 1) }), p.Where(func() { p.G(nil, 0) }))\n}\n"
			want, err := buildProgram(t, map[string]string{"p/p.go": src, "main.go": main})()
			if err != nil || strings.Contains(want, "tual.go") != (c.mutants == 0) {
				t.Fatalf("the source: %q, %v", want, err) // the compiler's rule
			}
			run := buildProgram(t, map[string]string{"p/p.go": string(res.Out), "main.go": main})
			for _, env := range [][]string{nil, {"GOMUTATOR_NOTWIN=1"}} {
				if got, err := run(env...); err != nil || got != want {
					t.Errorf("%v: %q, %v, want the source's %q", env, got, err, want)
				}
			}
		})
	}
}
