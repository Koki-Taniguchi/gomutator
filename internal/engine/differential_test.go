package engine

import (
	"cmp"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestCacheAgreesWithNoCache: after a sequence of edits that leave the
// tests passing, a run on the cache gives every mutant the verdict a run
// without it gives. Each edit changes what some mutant's tests see only
// through a channel the cache has to follow: a function only a mutant runs,
// a file the tests read (not in testdata, which the test hash holds), one
// only a mutant's run reads (and then panics), one a second m.Run() reads,
// a file's permissions, which variable embeds which file, an example's
// expected output, the code of a package left uninstrumented; some set the
// modification time back. PBT_SEED picks another sequence.
func TestCacheAgreesWithNoCache(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/one.txt":  "one",
		"calc/two.txt":  "two",
		"calc/mode.txt": "a\n",
		"calc/p.txt":    "a",
		"calc/perm.txt": "",
		// A package left as it is (a file name with a line break): its
		// tests run its code, which no probe hashes.
		"top/in\nput.go":  "package top\n\nfunc Input() int { return 0 }\n",
		"top/top_test.go": "package top\n\nimport (\n\t\"testing\"\n\n\t\"example.com/m/calc\"\n)\n\nfunc TestTop(t *testing.T) {\n\tif x := Input(); calc.Pos(x) != (x > 0) {\n\t\tt.Fatal(x)\n\t}\n}\n",
		// TestMain calls m.Run() twice: the test log holds the first call's
		// reads, and the second reads twice.txt.
		"twice/twice.go":  "package twice\n",
		"twice/twice.txt": "a",
		"twice/twice_test.go": `package twice

import (
	"os"
	"testing"

	"example.com/m/calc"
)

var pass int

func TestMain(m *testing.M) {
	pass = 1
	m.Run()
	pass = 2
	os.Exit(m.Run())
}

func TestTwice(t *testing.T) {
	if pass != 2 {
		return
	}
	if b, _ := os.ReadFile("twice.txt"); string(b) == "a" {
		if !calc.Pos(1) {
			t.Fatal("Pos(1)")
		}
	} else if calc.Pos(0) {
		t.Fatal("Pos(0)")
	}
}
`,
		"calc/calc.go": `package calc

import (
	_ "embed"
	"os"
	"strings"
)

//go:embed one.txt
var A string

//go:embed two.txt
var B string

func Pos(x int) bool { return x > 0 }

// F runs hidden only under a mutant (x == 0 -> x != 0).
func F(x int) int {
	if x == 0 {
		return hidden()
	}
	return 1
}

func hidden() int { return 2 }

// G reads A only under a mutant.
func G(x int) int {
	if x == 0 {
		if A == "one" {
			return 1
		}
		return 2
	}
	return 1
}

func Mode() string {
	b, _ := os.ReadFile("mode.txt")
	return strings.TrimSpace(string(b))
}

// P reads p.txt only under a mutant (x == 0 -> x != 0), and then
// panics on "a": the run ends before its test log is written.
func P(x int) int {
	if x == 0 {
		if b, _ := os.ReadFile("p.txt"); string(b) == "a" {
			panic("p.txt is a")
		}
		return 1
	}
	return 1
}

func Lines(up bool) string {
	if up {
		return "a\nb"
	}
	return "b\na"
}
`,
		"calc/calc_test.go": `package calc

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func helper(*testing.T) {}

func TestF(t *testing.T) {
	helper(nil) // a nil *testing.T a helper does not use
	if F(1) != 1 {
		t.Fatal("F(1)")
	}
}

// TestPerm looks at a file's permissions, which a stat sees.
func TestPerm(t *testing.T) {
	st, err := os.Stat("perm.txt")
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm()&0o200 != 0 {
		if !Pos(1) {
			t.Fatal("Pos(1)")
		}
	} else if Pos(0) {
		t.Fatal("Pos(0)")
	}
}

// TestTemp uses temporary files, and resolves links up the module's
// directories and the temporary one's: none of that is an input.
func TestTemp(t *testing.T) {
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := filepath.EvalSymlinks(d); err != nil {
		t.Fatal(err)
	}
	if _, err := filepath.EvalSymlinks("."); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadDir(os.TempDir()); err != nil {
		t.Fatal(err)
	}
}

func TestP(t *testing.T) {
	if P(1) != 1 {
		t.Fatal("P(1)")
	}
}

func TestG(t *testing.T) {
	if G(1) != 1 {
		t.Fatal("G(1)")
	}
}

func TestMode(t *testing.T) {
	if Mode() == "a" {
		if !Pos(1) {
			t.Fatal("Pos(1)")
		}
	} else if Pos(0) {
		t.Fatal("Pos(0)")
	}
}

func ExampleLines() {
	fmt.Println(Lines(true))
	// Output:
	// a
	// b
}
`,
	})
	type toggle struct {
		file, a, b string
		modes      [2]os.FileMode // a chmod between them instead
	}
	edits := []toggle{
		{file: "calc/perm.txt", modes: [2]os.FileMode{0o644, 0o444}},
		{file: "top/in\nput.go", a: "return 0", b: "return 1"},
		{file: "twice/twice.txt", a: "a", b: "b"},
		{file: "calc/calc.go", a: "func hidden() int { return 2 }", b: "func hidden() int { return 1 }"},
		{file: "calc/mode.txt", a: "a\n", b: "b\n"},
		{file: "calc/p.txt", a: "a", b: "b"},
		{file: "calc/calc.go", a: "//go:embed one.txt\nvar A string\n\n//go:embed two.txt\nvar B string", b: "//go:embed two.txt\nvar A string\n\n//go:embed one.txt\nvar B string"},
		{file: "calc/calc_test.go", a: "// Output:", b: "// Unordered output:"},
	}
	seed, err := strconv.ParseInt(cmp.Or(os.Getenv("PBT_SEED"), "0"), 10, 64)
	if err != nil {
		t.Fatalf("PBT_SEED: %v", err)
	}
	r := rand.New(rand.NewPCG(uint64(seed), 0))
	// The module outside the temporary directory, as one usually is: what
	// the directories above it hold is no input (TestTemp resolves links
	// through them).
	tmp := filepath.Join(filepath.Dir(dir), "tmp")
	if err := os.Mkdir(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmp+string(filepath.Separator)) // as on macOS
	run(t, dir, nil)
	for _, d := range []string{filepath.Dir(dir), tmp} {
		if err := os.WriteFile(filepath.Join(d, "other"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Nothing changed: nothing runs again but P's mutants whose run panicked
	// (Blind: its test log was not written) and Pos's, which twice's tests
	// cover (Blind: m.Run() twice).
	for _, m := range run(t, dir, nil).Mutants {
		if ran := m.Status == Killed || m.Status == Survived && m.Reason == ""; ran && !m.Reused && m.Func != "P" && m.Func != "Pos" {
			t.Errorf("a run with nothing changed ran %s %s %q again", m.Func, m.Mutator, m.Replacement)
		}
	}
	// Every edit twice (there and back), in an order the seed picks.
	order := append(r.Perm(len(edits)), r.Perm(len(edits))...)
	t.Logf("PBT_SEED=%d: edits %v", seed, order)
	for step, i := range order {
		e := edits[i]
		path := filepath.Join(dir, filepath.FromSlash(e.file))
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		from, to := e.a, e.b
		switch {
		case e.modes[0] != 0:
			m := e.modes[0]
			if st.Mode().Perm() == m {
				m = e.modes[1]
			}
			if err := os.Chmod(path, m); err != nil {
				t.Fatal(err)
			}
			from, to = st.Mode().Perm().String(), m.String()
		case !strings.Contains(string(b), from):
			from, to = to, from
			fallthrough
		default:
			edit(t, path, from, to)
		}
		// The modification time set back, as a copy that keeps it does:
		// where there is no change time (Windows), an edit to the same size
		// then goes unseen (TestRestoredModTime).
		back := r.IntN(2) == 0 && hasChangeTime
		if back {
			if err := os.Chtimes(path, time.Time{}, st.ModTime()); err != nil {
				t.Fatal(err)
			}
		}
		cr := run(t, dir, nil)
		fr := run(t, dir, func(c *Config) { c.NoCache, c.CacheDir = true, t.TempDir() })
		cached, fresh := verdicts(cr), verdicts(fr)
		if len(cached) != len(cr.Mutants) || len(fresh) != len(fr.Mutants) {
			t.Errorf("step %d: two mutants share an id", step)
		}
		for k, v := range fresh {
			if cached[k] != v {
				t.Errorf("step %d (%s -> %s in %s, time set back %v): %s cached %s, without the cache %s", step, from, to, e.file, back, k, cached[k], v)
			}
		}
		if len(cached) != len(fresh) {
			t.Errorf("step %d: %d mutants cached, %d without the cache", step, len(cached), len(fresh))
		}
	}
}
