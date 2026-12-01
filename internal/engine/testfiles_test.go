package engine

import (
	"path/filepath"
	"testing"
)

// TestBuildLineVersion: //go:build go1.21 compiles a test helper with loop
// variables shared by the iterations (Hidden is 2); go1.22 gives each its
// own (Hidden is 1), and x != 0 survives. The edit runs the test again.
func TestBuildLineVersion(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go":        "package calc\n\nfunc F(x int) bool { return x == 0 }\n",
		"calc/helper_test.go": "//go:build go1.21\n\npackage calc\n\nvar fs []func() int\n\nfunc init() {\n\tfor _, v := range []int{1, 2} {\n\t\tfs = append(fs, func() int { return v })\n\t}\n}\n\nfunc Hidden() int { return fs[0]() }\n",
		"calc/calc_test.go":   "package calc\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tif F(1) && Hidden() == 2 {\n\t\tt.Fatal(\"F(1)\")\n\t}\n}\n",
	})
	if s := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0").Status; s != Killed {
		t.Fatalf("x != 0 under go1.21: %s, want Killed", s)
	}
	edit(t, filepath.Join(dir, "calc", "helper_test.go"), "go1.21", "go1.22")
	cached := run(t, dir, nil)
	fresh := run(t, dir, func(c *Config) { c.NoCache, c.CacheDir = true, t.TempDir() })
	sameVerdicts(t, cached, fresh)
	if s := find(t, fresh, "F", "EqualityOperator", "x != 0").Status; s != Survived {
		t.Errorf("x != 0 under go1.22: %s, want Survived", s)
	}
}
