package engine

import (
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestKnownSystems holds knownOS and knownArch against the lists of the
// toolchain (internal/syslist), which the go command reads file names by.
func TestKnownSystems(t *testing.T) {
	goroot, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Skip(err)
	}
	src, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(goroot)), "src", "internal", "syslist", "syslist.go"))
	if err != nil {
		t.Skip(err)
	}
	for name, got := range map[string]map[string]bool{"KnownOS": knownOS, "KnownArch": knownArch} {
		block := regexp.MustCompile(`(?s)var ` + name + ` = map\[string\]bool\{(.*?)\n\}`).FindSubmatch(src)
		if block == nil {
			t.Fatalf("no %s in syslist.go", name)
		}
		var want []string
		for _, m := range regexp.MustCompile(`"(\w+)":\s*true`).FindAllSubmatch(block[1], -1) {
			want = append(want, string(m[1]))
		}
		slices.Sort(want)
		if have := slices.Sorted(maps.Keys(got)); !slices.Equal(have, want) {
			t.Errorf("%s: %v, the toolchain's %v", name, have, want)
		}
	}
}

// TestFileConstraint: the constraint of a file is its //go:build line (or
// its // +build lines, without one) and what its name ends with, as the go
// command reads both.
func TestFileConstraint(t *testing.T) {
	for _, c := range []struct{ name, head, want string }{
		{"a_test.go", "", ""},
		{"a_test.go", "// A comment.\n\n", ""},
		{"a_test.go", "//go:build custom\n\n", "custom"},
		{"a_test.go", "// Copyright.\n\n//go:build custom || (linux && !cgo)\n// +build ignored\n\n", "custom || (linux && !cgo)"},
		{"a_test.go", "// +build linux darwin\n// +build amd64\n\n", "(linux || darwin) && amd64"},
		{"a_linux_test.go", "", "linux"},
		{"a_linux.go", "", "linux"},
		{"a_windows_arm64_test.go", "", "windows && arm64"},
		{"a_arm64_test.go", "//go:build custom || other\n\n", "(custom || other) && arm64"},
		// The name's first element is no system's, and unix is no name's.
		{"linux_test.go", "", ""},
		{"linux.go", "", ""},
		{"a_unix_test.go", "", ""},
		{"a_linux_x_test.go", "", ""},
		{"a_amd64_linux_test.go", "", "linux"},
		{"a_test_linux.go", "", "linux"},
	} {
		f, err := parser.ParseFile(token.NewFileSet(), c.name, c.head+"package p\n\n//go:build after\n", parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if x := fileConstraint(c.name, f); x != nil {
			got = x.String()
		}
		if got != c.want {
			t.Errorf("%s with %q: %q, want %q", c.name, c.head, got, c.want)
		}
	}
}

// TestOtherTestMains: the TestMain gomutator adds is in no build that has a
// file of the directory with one.
func TestOtherTestMains(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"main_test.go":       "//go:build custom\n\npackage p\n\nimport \"testing\"\n\nfunc TestMain(m *testing.M) {}\n",
		"main_plan9_test.go": "package p_test\n\nimport \"testing\"\n\nfunc TestMain(m *testing.M) {}\n",
		"other_test.go":      "//go:build other\n\npackage p\n\nimport \"testing\"\n\nfunc TestOther(t *testing.T) {}\n",
		"broken_test.go":     "//go:build broken\n\npackage p\n\nfunc TestMain(\n",
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p := &listPkg{Dir: dir, IgnoredGoFiles: []string{"broken_test.go", "main_plan9_test.go", "main_test.go", "other_test.go"}}
	if x := otherTestMains(p); x == nil || x.String() != "!plan9 && !custom" {
		t.Errorf("the constraint: %v, want !plan9 && !custom", x)
	}
	p.IgnoredGoFiles = []string{"other_test.go"}
	if x := otherTestMains(p); x != nil {
		t.Errorf("no TestMain in the files left out: %v", x)
	}
}
