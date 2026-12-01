package gitdiff

import (
	"cmp"
	"context"
	"fmt"
	mrand "math/rand"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/quick"
)

func TestParse(t *testing.T) {
	diff := `@@ -1 +1 @@
-before any file
+before any file
diff --git a.go a.go
--- a.go
+++ a.go
@@ -3 +3 @@ func F() {
-	return 1
\ No newline at end of file
+	return 2
@@ -10,2 +10,1 @@ func G() {
--- removed, as if a file name
-	b
+++ added, as if a file name
@@ -20,0 +19,3 @@
+x
+` + strings.Repeat("y", 100_000) + `
+z
diff --git b.go b.go
--- b.go
+++ b.go
@@ -2,3 +2,3 @@ joined over a line of context (diff.interHunkContext)
-a
+A
 b
-c
+C
@@ -11 +11 @@
-x
+X
diff --git old.go old.go
--- old.go
+++ /dev/null
@@ -1,3 +0,0 @@
-1
-2
-3
`
	c := Parse([]byte(diff))
	if len(c.Ranges) != 2 || len(c.Ranges["a.go"]) != 3 || fmt.Sprint(c.Ranges["b.go"]) != "[[2 4] [11 11]]" {
		t.Errorf("ranges %v", c.Ranges)
	}
	for _, tc := range []struct {
		start, end int
		want       bool
	}{{3, 3, true}, {4, 9, false}, {10, 10, true}, {11, 18, false}, {21, 30, true}, {22, 30, false}} {
		if got := c.Touches("a.go", tc.start, tc.end); got != tc.want {
			t.Errorf("Touches(%d, %d) = %v", tc.start, tc.end, got)
		}
	}
	if len(c.Ranges["old.go"]) != 0 || len(c.Ranges["/dev/null"]) != 0 {
		t.Errorf("deleted file has ranges: %v", c.Ranges)
	}
	// A line longer than a bufio.Scanner takes (16 MiB) does not end the
	// diff before the files after it.
	long := "--- a.txt\n+++ a.txt\n@@ -1 +1 @@\n-a\n+" + strings.Repeat("y", 17<<20) + "\n--- z.go\n+++ z.go\n@@ -4 +4 @@\n-x\n+X\n"
	if c := Parse([]byte(long)); fmt.Sprint(c.Ranges) != "map[a.txt:[[1 1]] z.go:[[4 4]]]" {
		t.Errorf("after a long line: %v", c.Ranges)
	}
}

// TestTouchesWhole: every line of an untracked file is changed.
func TestTouchesWhole(t *testing.T) {
	c := &Changes{Whole: map[string]bool{"new.go": true}}
	if !c.Touches("new.go", 5, 6) || c.Touches("old.go", 5, 6) {
		t.Error("untracked file")
	}
}

// TestTouchesIsLineOverlap: lines start..end are touched exactly when one of
// them is a changed line (spec/GomutatorSpec/Diff.lean: touches_iff). A hunk
// that only removes lines changes the lines around the gap.
func TestTouchesIsLineOverlap(t *testing.T) {
	f := func(seed uint64) bool {
		r := rand.New(rand.NewPCG(seed, 0))
		var b strings.Builder
		b.WriteString("diff --git f.go f.go\n--- f.go\n+++ f.go\n")
		changed := map[int]bool{}
		next := 1
		for range r.IntN(4) {
			start := next + r.IntN(5)
			count := r.IntN(3)
			fmt.Fprintf(&b, "@@ -%d,1 +%d,%d @@\n-old\n", start, start, count)
			for i := range count {
				b.WriteString("+new\n")
				changed[start+i] = true
			}
			if count == 0 {
				changed[start], changed[start+1] = true, true
			}
			next = start + count + 2
		}
		c := Parse([]byte(b.String()))
		for start := 1; start <= 25; start++ {
			for end := start; end <= 25; end++ {
				want := false
				for l := start; l <= end; l++ {
					want = want || changed[l]
				}
				if got := c.Touches("f.go", start, end); got != want {
					t.Logf("seed %d: Touches(%d, %d) = %v, want %v\n%s", seed, start, end, got, want, b.String())
					return false
				}
			}
		}
		return true
	}
	if err := quick.Check(f, quickConfig(t, quick.Config{})); err != nil {
		t.Error(err)
	}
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

// TestDiff: the lines changed in the working tree against a ref, untracked
// files whole, names with spaces and other than ASCII, and the error of a ref git does not know. It runs git.
func TestDiff(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.email=t@example.com", "-c", "user.name=t"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	git("config", "diff.interHunkContext", "3") // ignored: hunks are not joined
	// Ignored too: a textconv filter, whose lines are not the file's.
	git("config", "diff.skipfirst.textconv", "tail -n +2")
	git("config", "diff.bin.binary", "true") // ignored too: lines all the same
	// A clean filter that drops the first line: git compares other lines.
	git("config", "filter.dropfirst.clean", "tail -n +2")
	git("config", "filter.dropfirst.smudge", "cat")
	// A driver named as an attribute's state, and an attribute with no
	// driver configured, which changes nothing.
	git("config", "filter.unset.clean", "tail -n +2")
	write(".gitattributes", "t.go diff=skipfirst\nb.go diff=bin\nf.go filter=dropfirst\nu.go filter=unset\nn.go filter=none\n")
	write("p/u.go", "0\n1\n2\n")
	write("p/n.go", "0\n1\n2\n")
	write("p/old_windows.go", "x\n")
	write("p/data.bin", "1\n")
	write("p/b.go", "1\n2\n")
	write("p/f.go", "0\n1\n2\n3\n")
	write("p/t.go", "1\n2\n3\n4\n")
	write("p/a.go", "1\n2\n3\n4\n")
	write("p/a b.go", "1\n")
	write("p/日本.go", "1\n")
	write(".gitignore", "ignored.go\n")
	git("add", "-A")
	git("commit", "-qm", "init")
	write("p/t.go", "1\n2\n3\nfour\n")
	write("p/u.go", "0\n1\ntwo\n")
	write("p/n.go", "0\n1\ntwo\n")
	write("p/data.bin", "one\n")                     // no Go file: no range
	git("mv", "p/old_windows.go", "p/old_darwin.go") // a rename with no hunk: the build changes
	write("p/b.go", "1\ntwo\n")
	write("p/f.go", "0\n1\n2\nthree\n")
	write("p/a.go", "1\ntwo\n3\n4\nfive\n")
	write("p/a b.go", "one\n")
	write("p/日本.go", "one\n")
	write("p/new.go", "x\n")
	write("p/新 規.go", "x\n")
	write("ignored.go", "x\n")
	c, err := Diff(context.Background(), filepath.Join(dir, "p"), "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(c.Ranges) != "map[a b.go:[[1 1]] a.go:[[2 2] [5 5]] b.go:[[2 2]] f.go:[[3 3]] n.go:[[3 3]] t.go:[[4 4]] u.go:[[2 2]] 日本.go:[[1 1]]]" || fmt.Sprint(c.Whole) != "map[f.go:true new.go:true old_darwin.go:true u.go:true 新 規.go:true]" {
		t.Errorf("ranges %v, whole %v", c.Ranges, c.Whole)
	}
	if _, err := Diff(context.Background(), dir, "nope"); err == nil || !strings.Contains(err.Error(), "git diff nope") || !strings.Contains(err.Error(), "fatal:") {
		t.Errorf("unknown ref: %v", err)
	}
}
