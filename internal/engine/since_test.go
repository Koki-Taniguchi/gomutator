package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestSinceLinkedFile: a Go file that is a link counts all over in a run on
// the diff when the link points elsewhere, and when the file it points to
// changes: git diffs the name the link holds, not the Go file's lines (B,
// which no test runs, is in scope).
func TestSinceLinkedFile(t *testing.T) {
	endToEnd(t)
	src := "package calc\n\nfunc A(x int) int { return x + 1 }\n\nfunc B(x int) int { return x + %d }\n"
	dir := module(t, map[string]string{
		"calc/v1.inc":       fmt.Sprintf(src, 2),
		"calc/v2.inc":       fmt.Sprintf(src, 3),
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {\n\tif A(1) != 2 {\n\t\tt.Fatal(A(1))\n\t}\n}\n",
	})
	link := filepath.Join(dir, "calc", "x.go")
	point := func(to string) {
		t.Helper()
		if err := os.Remove(link); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if err := os.Symlink(to, link); err != nil {
			t.Fatal(err)
		}
	}
	point("v1.inc")
	git(t, dir, "init", "-q")
	git(t, dir, "add", "-A")
	git(t, dir, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-qm", "init")
	inScope := func() (n int) {
		t.Helper()
		for _, m := range run(t, dir, func(c *Config) { c.Since = "HEAD" }).Mutants {
			if m.InScope && m.Func == "B" {
				n++
			}
		}
		return n
	}
	point("v2.inc")
	if inScope() == 0 {
		t.Error("the link points elsewhere: no mutant of B in scope")
	}
	point("v1.inc")
	edit(t, filepath.Join(dir, "calc", "v1.inc"), "x + 2", "x + 4")
	if inScope() == 0 {
		t.Error("the file it points to changed: no mutant of B in scope")
	}
}
