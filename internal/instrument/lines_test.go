package instrument

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/gomutator/internal/rtsrc"
)

// linesSrc has sites over two lines whose operands show where they are
// evaluated: T, F and N note the line they are called from (Seen), Index and
// Ptr return the line of a panic.
const linesSrc = `package p

import (
	"runtime"
	"strings"
)

var Seen []int

func mark() { _, _, l, _ := runtime.Caller(2); Seen = append(Seen, l) }

func T() bool { mark(); return true }

func F() bool { mark(); return false }

func N() int { mark(); return 1 }

func And() bool {
	return T() &&
		T()
}

func Or() bool {
	return F() ||
		F()
}

func Sum() int {
	return N() +
		N()
}

func Neg() int {
	return -
		N()
}

func Max() int {
	return max(N(),
		N())
}

func Assign() int {
	x := 1
	x +=
		N()
	return x
}

func Index(v []bool) (l int) {
	defer func() {
		if recover() != nil {
			l = panicAt()
		}
	}()
	if v[0] &&
		v[0] {
		return 1
	}
	return 0
}

func Ptr(p *struct{ ok bool }) (l int) {
	defer func() {
		if recover() != nil {
			l = panicAt()
		}
	}()
	_ = p.ok &&
		T()
	return 0
}

func panicAt() int {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(1, pcs)])
	inRuntime := false
	for {
		f, more := frames.Next()
		if strings.HasPrefix(f.Function, "runtime.") {
			inRuntime = true
		} else if inRuntime {
			return f.Line
		}
		if !more {
			return 0
		}
	}
}
`

// TestOperandLines: an operand on a line of its own is evaluated on that
// line, with a mutant active and without, so that what it shows (a
// callee's runtime.Caller, a panic's line) is what the source, or the source
// with the mutant written into it, shows: the right operand alone of
// T() &&\n T() calls T on the second line. The site's own operation sits
// on another line then, which nothing shows here (&&, +, -, max, +=; a
// division's panic would). v[0] &&\n v[0] gets the right operand alone: its
// panic is on the second line. (_ = v[0] && v[0] has no sites.)
func TestOperandLines(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a program")
	}
	res := instrumentSrc(t, linesSrc, nil)
	main := `package main

import (
	"fmt"

	"example.com/m/p"
)

func main() {
	show := func(name string, f func()) { p.Seen = nil; f(); fmt.Println(name, p.Seen) }
	show("And", func() { p.And() })
	show("Or", func() { p.Or() })
	show("Sum", func() { p.Sum() })
	show("Neg", func() { p.Neg() })
	show("Max", func() { p.Max() })
	show("Assign", func() { p.Assign() })
	show("Index", func() { p.Seen = append(p.Seen, p.Index(nil)) })
	show("Ptr", func() { p.Seen = append(p.Seen, p.Ptr(nil)) })
}
`
	dir := t.TempDir()
	for name, text := range withDecls(map[string]string{
		"go.mod":            "module example.com/m\n\ngo 1.27\n",
		"p/p.go":            string(res.Out),
		"gomutatorrt/rt.go": rtsrc.Source(),
		"main.go":           main,
	}) {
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
	run := func(env ...string) map[string]string {
		cmd := exec.Command(bin)
		cmd.Env = append(cleanEnv(), env...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %v", env, err)
		}
		got := map[string]string{}
		for line := range strings.Lines(string(out)) {
			name, seen, _ := strings.Cut(strings.TrimSpace(line), " ")
			got[name] = seen
		}
		return got
	}
	// What the source shows, and the source with each mutant written in.
	orig := map[string]string{"And": "[19 20]", "Or": "[24 25]", "Sum": "[29 30]", "Neg": "[35]", "Max": "[39 40]", "Assign": "[46]", "Index": "[56]", "Ptr": "[69]"}
	want := map[string]string{
		"And|T() || T()": "[19]", "And|left operand: T()": "[19]", "And|right operand: T()": "[20]",
		"Or|F() && F()": "[24]", "Or|left operand: F()": "[24]", "Or|right operand: F()": "[25]",
		"Sum|N() - N()":            "[29 30]",
		"Neg|N()":                  "[35]",
		"Max|min(N(), N())":        "[39 40]",
		"Assign|x -= N()":          "[46]",
		"Assign|x = N()":           "[46]",
		"Index|v[0] || v[0]":       "[56]",
		"Index|left operand: v[0]": "[56]", "Index|right operand: v[0]": "[57]",
		"Ptr|p.ok || T()": "[69]", "Ptr|p.ok": "[69]", "Ptr|T()": "[70 0]",
	}
	for _, env := range [][]string{nil, {"GOMUTATOR_NOTWIN=1"}} {
		got := run(env...)
		for name, w := range orig {
			if got[name] != w {
				t.Errorf("%v: %s shows %s, the source %s", env, name, got[name], w)
			}
		}
	}
	tried := map[string]bool{}
	for _, m := range res.Mutants {
		k := m.Func + "|" + m.Shown()
		w, ok := want[k]
		if !ok || m.Mutator == "FnValue" {
			continue
		}
		tried[k] = true
		got := run("GOMUTATOR_ACTIVE=p/p.go#" + strconv.Itoa(m.Local))
		if got[m.Func] != w {
			t.Errorf("%s %s -> %s shows %s, the source with it %s", m.Func, m.Original, m.Replacement, got[m.Func], w)
		}
	}
	for k := range want {
		if !tried[k] {
			t.Errorf("no mutant %s", k)
		}
	}
	if t.Failed() {
		fmt.Println(string(res.Out))
	}
}
