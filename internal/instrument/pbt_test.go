package instrument

import (
	"bufio"
	"bytes"
	"cmp"
	"fmt"
	mrand "math/rand"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/quick"

	"github.com/Koki-Taniguchi/gomutator/internal/rtsrc"
)

// TestTokenHashIgnoresLayout: the hash of a scope depends on its tokens, not
// on white space or comments, nor on whether a semicolon is written or a
// line break inserts it, nor on one before a ")" or "}"; a changed token
// changes it.
func TestTokenHashIgnoresLayout(t *testing.T) {
	toks := []string{"a", "b", "x1", "0", "42", "1.5", `"s"`, "`r`", "+", "-", "*", "/", "%", "==", "!=", "<",
		"&&", "||", "!", "(", ")", "{", "}", "[", "]", ",", ".", ":=", "=", "func", "return", "if", "for"}
	spaces := []string{" ", "\t", "  ", " /* c */ "}                       // no semicolon
	semis := []string{"; ", ";\n", "\n", "\n\n", " // c\n", " /* c\n */ "} // one semicolon
	// ends reports whether a line break after tok inserts a semicolon.
	ends := func(tok string) bool {
		switch tok {
		case "func", "if", "for":
			return false
		case "return", ")", "]", "}":
			return true
		}
		return !strings.ContainsAny(tok[:1], "+-*/%=!<&|({[,.:")
	}
	f := func(seed uint64) bool {
		r := rand.New(rand.NewPCG(seed, 0))
		pick := func(xs []string) string { return xs[r.IntN(len(xs))] }
		ts := make([]string, 1+r.IntN(30))
		semi := make([]bool, len(ts)) // a semicolon after ts[i]
		for i := range ts {
			ts[i] = toks[r.IntN(len(toks))]
			semi[i] = r.IntN(2) == 0
		}
		layout := func(ts []string) []byte {
			var b strings.Builder
			for i, tok := range ts {
				if i > 0 {
					switch prev := ts[i-1]; {
					case tok == ")" || tok == "}":
						b.WriteString(pick(append(spaces, semis...)))
					case !ends(prev):
						b.WriteString(pick(append(spaces, "\n", " // c\n")))
					case semi[i-1]:
						b.WriteString(pick(semis))
					default:
						b.WriteString(pick(spaces))
					}
				}
				b.WriteString(tok)
			}
			return []byte(b.String())
		}
		one, other := layout(ts), layout(ts) // two random layouts
		if h := tokenHash(one); h != tokenHash(other) || len(h) != 16 {
			return false
		}
		changed := append([]string(nil), ts...)
		i := r.IntN(len(changed))
		for changed[i] == ts[i] {
			changed[i] = toks[r.IntN(len(toks))]
		}
		return tokenHash([]byte(strings.Join(ts, " "))) != tokenHash([]byte(strings.Join(changed, " ")))
	}
	if err := quick.Check(f, quickConfig(t, quick.Config{MaxCount: 1000})); err != nil {
		t.Error(err)
	}
}

// progGen writes random Go functions over the parameters
// (a, b, c int, s, u string, p, q bool, x, y float64) and the constants
// k1, k2 and k3.
type progGen struct {
	r     *rand.Rand
	multi bool // break lines inside expressions
}

const params = "a, b, c int, s, u string, p, q bool, x, y float64"

var resultTypes = []string{"int", "bool", "string", "float64"}

func (g *progGen) pick(xs ...string) string { return xs[g.r.IntN(len(xs))] }

func (g *progGen) br() string {
	if g.multi && g.r.IntN(3) == 0 {
		return "\n\t\t"
	}
	return ""
}

