package engine

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestCacheAgreesWithNoCache: after a sequence of edits, a run on the cache
// gives every mutant the verdict a run without it gives, or fails as it
// does. Each edit changes what some mutant's tests see only through a
// channel the cache has to follow: a function only a mutant runs, a file the
// tests read (not in testdata, which the test hash holds), one only a
// mutant's run reads (and then panics), one a second m.Run() reads, one only
// a mutant's run reads in a second m.Run(), a file's permissions, the kind of
// a directory's entry, which variable embeds which file, an example's
// expected output, the code of a package left uninstrumented, a test added;
// one breaks a test (both runs stop), and is undone at once. Some set the modification time back;
// some steps run on the diff only (--since HEAD, each step committed), and
// the later steps see what they left in the cache. PBT_SEED picks another
// sequence.
func TestCacheAgreesWithNoCache(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/one.txt":  "one",
		"calc/two.txt":  "two",
		"calc/mode.txt": "a\n",
		"calc/p.txt":    "a",
		"calc/perm.txt": "",
		// In a file of its own, without the directives calc.go has (which
		// hash it whole): an edit of it is seen only through what the
		// mutant's runs entered.
		"calc/hidden.go": "package calc\n\nfunc hidden() int { return 2 }\n",
		"calc/d/item":    "",
		".gitignore":     ".gomutator/\n",
		// A package left as it is (a file name with a line break): its
		// tests run its code, which no probe hashes.
		"top/in\nput.go":  "package top\n\nfunc Input() int { return 0 }\n",
		"top/top_test.go": "package top\n\nimport (\n\t\"testing\"\n\n\t\"example.com/m/calc\"\n)\n\nfunc TestTop(t *testing.T) {\n\tif x := Input(); calc.Pos(x) != (x > 0) {\n\t\tt.Fatal(x)\n\t}\n}\n",
		// Test fingerprints: H, M, L and D are x == 0 for one test each,
		// whose verdict an edit of the test files alone turns: TestH moved
		// to a file with another import named h (md5's Size is 16, sha1's
		// 20), the body of a benchmark TestM calls, the language version
		// of TestL's file (loop variables shared by the iterations before
		// go1.22), and the internal one of two tests named TestDup.
		"tf/tf.go":         "package tf\n\nfunc H(x int) bool { return x == 0 }\n\nfunc M(x int) bool { return x == 0 }\n\nfunc L(x int) bool { return x == 0 }\n\nfunc D(x int) bool { return x == 0 }\n",
		"tf/md5_test.go":   "package tf\n\nimport (\n\th \"crypto/md5\"\n\t\"testing\"\n)\n\nvar _ = h.Size\n\nvar _ = testing.Verbose\n" + testH,
		"tf/sha1_test.go":  "package tf\n\nimport (\n\th \"crypto/sha1\"\n\t\"testing\"\n)\n\nvar _ = h.Size\n\nvar _ = testing.Verbose\n",
		"tf/bench_test.go": "package tf\n\nimport \"testing\"\n\nvar mode int\n\nfunc BenchmarkHelper(b *testing.B) { mode = 1 }\n\nfunc TestM(t *testing.T) {\n\tBenchmarkHelper(nil)\n\tif M(1) && mode == 1 {\n\t\tt.Fatal(\"mode 1\")\n\t}\n}\n",
		"tf/loop_test.go":  "//go:build go1.21\n\npackage tf\n\nimport \"testing\"\n\nfunc TestL(t *testing.T) {\n\tvar fs []func() int\n\tfor i := 0; i < 2; i++ {\n\t\tfs = append(fs, func() int { return i })\n\t}\n\tif L(1) && fs[0]() == 0 {\n\t\tt.Fatal(\"an i of its own\")\n\t}\n}\n",
		"tf/dup_test.go":   "package tf\n\nimport \"testing\"\n\nfunc TestDup(t *testing.T) {\n\tif D(1) {\n\t\tt.Fatal(\"D(1)\")\n\t}\n}\n",
		"tf/dup_x_test.go": "package tf_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/m/tf\"\n)\n\nfunc TestDup(t *testing.T) { _ = tf.D(1) }\n",
		// What only a mutant's test log has, as inputs that come and go:
		// R, C and E are x == 0 for one test each, whose verdict turns with
		// a file read through a link and ".." (redir, a link to d/inner,
		// made below: d/mode, not there at first), a directory changed to,
		// and TEMP (on Unix, picking no temporary directory).
		"inputs/inputs.go":    "package inputs\n\nfunc R(x int) bool { return x == 0 }\n\nfunc C(x int) bool { return x == 0 }\n\nfunc E(x int) bool { return x == 0 }\n",
		"inputs/mode":         "a",
		"inputs/d/inner/keep": "",
		"inputs/inputs_test.go": `package inputs

import (
	"os"
	"testing"
)

func TestR(t *testing.T) {
	if R(1) {
		if b, err := os.ReadFile("redir/../mode"); err != nil || string(b) == "a" {
			t.Fatal("d/mode")
		}
	}
}

func TestC(t *testing.T) {
	if C(1) {
		wd, _ := os.Getwd()
		if os.Chdir("gate") == nil {
			t.Cleanup(func() { _ = os.Chdir(wd) })
			t.Fatal("gate")
		}
	}
}

func TestE(t *testing.T) {
	if E(1) && os.Getenv("TEMP") == "a" {
		t.Fatal("TEMP a")
	}
}
`,
		// TestMain garbles the test log's reads of g.txt, which only Q's
		// x != 0 makes: its log is not whole, its verdict never reused.
		"garble/garble.go": "package garble\n\nfunc Q(x int) bool { return x == 0 }\n",
		"garble/g.txt":     "a",
		"garble/garble_test.go": `package garble

import (
	"bytes"
	"flag"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	code := m.Run()
	if f := flag.Lookup("test.testlogfile"); f != nil && f.Value.String() != "" {
		if b, err := os.ReadFile(f.Value.String()); err == nil {
			_ = os.WriteFile(f.Value.String(), bytes.ReplaceAll(b, []byte("open g.txt\n"), []byte("xpen g.txt\n")), 0o644)
		}
	}
	os.Exit(code)
}

func TestQ(t *testing.T) {
	if Q(1) {
		if b, _ := os.ReadFile("g.txt"); string(b) == "a" {
			t.Fatal("g.txt a")
		}
	}
}
`,
		// On the diff, an edit of a line with several mutants (S's return)
		// puts them all in scope, and none of U's.
		"tf/since.go": "package tf\n\nfunc S(x, y int) bool {\n\treturn x > 0 && y < 3\n}\n\nfunc U(x int) int {\n\treturn x + 1\n}\n",
		// TestMain calls m.Run() twice: the test log holds the first call's
		// reads, and the second reads twice.txt (and only.txt, under a
		// mutant).
		"twice/twice.go":  "package twice\n\nfunc Pos(x int) bool { return x > 0 }\n\nfunc Zero(x int) bool { return x == 0 }\n",
		"twice/twice.txt": "a",
		"twice/only.txt":  "a",
		"twice/twice_test.go": `package twice

import (
	"os"
	"testing"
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
		if !Pos(1) {
			t.Fatal("Pos(1)")
		}
	} else if Pos(0) {
		t.Fatal("Pos(0)")
	}
}

// TestOnly reads only.txt only under a mutant of Zero (x != 0), and only in
// the second m.Run(), whose reads the test log does not hold.
func TestOnly(t *testing.T) {
	if pass == 2 && Zero(1) {
		if b, _ := os.ReadFile("only.txt"); string(b) == "a" {
			t.Fatal("only.txt is a")
		}
	}
}
`,
		// TestMain reads post.txt AFTER m.Run() returns while leaving the
		// exit code unchanged when post.txt is "ok"; editing post.txt to
		// "strict" turns Post(1)'s x != 0 from Survived to Killed.
		"post/post.go":  "package post\n\nfunc Post(x int) bool { return x == 0 }\n",
		"post/post.txt": "ok",
		"post/post_test.go": `package post

import (
	"os"
	"testing"
)

var sawPost bool

func TestMain(m *testing.M) {
	code := m.Run()
	if sawPost {
		if b, _ := os.ReadFile("post.txt"); string(b) == "strict" {
			os.Exit(1)
		}
	}
	os.Exit(code)
}

func TestPost(t *testing.T) {
	if Post(1) {
		sawPost = true
	}
}
`,
		// Normal .go file uses //go:linkname to invoke BenchmarkLink in
		// link_test.go; editing the benchmark body turns Link(1) from Killed
		// to Survived.
		"link/link.go": `package link

import (
	"testing"
	_ "unsafe"
)

//go:linkname callBench example.com/m/link.BenchmarkLink
func callBench(*testing.B)

func Link(x int) bool { return x == 0 }

func RunBench() { callBench(nil) }
`,
		"link/link_test.go": `package link

import "testing"

var linkMode = 1

func BenchmarkLink(b *testing.B) { linkMode = 1 }

func TestLink(t *testing.T) {
	RunBench()
	if Link(1) && linkMode == 1 {
		t.Fatal("linkMode 1")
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

// PosPerm, PosMode and PosDir are Pos for one test each: a test that sees
// another state checks another input, and a mutant's verdict changes.
func PosPerm(x int) bool { return x > 0 }

func PosMode(x int) bool { return x > 0 }

func PosDir(x int) bool { return x > 0 }

// F runs hidden only under a mutant (x == 0 -> x != 0).
func F(x int) int {
	if x == 0 {
		return hidden()
	}
	return 1
}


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
// panics on "a": the test fails, its run goes on.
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
		if !PosPerm(1) {
			t.Fatal("PosPerm(1)")
		}
	} else if PosPerm(0) {
		t.Fatal("PosPerm(0)")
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

// TestDir looks at the kind of a directory's entry, which os.ReadDir gives.
func TestDir(t *testing.T) {
	ents, err := os.ReadDir("d")
	if err != nil || len(ents) != 1 {
		t.Fatal(ents, err)
	}
	if ents[0].IsDir() {
		if PosDir(0) {
			t.Fatal("PosDir(0)")
		}
	} else if !PosDir(1) {
		t.Fatal("PosDir(1)")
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
		if !PosMode(1) {
			t.Fatal("PosMode(1)")
		}
	} else if PosMode(0) {
		t.Fatal("PosMode(0)")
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
	// The modes the toggle goes between, whatever the umask made.
	if err := os.Chmod(filepath.Join(dir, "calc", "perm.txt"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("d", "inner"), filepath.Join(dir, "inputs", "redir")); err != nil {
		t.Fatal(err)
	}
	// There at first: the first toggle takes it away, from C's x != 0
	// Killed to Survived.
	if err := os.Mkdir(filepath.Join(dir, "inputs", "gate"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEMP", "a")
	type toggle struct {
		file, a, b string
		modes      [2]os.FileMode // a chmod between them instead
		kind       bool           // a file swapped for a directory of the name instead
		present    string         // instead: file is missing at a, at b a directory ("dir") or a file holding b ("file")
		env        string         // instead: the variable is a, then b
		breaks     bool           // b fails a test without mutants
		other      string         // a moved from file to the end of other instead (b: there)
		// fn's x != 0 is Killed or Survived where a is, and where b is
		// (without the cache).
		fn   string
		want [2]string
		// line: always on the diff, and what is in scope is the mutants of
		// file on that line (the edit's), at least two.
		line int
	}
	edits := []toggle{
		{file: "tf/md5_test.go", other: "tf/sha1_test.go", a: testH, fn: "H", want: [2]string{Killed, Survived}},
		{file: "tf/bench_test.go", a: "{ mode = 1 }", b: "{ mode = 2 }", fn: "M", want: [2]string{Killed, Survived}},
		{file: "tf/loop_test.go", a: "//go:build go1.21", b: "//go:build go1.22", fn: "L", want: [2]string{Survived, Killed}},
		{file: "tf/dup_test.go", a: "if D(1) {\n\t\tt.Fatal(\"D(1)\")\n\t}", b: "_ = D(1)", fn: "D", want: [2]string{Killed, Survived}},
		{file: "tf/since.go", a: "y < 3", b: "y < 4", line: 4},
		{file: "inputs/d/mode", present: "file", b: "b", fn: "R", want: [2]string{Killed, Survived}},
		{file: "inputs/gate", present: "dir", fn: "C", want: [2]string{Survived, Killed}},
		{env: "TEMP", a: "a", b: "b", fn: "E", want: [2]string{Killed, Survived}},
		{file: "garble/g.txt", a: "a", b: "b", fn: "Q", want: [2]string{Killed, Survived}},
		{file: "post/post.txt", a: "ok", b: "strict", fn: "Post", want: [2]string{Survived, Killed}},
		{file: "link/link_test.go", a: "{ linkMode = 1 }", b: "{ linkMode = 2 }", fn: "Link", want: [2]string{Killed, Survived}},
		{file: "calc/perm.txt", modes: [2]os.FileMode{0o644, 0o444}},
		{file: "calc/d/item", kind: true},
		{file: "twice/only.txt", a: "a", b: "b"},
		{file: "calc/calc_test.go", a: "func helper(*testing.T) {}", b: "func helper(*testing.T) {}\n\nfunc TestLines(t *testing.T) {\n\tif Lines(false) != \"b\\na\" {\n\t\tt.Fatal(Lines(false))\n\t}\n}"},
		{file: "calc/calc_test.go", a: "if F(1) != 1 {", b: "if F(1) != 2 {", breaks: true},
		{file: "top/in\nput.go", a: "return 0", b: "return 1"},
		{file: "twice/twice.txt", a: "a", b: "b"},
		{file: "calc/hidden.go", a: "func hidden() int { return 2 }", b: "func hidden() int { return 1 }"},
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
	git(t, dir, "init", "-q")
	commit := func() {
		git(t, dir, "add", "-A")
		git(t, dir, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "step")
	}
	commit()
	run(t, dir, nil)
	for _, d := range []string{filepath.Dir(dir), tmp} {
		if err := os.WriteFile(filepath.Join(d, "other"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Nothing changed: nothing runs again except twice's mutants (Blind:
	// m.Run() twice), garble's (corrupted testlog), and panic's (Blind:
	// panic-terminated runs cannot rule out timers/finalizers after DyingMark).
	for _, m := range run(t, dir, nil).Mutants {
		if ran := m.Status == Killed || m.Status == Survived && m.Reason == ""; ran && !m.Reused && !strings.HasPrefix(m.File, "twice/") && !strings.HasPrefix(m.File, "garble/") && m.Func != "P" {
			t.Errorf("a run with nothing changed ran %s %s %q again", m.Func, m.Mutator, m.Replacement)
		}
	}
	// Every edit twice (there and back), in an order the seed picks.
	order := append(r.Perm(len(edits)), r.Perm(len(edits))...)
	t.Logf("PBT_SEED=%d: edits %v", seed, order)
	visited := map[int]bool{}
	for step, i := range order {
		e := edits[i]
		path := filepath.Join(dir, filepath.FromSlash(e.file))
		var st os.FileInfo // nil for a path that comes and goes, a variable
		if e.present == "" && e.env == "" {
			if st, err = os.Stat(path); err != nil {
				t.Fatal(err)
			}
		}
		content, _ := os.ReadFile(path) // a directory: e.kind
		from, to := e.a, e.b
		broken := false
		switch {
		case e.env != "":
			if os.Getenv(e.env) == e.b {
				from, to = to, from
			}
			t.Setenv(e.env, to)
		case e.present != "":
			from, to = "missing", e.present
			if _, err = os.Lstat(path); err == nil {
				from, to = to, from
				err = os.RemoveAll(path)
			} else if e.present == "dir" {
				err = os.Mkdir(path, 0o755)
			} else {
				err = os.WriteFile(path, []byte(e.b), 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		case e.modes[0] != 0:
			m := e.modes[0]
			if st.Mode().Perm() == m {
				m = e.modes[1]
			}
			if err := os.Chmod(path, m); err != nil {
				t.Fatal(err)
			}
			from, to = st.Mode().Perm().String(), m.String()
		case e.kind:
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			from, to = "file", "directory"
			if st.IsDir() {
				from, to = to, from
				err = os.WriteFile(path, nil, 0o644)
			} else {
				err = os.Mkdir(path, 0o755)
			}
			if err != nil {
				t.Fatal(err)
			}
		case e.other != "":
			src, dst := path, filepath.Join(dir, filepath.FromSlash(e.other))
			from, to = e.file, e.other
			if !strings.Contains(string(content), e.a) {
				src, dst, from, to = dst, src, to, from
			}
			edit(t, src, e.a, "")
			b, err := os.ReadFile(dst)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dst, append(b, e.a...), 0o644); err != nil {
				t.Fatal(err)
			}
		case strings.Contains(string(content), to): // to holds from (a test added): look for it first
			from, to = to, from
			fallthrough
		default:
			edit(t, path, from, to)
			broken = e.breaks && to == e.b
		}
		atB := to == e.b || e.other != "" && to == e.other || e.present != "" && to == e.present
		// The modification time set back, as a copy that keeps it does:
		// where there is no change time (Windows), an edit to the same size
		// then goes unseen (TestRestoredModTime).
		back := r.IntN(2) == 0 && hasChangeTime && !e.kind && st != nil
		if back {
			if err := os.Chtimes(path, time.Time{}, st.ModTime()); err != nil {
				t.Fatal(err)
			}
		}
		since := ""
		if r.IntN(3) == 0 || e.line > 0 || e.file == "calc/hidden.go" && !visited[i] {
			since = "HEAD" // this step's edit only; hidden's first, which puts mutants in scope, always
		}
		visited[i] = true
		at := func(format string, args ...any) {
			t.Helper()
			t.Errorf("step %d (%s -> %s in %s, time set back %v, since %q): "+format, append([]any{step, from, to, e.file, back, since}, args...)...)
		}
		cfg := Config{Dir: dir, CacheDir: filepath.Join(dir, ".gomutator"), Jobs: 4, Since: since}
		cr, cerr := Run(context.Background(), cfg)
		cfg.NoCache, cfg.CacheDir = true, t.TempDir()
		fr, ferr := Run(context.Background(), cfg)
		if broken {
			// Both stop, but on the diff alone: a change to tests only
			// puts no mutant in scope, and runs nothing. Then the test is
			// mended: the next step runs on what the failing runs left.
			if want := since == ""; errors.Is(cerr, ErrBaseline) != want || errors.Is(ferr, ErrBaseline) != want || !want && (cerr != nil || ferr != nil) {
				at("a test that fails: cached %v, without the cache %v", cerr, ferr)
			}
			edit(t, path, to, from)
			commit()
			continue
		}
		commit()
		if cerr != nil || ferr != nil {
			t.Fatalf("step %d: cached %v, without the cache %v", step, cerr, ferr)
		}
		cached, fresh := inScope(cr), inScope(fr)
		// On the diff, what is in scope is the edited file's mutants, some
		// where the edit is on a line of one (hidden's return).
		if since != "" {
			n := 0
			for _, m := range fr.Mutants {
				if m.InScope {
					n++
					if m.File != e.file {
						at("%s %s %s in scope, not in the file edited", m.File, m.Func, m.Replacement)
					}
				}
			}
			if e.file == "calc/hidden.go" && n == 0 {
				at("no mutant of hidden in scope")
			}
		}
		if e.line > 0 {
			// Not a file's lines all, nor some of the line's mutants: those
			// of the line (Touches: their sites hold it), both runs alike.
			want := map[string]bool{}
			for _, m := range fr.Mutants {
				if m.File == e.file && m.Line <= e.line && e.line <= m.EndLine {
					want[m.Key] = true
				}
			}
			if len(want) < 2 {
				at("%d mutants on line %d, want two or more", len(want), e.line)
			}
			for name, v := range map[string]map[string]string{"cached": cached, "without the cache": fresh} {
				got := map[string]bool{}
				for k := range v {
					got[k] = true
				}
				if !maps.Equal(want, got) {
					at("%s: in scope %v, want the mutants of line %d %v", name, slices.Sorted(maps.Keys(got)), e.line, slices.Sorted(maps.Keys(want)))
				}
			}
		}
		if e.fn != "" && since == "" {
			// Without the cache, it decides as go test does (on a diff of
			// the tests alone, nothing is in scope).
			want, found := e.want[0], false
			if atB {
				want = e.want[1]
			}
			for _, m := range fr.Mutants {
				if m.Func == e.fn && m.Mutator == "EqualityOperator" && m.Replacement == "x != 0" {
					found = true
					if m.Status != want {
						at("%s's x != 0: %s, want %s", e.fn, m.Status, want)
					}
				}
			}
			if !found {
				at("no x != 0 in %s", e.fn)
			}
		}
		if len(verdicts(cr)) != len(cr.Mutants) || len(verdicts(fr)) != len(fr.Mutants) {
			at("two mutants share an id")
		}
		for k, v := range fresh {
			if cached[k] != v {
				at("%s cached %s, without the cache %s", k, cached[k], v)
			}
		}
		if len(cached) != len(fresh) {
			at("%d mutants in scope cached, %d without the cache", len(cached), len(fresh))
		}
	}
}

// inScope returns the verdicts of the mutants in scope.
func inScope(r *Result) map[string]string {
	v := map[string]string{}
	for _, m := range r.Mutants {
		if m.InScope {
			v[m.Key] = m.Status + "/" + m.Reason
		}
	}
	return v
}

// testH is the test the oracle moves between tf's files: what h.Size is
// depends on the file's import of h.
const testH = "\nfunc TestH(t *testing.T) {\n\tif H(1) && h.Size == 16 {\n\t\tt.Fatal(\"md5\")\n\t}\n}\n"
