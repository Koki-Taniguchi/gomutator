package gitdiff

import (
	"bytes"
	"cmp"
	"context"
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
	"time"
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
		cmd := exec.Command("git", append([]string{"-c", "maintenance.auto=false", "-c", "user.email=t@example.com", "-c", "user.name=t"}, args...)...)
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

// newRepo makes a git repository in a temporary directory, with a function
// that runs git in it and one that writes a file.
func newRepo(t *testing.T) (dir string, git func(args ...string), write func(name, s string)) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	dir = t.TempDir()
	git = func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "maintenance.auto=false", "-c", "user.email=t@example.com", "-c", "user.name=t"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write = func(name, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	return dir, git, write
}

// TestDiffEnvironment: the variables of git's environment that change what
// a pathspec matches (literally, without globs, with globs whose * stops at
// a slash, in any case) or the lines of context (GIT_DIFF_OPTS, over -U0)
// change nothing.
func TestDiffEnvironment(t *testing.T) {
	dir, git, write := newRepo(t)
	write("top.go", "1\n")
	write("sub/x.go", "1\n2\n3\n4\n5\n6\n")
	write("sub/Z.GO", "1\n") // no Go file: go build takes .go only
	git("add", "-A")
	git("commit", "-qm", "init")
	write("top.go", "one\n")
	write("sub/x.go", "1\n2\n3\nfour\n5\n6\n")
	write("sub/Z.GO", "one\n")
	for _, kv := range []string{"", "GIT_LITERAL_PATHSPECS=1", "GIT_NOGLOB_PATHSPECS=1", "GIT_GLOB_PATHSPECS=1", "GIT_ICASE_PATHSPECS=1", "GIT_DIFF_OPTS=-u3"} {
		name, value, set := strings.Cut(kv, "=")
		if set {
			t.Setenv(name, value)
		}
		c, err := Diff(context.Background(), dir, "HEAD")
		if err != nil {
			t.Fatalf("%s: %v", kv, err)
		}
		if fmt.Sprint(c.Ranges) != "map[sub/x.go:[[4 4]] top.go:[[1 1]]]" || len(c.Whole) != 0 {
			t.Errorf("%s: ranges %v, whole %v", kv, c.Ranges, c.Whole)
		}
		if set {
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// TestDiffFilterConfig: filter drivers whose configuration git prints on
// more than a line (a value with a line break), or whose name holds a space,
// are read by name; a driver named as a state of an attribute (set, unset,
// unspecified) counts for a file whose filter is that name, not for one
// where the attribute is in that state.
func TestDiffFilterConfig(t *testing.T) {
	dir, git, write := newRepo(t)
	git("config", "filter.format.clean", "cat\n# the end of the filter")
	git("config", "filter.some multi.clean", "cat")
	for _, d := range []string{"set", "unset", "unspecified"} {
		git("config", "filter."+d+".clean", "cat")
	}
	write(".gitattributes", "s.go filter\nu.go -filter\nv.go filter=unspecified\nw.go filter=set\nf.go filter=format\n")
	files := []string{"n.go", "s.go", "u.go", "v.go", "w.go", "f.go"}
	for _, f := range files {
		write(f, "1\n2\n")
	}
	git("add", "-A")
	git("commit", "-qm", "init")
	for _, f := range files {
		write(f, "1\ntwo\n")
	}
	c, err := Diff(context.Background(), dir, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(c.Whole) != "map[f.go:true v.go:true w.go:true]" || len(c.Ranges) != len(files) {
		t.Errorf("ranges %v, whole %v", c.Ranges, c.Whole)
	}
}

// TestDiffSymlinks: a Go file that is a link counts as changed all over
// when the link changes (what it points to), when the file it links to
// changes, through a chain of links too, and always when that file is
// outside the repository (git does not see it change).
func TestDiffSymlinks(t *testing.T) {
	dir, git, write := newRepo(t)
	outside := filepath.Join(t.TempDir(), "outside.inc")
	if err := os.WriteFile(outside, []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	write("p/v1.inc", "1\n2\n")
	write("p/v2.inc", "1\ntwo\n")
	write("shared/w.inc", "1\n2\n")
	write("p/real.inc", "1\n2\n")
	write("p/same.inc", "1\n2\n")
	for link, to := range map[string]string{
		"p/x.go": "v1.inc", "p/y.go": "../shared/w.inc", "p/hop.inc": "real.inc", "p/c.go": "hop.inc",
		"p/o.go": outside, "p/s.go": "same.inc",
	} {
		if err := os.Symlink(to, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	git("add", "-A")
	git("commit", "-qm", "init")
	var reads []linkRead
	for _, l := range []string{"x.go", "y.go", "c.go", "o.go", "s.go"} {
		reads = append(reads, readsThrough(t, filepath.Join(dir, "p"), l))
	}
	if err := os.Remove(filepath.Join(dir, "p/x.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("v2.inc", filepath.Join(dir, "p/x.go")); err != nil {
		t.Fatal(err)
	}
	write("shared/w.inc", "1\ntwo\n")
	write("p/real.inc", "1\ntwo\n")
	c, err := Diff(context.Background(), filepath.Join(dir, "p"), "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range reads {
		r.mustSee(t, c)
	}
	if fmt.Sprint(c.Whole) != "map[c.go:true o.go:true x.go:true y.go:true]" {
		t.Errorf("ranges %v, whole %v", c.Ranges, c.Whole)
	}
}

// symlink makes a link at name (in dir) to to, in place of what is there.
func symlink(t *testing.T, dir, name, to string) {
	t.Helper()
	if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Symlink(to, filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
}

// TestDiffLinksOnTheWay: a Go file that is a link counts as changed all over
// when a link on the way to its file changed (a directory link pointed
// elsewhere), and when the file it ends at changed, as the system resolves
// it: a ".." after a link goes up from where the link leads (redir/.. is
// dir, not the directory redir is in).
func TestDiffLinksOnTheWay(t *testing.T) {
	dir, git, write := newRepo(t)
	write(".a/body.inc", "1\n2\n")
	write(".b/body.inc", "1\ntwo\n")
	write("body.inc", "1\n2\n")
	write("dir/body.inc", "1\n2\n")
	write("dir/inner/keep", "")
	symlink(t, dir, "current", ".a")
	symlink(t, dir, "x.go", "current/body.inc")
	symlink(t, dir, "redir", "dir/inner")
	symlink(t, dir, "y.go", "redir/../body.inc")
	var reads []linkRead // as at the last commit
	commit := func() {
		git("add", "-A")
		git("commit", "-qm", "c")
		reads = []linkRead{readsThrough(t, dir, "x.go"), readsThrough(t, dir, "y.go")}
	}
	commit()
	diff := func() string {
		t.Helper()
		c, err := Diff(context.Background(), dir, "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range reads {
			r.mustSee(t, c)
		}
		return fmt.Sprint(c.Whole)
	}
	if got := diff(); got != "map[]" {
		t.Errorf("nothing changed: whole %s", got)
	}
	symlink(t, dir, "current", ".b")
	if got := diff(); got != "map[x.go:true]" {
		t.Errorf("the directory link on the way pointed elsewhere: whole %s", got)
	}
	commit()
	write("dir/body.inc", "1\ntwo\n") // what y.go reads; body.inc stays
	if got := diff(); got != "map[y.go:true]" {
		t.Errorf("the file past redir/.. changed: whole %s", got)
	}
}

// TestDiffLinkSpelling: on a file system that does not tell names apart by
// case, nor by how a letter with an accent is composed (macOS), a link that
// spells its file otherwise than git does (Body.inc for body.inc, an
// accented letter composed otherwise than on disk, either way: git keeps
// names composed; a directory SUB for sub) points to a file git tracks:
// nothing changed until the file does.
func TestDiffLinkSpelling(t *testing.T) {
	dir, git, write := newRepo(t)
	write("body.inc", "1\n")
	if _, err := os.Lstat(filepath.Join(dir, "BODY.INC")); err != nil {
		t.Skip("names differ by case on this file system")
	}
	composed, decomposed := "caf"+string(rune(0xe9))+".inc", "cafe"+string(rune(0x301))+".inc"
	composed2, decomposed2 := "na"+string(rune(0xef))+"ve.inc", "nai"+string(rune(0x308))+"ve.inc"
	write(composed, "1\n")
	if _, err := os.Lstat(filepath.Join(dir, decomposed)); err != nil {
		t.Skip("names differ by composition on this file system")
	}
	// The other way: decomposed on disk, which git keeps composed.
	write(decomposed2, "1\n")
	write("sub/d.inc", "1\n")
	symlink(t, dir, "x.go", "Body.inc")
	symlink(t, dir, "y.go", decomposed)
	symlink(t, dir, "w.go", composed2)
	symlink(t, dir, "z.go", "SUB/d.inc")
	git("add", "-A")
	git("commit", "-qm", "init")
	c, err := Diff(context.Background(), dir, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Whole) != 0 {
		t.Errorf("nothing changed: whole %v", c.Whole)
	}
	for _, e := range []struct{ file, link string }{{"body.inc", "x.go"}, {decomposed2, "w.go"}, {composed, "y.go"}} {
		read := readsThrough(t, dir, e.link)
		write(e.file, "one\n")
		c, err := Diff(context.Background(), dir, "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		read.mustSee(t, c)
		if fmt.Sprint(c.Whole) != "map["+e.link+":true]" {
			t.Errorf("%s changed: whole %v", e.file, c.Whole)
		}
		write(e.file, "1\n")
	}
}

// TestDiffLinkAsksOnlyItsPaths: with a linked Go file, git is asked about
// the paths the link goes through, not the whole repository: a file outside
// the module whose clean filter fails, and a branch named as a file, stop
// nothing.
func TestDiffLinkAsksOnlyItsPaths(t *testing.T) {
	dir, git, write := newRepo(t)
	write(".gitattributes", "outside/data.txt filter=bad\n")
	write("outside/data.txt", "1\n")
	write("mod/base", "1\n") // where git runs: base names a file there too
	write("mod/body.inc", "1\n")
	symlink(t, dir, "mod/x.go", "body.inc")
	git("add", "-A")
	git("commit", "-qm", "init")
	git("branch", "base")
	git("config", "filter.bad.clean", "false")
	git("config", "filter.bad.required", "true")
	write("outside/data.txt", "2\n")
	write("mod/y.go", "1\n")
	c, err := Diff(context.Background(), filepath.Join(dir, "mod"), "base")
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(c.Whole) != "map[y.go:true]" {
		t.Errorf("whole %v", c.Whole)
	}
	// What x.go is changed, git names it from the top, though diff.relative
	// would have git diff name it from mod.
	git("config", "diff.relative", "true")
	write("mod/body.inc", "2\n")
	if c, err := Diff(context.Background(), filepath.Join(dir, "mod"), "base"); err != nil || fmt.Sprint(c.Whole) != "map[x.go:true y.go:true]" {
		t.Errorf("body.inc changed, diff.relative: whole %v, %v", c.Whole, err)
	}
}

// TestDiffLinkSpellingHardLink: a link that spells its file otherwise than
// the directory does (ZBody.inc for zbody.inc, on a file system that does
// not tell names apart by case) leads to that file, not to another name of
// the same file in the directory (a.inc, a hard link to it): zbody.inc made
// a hard link of a.inc changed what x.go is, and git sees zbody.inc
// changed, not a.inc.
func TestDiffLinkSpellingHardLink(t *testing.T) {
	dir, git, write := newRepo(t)
	write("a.inc", "aa\n")
	write("zbody.inc", "1\n")
	if _, err := os.Lstat(filepath.Join(dir, "ZBODY.INC")); err != nil {
		t.Skip("names differ by case on this file system")
	}
	symlink(t, dir, "x.go", "ZBody.inc")
	git("add", "-A")
	git("commit", "-qm", "init")
	read := readsThrough(t, dir, "x.go")
	if err := os.Remove(filepath.Join(dir, "zbody.inc")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(dir, "a.inc"), filepath.Join(dir, "zbody.inc")); err != nil {
		t.Skip("no hard links here:", err)
	}
	c, err := Diff(context.Background(), dir, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	read.mustSee(t, c)
	if fmt.Sprint(c.Whole) != "map[x.go:true]" {
		t.Errorf("zbody.inc changed: whole %v", c.Whole)
	}
}

// TestDiffLinksGitRuns: git is asked about the linked Go files' paths
// together, not two commands for each: 96 links run as many git commands
// as one.
func TestDiffLinksGitRuns(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the counting git is a shell script")
	}
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("needs git")
	}
	runs := func(links int) int {
		t.Helper()
		dir, git, write := newRepo(t)
		write("body.inc", "1\n")
		for i := range links {
			write(fmt.Sprintf("d%d/other.inc", i), "1\n")
			symlink(t, dir, fmt.Sprintf("x%d.go", i), "body.inc")
			symlink(t, dir, fmt.Sprintf("d%d/y.go", i), "other.inc")
		}
		git("add", "-A")
		git("commit", "-qm", "init")
		bin, log := t.TempDir(), filepath.Join(t.TempDir(), "runs")
		script := "#!/bin/sh\necho run >> '" + log + "'\nexec '" + real + "' \"$@\"\n"
		if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+string(filepath.ListSeparator)+os.Getenv("PATH"))
		c, err := Diff(context.Background(), dir, "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		if len(c.Whole) != 0 {
			t.Errorf("%d links, nothing changed: whole %v", links, c.Whole)
		}
		b, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(b), "run\n")
	}
	one, many := runs(1), runs(48)
	t.Logf("git ran %d times for 2 links, %d for 96", one, many)
	if many != one {
		t.Errorf("git ran %d times for 96 links, %d for 2", many, one)
	}
}

// linkRead is what a Go file that is a link read when the repository was
// committed: the expectation, apart from how Diff finds it, that the file
// counts as changed if go now reads other bytes through it.
type linkRead struct {
	dir, name string
	was       []byte
}

func readsThrough(t *testing.T, dir, name string) linkRead {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return linkRead{dir, name, b}
}

// mustSee fails the test if the bytes go reads through the link changed and
// c does not count it as changed all over.
func (r linkRead) mustSee(t *testing.T, c *Changes) {
	t.Helper()
	now, err := os.ReadFile(filepath.Join(r.dir, r.name))
	if (err != nil || !bytes.Equal(now, r.was)) && !c.Whole[r.name] {
		t.Errorf("%s reads %q now (was %q), not counted as changed: whole %v", r.name, now, r.was, c.Whole)
	}
}

// TestCaseInsensitiveSymlinkLinear: resolving many case-mismatched symlinks
// in one directory caches directory entries and Lstat results instead of
// doing O(N^2) os.Lstat calls.
func TestCaseInsensitiveSymlinkLinear(t *testing.T) {
	dir, git, write := newRepo(t)
	const n = 250
	for i := range n {
		target := fmt.Sprintf("T%03d.inc", i)
		write(target, "package p\n")
		linkTarget := fmt.Sprintf("t%03d.inc", i)
		if i == 0 {
			if _, err := os.Lstat(filepath.Join(dir, linkTarget)); err != nil {
				t.Skip("names differ by case on this file system")
			}
		}
		symlink(t, dir, fmt.Sprintf("f%03d.go", i), linkTarget)
	}
	git("add", "-A")
	git("commit", "-qm", "init")
	start := time.Now()
	c, err := Diff(context.Background(), dir, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if dt := time.Since(start); dt > 5*time.Second {
		t.Errorf("Diff took %v for %d case-mismatched symlinks", dt, n)
	}
	if len(c.Whole) != 0 {
		t.Errorf("unexpected whole changes: %v", c.Whole)
	}
}

// TestNFDNormalizationSymlinkLinear: resolving many NFD/NFC-mismatched
// symlinks in one directory uses the per-directory file ID index (O(1) per
// lookup) instead of O(N^2) os.SameFile comparisons.
func TestNFDNormalizationSymlinkLinear(t *testing.T) {
	dir, git, write := newRepo(t)
	const n = 96
	for i := range n {
		nfc := fmt.Sprintf("caf\u00e9%03d.inc", i)
		nfd := fmt.Sprintf("cafe\u0301%03d.inc", i)
		write(nfc, "package p\n")
		if i == 0 {
			if _, err := os.Lstat(filepath.Join(dir, nfd)); err != nil {
				t.Skip("filesystem does not normalize NFC/NFD")
			}
		}
		symlink(t, dir, fmt.Sprintf("l%03d.go", i), nfd)
	}
	git("add", "-A")
	git("commit", "-qm", "init")
	start := time.Now()
	c, err := Diff(context.Background(), dir, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if dt := time.Since(start); dt > 5*time.Second {
		t.Errorf("Diff took %v for %d NFD/NFC symlinks", dt, n)
	}
	if len(c.Whole) != 0 {
		t.Errorf("unexpected whole changes: %v", c.Whole)
	}
}

// TestSameInodeHardlinkNFDLinear checks that many hardlinks sharing the same
// inode with NFC names referenced via NFD symlinks resolve in O(1) per lookup
// instead of rescanning and re-sorting the inode bucket quadratically.
func TestSameInodeHardlinkNFDLinear(t *testing.T) {
	dir, git, write := newRepo(t)
	write("base.txt", "shared\n")
	base := filepath.Join(dir, "base.txt")
	const n = 96
	for i := range n {
		nfc := filepath.Join(dir, fmt.Sprintf("caf\u00e9_%02d.txt", i))
		if err := os.Link(base, nfc); err != nil {
			t.Skipf("hardlinks unavailable: %v", err)
		}
		nfdTarget := fmt.Sprintf("cafe\u0301_%02d.txt", i)
		if _, err := os.Lstat(filepath.Join(dir, nfdTarget)); err != nil {
			t.Skip("filesystem does not normalize NFC/NFD")
		}
		symlink(t, dir, fmt.Sprintf("hlink_%02d.go", i), nfdTarget)
	}
	git("add", "-A")
	git("commit", "-qm", "hardlinks")
	start := time.Now()
	c, err := Diff(context.Background(), dir, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if dt := time.Since(start); dt > 5*time.Second {
		t.Errorf("Diff took %v for %d same-inode NFD hardlinks", dt, n)
	}
	if len(c.Whole) != 0 {
		t.Errorf("unexpected whole changes: %v", c.Whole)
	}
}