// expr returns an expression of type typ. Divisors are variables, so that no
// constant expression divides by zero; a variable divisor that is zero
// panics alike with and without mutants.
func (g *progGen) expr(typ string, depth int) string {
	d := depth - 1
	leaf := depth <= 0 || g.r.IntN(4) == 0
	switch typ {
	case "int":
		if leaf {
			return g.pick("a", "b", "c", "1", "3", "k1")
		}
		switch g.r.IntN(7) {
		case 0:
			return "(" + g.expr("int", d) + " " + g.pick("+", "-", "*", "&", "|", "^", "&^") + " " + g.br() + g.expr("int", d) + ")"
		case 1:
			return "(" + g.expr("int", d) + " " + g.pick("/", "%") + " " + g.pick("a", "b", "c") + ")"
		case 2:
			return "(" + g.expr("int", d) + " " + g.pick("<<", ">>") + " " + g.pick("1", "2") + ")"
		case 3:
			return g.pick("min", "max") + "(" + g.expr("int", d) + ", " + g.br() + g.expr("int", d) + ")"
		case 4:
			return "strings." + g.pick("Index", "LastIndex") + "(" + g.expr("string", d) + ", " + g.expr("string", d) + ")"
		case 5:
			return "len(" + g.expr("string", d) + ")"
		default:
			return "-(" + g.expr("int", d) + ")"
		}
	case "bool":
		if leaf {
			return g.pick("p", "q", "true", "false", "k3")
		}
		switch g.r.IntN(6) {
		case 0:
			return "(" + g.expr("int", d) + " " + g.pick("<", "<=", ">", ">=", "==", "!=") + " " + g.br() + g.expr("int", d) + ")"
		case 1:
			return "(" + g.expr("bool", d) + " " + g.pick("&&", "||") + " " + g.br() + g.expr("bool", d) + ")"
		case 2:
			return "!" + g.expr("bool", d)
		case 3:
			return "strings." + g.pick("HasPrefix", "HasSuffix") + "(" + g.expr("string", d) + ", " + g.expr("string", d) + ")"
		case 4:
			return "(" + g.expr("string", d) + " " + g.pick("==", "<") + " " + g.expr("string", d) + ")"
		default:
			return "(" + g.expr("float64", d) + " " + g.pick("<", "==") + " " + g.expr("float64", d) + ")"
		}
	case "string":
		if leaf {
			return g.pick("s", "u", `"ab"`, `""`, "k2")
		}
		switch g.r.IntN(4) {
		case 0:
			return "strings." + g.pick("ToUpper", "ToLower", "TrimSpace") + "(" + g.expr("string", d) + ")"
		case 1:
			return "strings." + g.pick("TrimPrefix", "TrimSuffix") + "(" + g.expr("string", d) + ", " + g.expr("string", d) + ")"
		case 2:
			return "(" + g.expr("string", d) + " + " + g.br() + g.expr("string", d) + ")"
		default:
			return "string(bytes.TrimSpace([]byte(" + g.expr("string", d) + ")))"
		}
	default: // float64
		if leaf {
			return g.pick("x", "y", "1.5", "2.0")
		}
		switch g.r.IntN(5) {
		case 0:
			return "(" + g.expr("float64", d) + " " + g.pick("+", "-", "*") + " " + g.br() + g.expr("float64", d) + ")"
		case 4:
			return "(" + g.expr("float64", d) + " / " + g.pick("x", "y") + ")"
		case 1:
			return "math." + g.pick("Max", "Min") + "(" + g.expr("float64", d) + ", " + g.expr("float64", d) + ")"
		case 2:
			return "math." + g.pick("Floor", "Ceil") + "(" + g.expr("float64", d) + ")"
		default:
			return "-(" + g.expr("float64", d) + ")"
		}
	}
}

type genFunc struct {
	name, typ string
	body      []string // the lines between the braces
	line      int      // the line of the first of them
}

// program writes n functions F0..Fn-1: "return <expr>", an if whose
// condition decides between two returns, or (for int and bool results) a
// loop with assignments, a call, an if with an init statement, an else, a
// switch, continue and break.
func (g *progGen) program(n int) (string, []genFunc) {
	var b strings.Builder
	b.WriteString("package p\n\nimport (\n\t\"bytes\"\n\t\"math\"\n\t\"strings\"\n)\n\nvar _, _, _ = bytes.Equal, math.Abs, strings.Count\n\nconst (\n\tk1 = 2\n\tk2 = \"b\"\n\tk3 = true\n)\n")
	var fs []genFunc
	for i := range n {
		f := genFunc{name: fmt.Sprintf("F%d", i), typ: resultTypes[g.r.IntN(len(resultTypes))]}
		switch k := g.r.IntN(3); {
		case k == 0 && (f.typ == "int" || f.typ == "bool"):
			f.body = g.loop(f.typ)
		case k <= 1:
			f.body = []string{"\tif " + g.expr("bool", 2) + " {", "\t\treturn " + g.expr(f.typ, 2), "\t}", "\treturn " + g.expr(f.typ, 2)}
		default:
			f.body = []string{"\treturn " + g.expr(f.typ, 3)}
		}
		fmt.Fprintf(&b, "\nfunc %s(%s) %s {\n", f.name, params, f.typ)
		f.line = strings.Count(b.String(), "\n") + 1
		b.WriteString(strings.Join(f.body, "\n") + "\n}\n")
		fs = append(fs, f)
	}
	return b.String(), fs
}

