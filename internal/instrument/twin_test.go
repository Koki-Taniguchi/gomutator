package instrument

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/gomutator/internal/rtsrc"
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

func RecoversSpaced(n int) bool { return recover () != nil && n > 0 }

func RecoversCommented(n int) bool { return recover/* x */() != nil && n > 0 }

func Shadows(n int) int {
	recover := func() int { return n }
	return recover() + 1
}

func Caller(n int) int {
	_, _, line, _ := runtime.Caller(1)
	return line + n
}

func init() { g = g + 1 }

func main() { g = g + 1 }

func (t *T) init() int { return t.n + 1 }

func (t T) Get() int { return t.n + 1 }

type List[E any] struct{ n int }

func (l *List[E]) Len() int { return l.n + 1 }

func (l List[E]) Cap() int { return l.n + 1 }

// Documented has a doc comment.
func Documented(n int) int { return n + 1 }

//go:noinline
func Directive(n int) int { return n + 1 }

func NoMutants() {}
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
	var withCopy []string
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && !strings.HasPrefix(fd.Name.Name, "_gm") {
			body := res.Out[fset.Position(fd.Body.Pos()).Offset:fset.Position(fd.Body.End()).Offset]
			if strings.Contains(string(body), "_gmT") {
				withCopy = append(withCopy, fd.Name.Name)
			}
		}
	}
	// A recover however it is written, the builtin's; Shadows calls a
	// function value of its own, which may read the stack
	// (TestCopyNotSeenThroughValues).
	if strings.Join(withCopy, " ") != "Add Inc init Get Documented" || len(twins) != 5 {
		t.Fatalf("copies of %v (%d), want Add, Inc, T.init, Get, Documented:\n%s", withCopy, len(twins), res.Out)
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

// buildProgram builds a program of a module made of files (and the
// runtime), and returns what runs it with env: its output and error.
func buildProgram(t *testing.T, files map[string]string) func(env ...string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	files["go.mod"] = "module example.com/m\n\ngo 1.27\n"
	files["gomutatorrt/rt.go"] = rtsrc.Source()
	for name, text := range withDecls(files) {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(dir, "prog")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = dir
	build.Env = append(cleanEnv(), "GOWORK=off", "GOFLAGS=")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return func(env ...string) (string, error) {
		cmd := exec.Command(bin)
		cmd.Env = append(cleanEnv(), env...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
}

// TestRecoverWrittenApart: a deferred function whose recover is written
// with a space or a comment before its parentheses has no copy, which would
// make the recover no longer the deferred function's own: with the mutant
// that panics (x == 0 -> x != 0), it recovers the panic.
func TestRecoverWrittenApart(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a program")
	}
	res := instrumentSrc(t, `package p

var Seen bool

func catcher(n int) {
	if recover () != nil {
		Seen = n > 0
	}
}

func catcher2(n int) {
	if recover/* x */() != nil {
		Seen = n > 0
	}
}

func Run(x int) int {
	defer catcher(1)
	if x == 0 {
		return 0
	}
	panic("boom")
}

func Run2(x int) int {
	defer catcher2(1)
	if x == 0 {
		return 0
	}
	panic("boom")
}
`, nil)
	run := buildProgram(t, map[string]string{
		"p/p.go":  string(res.Out),
		"main.go": "package main\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/m/p\"\n)\n\nfunc main() {\n\tp.Run(0)\n\tp.Run2(0)\n\tfmt.Println(p.Seen)\n}\n",
	})
	tried := 0
	for _, m := range res.Mutants {
		if m.Original != "x == 0" || m.Replacement != "x != 0" {
			continue
		}
		tried++
		if out, err := run("GOMUTATOR_ACTIVE=p/p.go#" + strconv.Itoa(m.Local)); err != nil || out != "true\n" {
			t.Errorf("%s with x != 0: %q, %v", m.Func, out, err)
		}
	}
	if tried != 2 {
		t.Errorf("%d mutants x != 0, want 2", tried)
	}
}

// TestCopyNotSeenThroughValues: a function that calls a function value (a
// parameter named recover here, which hides the builtin) has no copy, nor
// do the functions that call it: the value may be a function of another
// package that reads the stack (its caller's name, or frames further up),
// which the package's own files do not show. With the mutant of F active
// (x == 0 -> x != 0), Catch calls the reader, which sees Catch, as in the
// program without the instrumentation, and Outer above it.
func TestCopyNotSeenThroughValues(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a program")
	}
	res := instrumentSrc(t, `package p

func F(x int) bool { return x == 0 }

func Catch(recover func() string, n int) string {
	if n > 0 {
		return recover()
	}
	return ""
}

func Outer(read func() string, n int) string {
	if n > 1 {
		return Catch(read, n-1)
	}
	return ""
}
`, nil)
	run := buildProgram(t, map[string]string{
		"p/p.go": string(res.Out),
		"reader/reader.go": `package reader

import (
	"runtime"
	"strings"
)

// Callers names its caller and the function that called it.
func Callers() string {
	var names []string
	for _, skip := range []int{1, 2} {
		pc, _, _, _ := runtime.Caller(skip)
		name := runtime.FuncForPC(pc).Name()
		names = append(names, name[strings.LastIndexByte(name, '.')+1:])
	}
	return strings.Join(names, " ")
}
`,
		"main.go": "package main\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/m/p\"\n\t\"example.com/m/reader\"\n)\n\nfunc main() {\n\tif p.F(1) {\n\t\tfmt.Println(p.Outer(reader.Callers, 2))\n\t}\n}\n",
	})
	tried := 0
	for _, m := range res.Mutants {
		if m.Func != "F" || m.Replacement != "x != 0" {
			continue
		}
		tried++
		if out, err := run("GOMUTATOR_ACTIVE=p/p.go#" + strconv.Itoa(m.Local)); err != nil || out != "Catch Outer\n" {
			t.Errorf("with x != 0: %q, %v, want the frames of Catch and Outer", out, err)
		}
	}
	if tried != 1 {
		t.Errorf("%d mutants x != 0, want 1", tried)
	}
}