// loop writes a function body of statements that returns typ.
func (g *progGen) loop(typ string) []string {
	ret := "\treturn n"
	if typ == "bool" {
		ret = "\treturn n > " + g.expr("int", 0)
	}
	return []string{
		"\tn := 0",
		"\tinc := func(d int) { n += d }",
		"\tfor i, v := range []int{a, b, c} {",
		"\t\tn += " + g.expr("int", 2),
		"\t\tn " + g.pick("%=", "&=", "|=", "^=", "&^=", "<<=", ">>=", "*=") + " (" + g.expr("int", 1) + ")&7 + 1",
		"\t\tinc(" + g.expr("int", 2) + ")",
		"\t\tif m := " + g.expr("int", 2) + "; m > " + g.expr("int", 0) + " {",
		"\t\t\tn -= m",
		"\t\t}",
		"\t\tif " + g.expr("bool", 2) + " {",
		"\t\t\tn = n + v*" + g.expr("int", 0),
		"\t\t} else {",
		"\t\t\tn = n - i",
		"\t\t}",
		"\t\tswitch (" + g.expr("int", 2) + ") % 3 {",
		"\t\tcase 0:",
		"\t\t\tn++",
		"\t\tcase 1:",
		"\t\t\tn = n * 2",
		"\t\tdefault:",
		"\t\t\tn = n + " + g.expr("int", 1),
		"\t\t}",
		"\t\tif " + g.expr("bool", 1) + " {",
		"\t\t\tcontinue",
		"\t\t}",
		"\t\tif n > " + g.expr("int", 0) + " {",
		"\t\t\tbreak",
		"\t\t}",
		"\t}",
		ret,
	}
}

// TestInstrumentRandomPrograms: whatever the expressions and line breaks,
// the instrumented file compiles, keeps its lines, and its mutants have
// distinct keys.
func TestInstrumentRandomPrograms(t *testing.T) {
	f := func(seed uint64) bool {
		g := &progGen{r: rand.New(rand.NewPCG(seed, 0)), multi: true}
		src, _ := g.program(4)
		res := instrumentSrc(t, src, nil) // fails the test if it does not type-check or loses lines
		keys := map[string]bool{}
		for _, m := range res.Mutants {
			if keys[m.Key] {
				t.Logf("seed %d: duplicate key %s (%s %s)\n%s", seed, m.Key, m.Mutator, m.Replacement, src)
				return false
			}
			keys[m.Key] = true
		}
		return !t.Failed()
	}
	if err := quick.Check(f, quickConfig(t, quick.Config{MaxCount: 200})); err != nil {
		t.Error(err)
	}
}

// TestSwitchingRuns builds random programs with their instrumentation and
// runs them (spec/GomutatorSpec/Switching.lean and Weak.lean):
//
//   - with no mutant active, the instrumented code computes what the source
//     computes (instr_none);
//   - with mutant k active, it computes what the source with only mutant k
//     applied computes (instr_some);
//   - a mutant the dry run does not reach, or a weak one it does not infect,
//     computes what the source computes (exec_of_not_infects).
func TestSwitchingRuns(t *testing.T) {
	if testing.Short() {
		t.Skip("builds programs")
	}
	f := func(seed uint64) bool {
		return checkSwitching(t, seed)
	}
	// 10 programs by default, -quickchecks=n for n/10.
	if err := quick.Check(f, quickConfig(t, quick.Config{MaxCountScale: 0.1})); err != nil {
		t.Error(err)
	}
}

// inputs writes the inputs every function is called with. The floats are
// sometimes only zeros, where -0.0 == 0.0 hides a changed sign from !=.
func (g *progGen) inputs() string {
	floats := []string{"0", "math.Copysign(0, -1)", "1.5", "-2"}
	if g.r.IntN(3) == 0 {
		floats = floats[:2]
	}
	var b strings.Builder
	b.WriteString("var inputs = []struct {\n\ta, b, c int\n\ts, u    string\n\tp, q    bool\n\tx, y    float64\n}{\n")
	for range 3 {
		fmt.Fprintf(&b, "\t{%s, %s, %s, %s, %s, %s, %s, %s, %s},\n",
			g.pick("-2", "0", "1", "3"), g.pick("-2", "0", "1", "3"), g.pick("-2", "0", "1", "3"),
			g.pick(`""`, `"ab"`, `" a "`, `"ba"`), g.pick(`""`, `"ab"`, `" a "`, `"ba"`),
			g.pick("false", "true"), g.pick("false", "true"),
			floats[g.r.IntN(len(floats))], floats[g.r.IntN(len(floats))])
	}
	b.WriteString("}")
	return b.String()
}

func checkSwitching(t *testing.T, seed uint64) bool {
	t.Helper()
	g := &progGen{r: rand.New(rand.NewPCG(seed, 0))}
	src, fs := g.program(4)
	res := instrumentSrc(t, src, nil)
	if t.Failed() {
		return false
	}
	lines := strings.Split(src, "\n")

	// ref.go: the source as it is (Fi) and with only mutant k applied (Mk).
	var ref strings.Builder
	ref.WriteString(strings.Replace(src, "package p", "package ref", 1))
	mutantOf := map[int]int{} // local -> function index
	for _, m := range res.Mutants {
		if m.CompileError {
			t.Logf("seed %d: %s %s does not compile\n%s", seed, m.Mutator, m.Replacement, src)
			return false
		}
		if strings.Contains(m.Original, "...") || strings.Contains(m.Replacement, "...") {
			continue // shortened for display: cannot be applied to the source
		}
		fi := -1
		for i, f := range fs {
			if m.Func == f.name {
				fi = i
			}
		}
		mutantOf[m.Local] = fi
		body := "\t" + m.Replacement
		if m.Mutator != "FnValue" {
			raw := strings.Join(lines[m.Line-1:m.EndLine], "\n")
			raw = raw[m.Col-1 : len(raw)-len(lines[m.EndLine-1])+m.EndCol-1]
			if strings.Join(strings.Fields(raw), " ") != m.Original {
				t.Fatalf("seed %d: mutant %s at %d:%d is not %q but %q", seed, m.Key, m.Line, m.Col, m.Original, raw)
			}
			// What a removal leaves out stays as dead code, so that the
			// variables it uses stay used.
			repl := m.Replacement
			switch {
			case repl == "(removed)":
				repl = "if false { " + raw + " }"
			case m.Mutator == "BlockStatement" && strings.HasPrefix(raw, "{"):
				repl = "{ if false " + raw + " }"
			case m.Mutator == "BlockStatement": // a clause keeps its header
				h := strings.Index(raw, ":") + 1
				repl = raw[:h] + " if false {" + raw[h:] + " }"
			}
			from, to := m.Line-fs[fi].line, m.EndLine-fs[fi].line
			bl := append([]string(nil), fs[fi].body[:from]...)
			bl = append(bl, lines[m.Line-1][:m.Col-1]+repl+lines[m.EndLine-1][m.EndCol-1:])
			body = strings.Join(append(bl, fs[fi].body[to+1:]...), "\n")
		}
		fmt.Fprintf(&ref, "\nfunc M%d(%s) %s {\n%s\n}\n", m.Local, params, fs[fi].typ, body)
	}

	// main.go: "inst" prints the instrumented functions, "ref k" the
	// source with mutant k (-1: none), "dry" runs the dry run's recording.
	var mb strings.Builder
	mb.WriteString("package main\n\nimport (\n\t\"fmt\"\n\t\"math\"\n\t\"os\"\n\t\"strconv\"\n\n\t_ \"example.com/m/gomutatorhost\"\n\trt \"example.com/m/gomutatorrt\"\n\t\"example.com/m/p\"\n\t\"example.com/m/ref\"\n)\n\n")
	mb.WriteString(g.inputs() + "\n\nvar _ = math.Copysign\n\n")
	mb.WriteString("func show(f func() any) (out string) {\n\tdefer func() {\n\t\tif recover() != nil {\n\t\t\tout = \"panic\"\n\t\t}\n\t}()\n\tv := f()\n\treturn fmt.Sprintf(\"%T %v\", v, v)\n}\n\n")
	args := "in.a, in.b, in.c, in.s, in.u, in.p, in.q, in.x, in.y"
	mb.WriteString("func inst() {\n\tfor _, in := range inputs {\n")
	for _, f := range fs {
		fmt.Fprintf(&mb, "\t\tfmt.Println(show(func() any { return p.%s(%s) }))\n", f.name, args)
	}
	mb.WriteString("\t}\n}\n\nfunc source(k int) {\n\tfor _, in := range inputs {\n")
	for i, f := range fs {
		fmt.Fprintf(&mb, "\t\tswitch k {\n")
		for local, fi := range mutantOf {
			if fi == i {
				fmt.Fprintf(&mb, "\t\tcase %d:\n\t\t\tfmt.Println(show(func() any { return ref.M%d(%s) }))\n", local, local, args)
			}
		}
		fmt.Fprintf(&mb, "\t\tdefault:\n\t\t\tfmt.Println(show(func() any { return ref.%s(%s) }))\n\t\t}\n", f.name, args)
	}
	mb.WriteString("\t}\n}\n\ntype all struct{}\n\nfunc (all) Run() int { inst(); return 0 }\n\n")
	mb.WriteString("func main() {\n\tswitch os.Args[1] {\n\tcase \"inst\":\n\t\tinst()\n\tcase \"ref\":\n\t\tk, _ := strconv.Atoi(os.Args[2])\n\t\tsource(k)\n\tcase \"dry\":\n\t\tos.Exit(rt.Exiting(all{}.Run()))\n\t}\n}\n")

	dir := t.TempDir()
	all := map[string]string{
		"go.mod":            "module example.com/m\n\ngo 1.27\n",
		"p/p.go":            string(res.Out),
		"ref/ref.go":        ref.String(),
		"gomutatorrt/rt.go": rtsrc.Source(),
		"main.go":           mb.String(),
	}
	// The host writes the dry run's records.
	for name, text := range rtsrc.HostFiles(rtImport) {
		all["gomutatorhost/"+name] = text
	}
	for name, text := range withDecls(all) {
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
		t.Fatalf("seed %d: build: %v\n%s\n%s", seed, err, out, mb.String())
	}
	runProg := func(env []string, args ...string) string {
		cmd := exec.Command(bin, args...)
		cmd.Env = append(cleanEnv(), env...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("seed %d: %v %v: %v", seed, env, args, err)
		}
		return string(out)
	}

	orig := runProg(nil, "ref", "-1")
	if got := runProg(nil, "inst"); got != orig {
		t.Logf("seed %d: no mutant active: instrumented\n%s\nsource\n%s", seed, got, orig)
		return false
	}
	recs := filepath.Join(dir, "dry.txt")
	runProg([]string{"GOMUTATOR_MODE=dry", "GOMUTATOR_OUT=" + recs}, "dry")
	reached, infected := dryRecords(t, recs)
	for _, m := range res.Mutants {
		if _, ok := mutantOf[m.Local]; !ok {
			continue
		}
		active := []string{"GOMUTATOR_ACTIVE=p/p.go#" + strconv.Itoa(m.Local)}
		got := runProg(active, "inst")
		if want := runProg(nil, "ref", strconv.Itoa(m.Local)); got != want {
			t.Logf("seed %d: mutant %d (%s %s -> %s) computes\n%s\nthe source with it computes\n%s\n%s",
				seed, m.Local, m.Mutator, m.Original, m.Replacement, got, want, src)
			return false
		}
		if (!reached[m.Local] || m.Weak && !infected[m.Local]) && got != orig {
			t.Logf("seed %d: mutant %d (%s %s -> %s) not reached or not infected, but it changes the result\n%s",
				seed, m.Local, m.Mutator, m.Original, m.Replacement, src)
			return false
		}
	}
	return true
}

// cleanEnv is the environment without the runtime's variables, which are set
// when gomutator runs these tests.
func cleanEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GOMUTATOR_") {
			env = append(env, kv)
		}
	}
	return env
}

// dryRecords reads the locals of file 0 that the dry run reached and infected.
func dryRecords(t *testing.T, path string) (reached, infected map[int]bool) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	reached, infected = map[int]bool{}, map[int]bool{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 4 || f[1] != "0" {
			continue
		}
		l, _ := strconv.Atoi(f[2])
		n, _ := strconv.Atoi(f[3])
		switch f[0] {
		case "H":
			for i := l; i < l+n; i++ {
				reached[i] = true
			}
		case "I":
			infected[l] = true
		}
	}
	return reached, infected
}

// quickConfig makes quick.Check try the same inputs on every run: mutation
// testing and the reuse of its verdicts take a test's result to depend only
// on the code. PBT_SEED (an integer) picks other inputs.
func quickConfig(t *testing.T, c quick.Config) *quick.Config {
	t.Helper()
	seed, err := strconv.ParseInt(cmp.Or(os.Getenv("PBT_SEED"), "0"), 10, 64)
	if err != nil {
		t.Fatalf("PBT_SEED: %v", err)
	}
	c.Rand = mrand.New(mrand.NewSource(seed))
	return &c
}

// TestDeclHash: a file's declarations hash changes with its package clause,
// imports, types, constants and variables, and not with the bodies of its
// functions (TestDeclHashFunctions has what of a function counts) or its
// layout.
func TestDeclHash(t *testing.T) {
	const src = `package p

import "strings"

type T struct{ n int }

const k = 1

var v = strings.ToUpper("a")

func F() int { return k }
`
	base := instrumentSrc(t, src, nil).DeclHash
	if len(base) != 16 {
		t.Errorf("hash %q", base)
	}
	for _, c := range []struct {
		old, new string
		same     bool
	}{
		{"package p", "package q", false},
		{`import "strings"`, `import strings "strings"`, false},
		{"n int", "n int64", false},
		{"k = 1", "k = 2", false},
		{`ToUpper("a")`, `ToLower("a")`, false},
		{"return k", "return k + 1", true},
		{"type T struct{ n int }", "type T struct {\n\tn int // n\n}", true},
	} {
		got := instrumentSrc(t, strings.Replace(src, c.old, c.new, 1), nil).DeclHash
		if (got == base) != c.same {
			t.Errorf("%s -> %s: hash %s, before %s", c.old, c.new, got, base)
		}
	}
	// Compiler directives, which no token shows: a file with one that binds
	// to code (//go:embed binds the next var past comments and blank lines)
	// or moves positions (//line) counts by its bytes; //go:build and
	// //go:generate do neither, and leave the tokens to count.
	const dsrc = `package p

import _ "embed"

//go:embed one.txt
var A string

//go:embed two.txt
var B string

func F() int {
//line magic.go:77:1
	return 1
}
`
	dbase := instrumentSrc(t, dsrc, nil).DeclHash
	for change, same := range map[string]bool{
		strings.NewReplacer("one.txt", "two.txt", "two.txt", "one.txt").Replace(dsrc):                    false, // A and B swap files
		strings.Replace(dsrc, "magic.go:77:1", "magic.go:78:1", 1):                                       false,
		strings.Replace(dsrc, "//line magic.go:77:1\n\treturn 1", "\treturn 1\n//line magic.go:77:1", 1): false,
		strings.Replace(dsrc, `import _ "embed"`, "import _ \"embed\"\n\n// A comment.", 1):              false,
		strings.Replace(dsrc, "var A string", "var A string // A", 1):                                    false,
		// //go:embed moved past a comment: A gets nothing, B gets two.txt.
		strings.Replace(dsrc, "//go:embed one.txt\nvar A string\n\n//go:embed two.txt\nvar B string", "//go:embed one.txt\n// A\nvar A string\n\n// B\n//go:embed two.txt\nvar B string", 1): false,
		strings.Replace(dsrc, "//line magic.go:77:1\n\treturn 1", "//line magic.go:77:1\n\n\treturn 1", 1):                                                                                   false, // a line later
		strings.Replace(dsrc, "//line magic.go:77:1", " //line magic.go:77:1", 1):                                                                                                            false, // no directive
	} {
		if got := instrumentSrc(t, change, nil).DeclHash; (got == dbase) != same {
			t.Errorf("same hash %v, want %v, after:\n%s", got == dbase, same, change)
		}
	}
	// //go:build sets the language version the file is compiled with
	// (go1.21: a loop variable shared by the iterations); //go:generate is
	// for go generate alone.
	const bsrc = "//go:build !windows\n\n//go:generate stringer -type T\n\npackage p\n\ntype T int\n"
	bbase := instrumentSrc(t, bsrc, nil).DeclHash
	for change, same := range map[string]bool{
		strings.Replace(bsrc, "type T int", "// T.\ntype T int", 1):                      true,
		strings.Replace(bsrc, "type T int", "type T uint", 1):                            false,
		strings.Replace(bsrc, "//go:build !windows", "//go:build !windows && go1.21", 1): false,
		strings.Replace(bsrc, "-type T", "-type T,U", 1):                                 true,
	} {
		if got := instrumentSrc(t, change, nil).DeclHash; (got == bbase) != same {
			t.Errorf("build and generate: same hash %v, want %v, after:\n%s", got == bbase, same, change)
		}
	}
}
