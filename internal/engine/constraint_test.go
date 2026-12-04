package engine

import (
	"go/build"
	"io"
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
		// No blank line before the package clause: the comment documents
		// the package, and a // +build line there is none (Codex review
		// 24, 14); a //go:build line counts wherever it is in the header.
		{"a_test.go", "// +build hidden\n", ""},
		{"a_test.go", "// +build shown\n\n// +build hidden\n", "shown"},
		{"a_test.go", "//go:build custom\n", "custom"},
		{"a_test.go", "/* +build hidden */\n\n", ""},
		{"a_test.go", "/*\n//go:build hidden\n*/\n\n", ""},
		{"a_linux_test.go", "// +build hidden\n", "linux"},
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
		// Leading UTF-8 BOM at offset 0 is stripped once, matching go/build (Codex review 25, 4).
		{"a_test.go", "\xEF\xBB\xBF//go:build custom\n\n", "custom"},
		{"a_test.go", "\xEF\xBB\xBF// +build custom\n\n", "custom"},
		{"a_test.go", "\xEF\xBB\xBF\xEF\xBB\xBF//go:build custom\n\n", ""},
	} {
		x, err := fileConstraint(c.name, []byte(c.head+"package p\n\n//go:build after\n"))
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if x != nil {
			got = x.String()
		}
		if got != c.want {
			t.Errorf("%s with %q: %q, want %q", c.name, c.head, got, c.want)
		}
	}
	if _, err := fileConstraint("a.go", []byte("//go:build a\n//go:build b\n\npackage p\n")); err == nil {
		t.Error("two //go:build lines: no error")
	}
}

// TestFileConstraintAsGoBuild holds fileConstraint against go/build itself
// (Context.MatchFile, which reads a file's header as the go command does):
// for headers made of every start, constraint and end below, in every build
// of two tags, two systems and two architectures, the constraint holds
// exactly where go/build takes the file. The ends are the class of Codex
// review 24, 14: a // +build line counts only before a blank line that
// comes before the package clause.
func TestFileConstraintAsGoBuild(t *testing.T) {
	starts := []string{"", "\xEF\xBB\xBF", "\xEF\xBB\xBF\xEF\xBB\xBF", "// Copyright.\n", "// Copyright.\n\n", "\n\n", "/* a block */\n", "/*\na block\n// +build never\n//go:build never\n*/\n", "/* a */ // b\n\n"}
	lines := []string{
		"", "//go:build a", "// +build a", "//+build a", "// +build a b\n// +build linux", "// +build a,b !linux", "//go:build a\n// +build b", "// +build b\n//go:build a",
		"//go:build a && !b || windows", "//  go:build a", "//go:buildx a", "//go:build", "// +build", "// +build a\n\n// +build b", "  // +build a", "\t//go:build b",
		"// +build a\n/* c */\n// +build b", "// text +build a", "// +build !a\n// text", "//go:build a\n//go:build b", "//go:build a &&",
	}
	ends := []string{"\n\n", "\n", "\n// Package p.\n", "\n\n// Package p.\n", "\n/* c */\n\n", "\n\n/* c */\n", "\n\n\n// +build b\n", "\n \t\n"}
	names := []string{"f.go", "f_linux.go", "f_windows_arm64.go", "f_test.go"}
	type conf struct {
		a, b       bool
		goos, arch string
	}
	var confs []conf
	for _, a := range []bool{false, true} {
		for _, b := range []bool{false, true} {
			for _, goos := range []string{"linux", "windows"} {
				for _, arch := range []string{"amd64", "arm64"} {
					confs = append(confs, conf{a, b, goos, arch})
				}
			}
		}
	}
	n, hidden := 0, 0
	for _, start := range starts {
		for _, line := range lines {
			for _, end := range ends {
				src := start + line + end + "package p\n\n// +build b\n\nimport \"os\"\n"
				for _, name := range names {
					x, err := fileConstraint(name, []byte(src))
					for _, c := range confs {
						ctxt := build.Context{GOOS: c.goos, GOARCH: c.arch, Compiler: "gc", OpenFile: func(string) (io.ReadCloser, error) {
							return io.NopCloser(strings.NewReader(src)), nil
						}}
						if c.a {
							ctxt.BuildTags = append(ctxt.BuildTags, "a")
						}
						if c.b {
							ctxt.BuildTags = append(ctxt.BuildTags, "b")
						}
						want, wantErr := ctxt.MatchFile("/d", name)
						// go/build does not read the header of a file whose
						// name is another system's: no error there.
						if err == nil && wantErr != nil || err != nil && wantErr == nil && want {
							t.Fatalf("%s with %q, built with %+v: error %v, go/build's %v", name, src, c, err, wantErr)
						}
						if err != nil {
							continue
						}
						got := x == nil || x.Eval(func(tag string) bool {
							return tag == c.goos || tag == c.arch || tag == "a" && c.a || tag == "b" && c.b || tag == "unix" && c.goos == "linux" || tag == "gc"
						})
						if got != want {
							t.Fatalf("%s with %q, built with %+v: %v (%v), go/build takes it: %v", name, src, c, got, x, want)
						}
						n++
						if !want {
							hidden++
						}
					}
				}
			}
		}
	}
	if n < 10000 || hidden < 1000 || hidden > n-1000 {
		t.Errorf("%d builds compared, %d without the file", n, hidden)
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
		// The line is the package's documentation: Linux's builds have the
		// file whatever their tags (Codex review 24, 14).
		"alt_linux_test.go": "// +build hidden\npackage p\n\nimport \"testing\"\n\nfunc TestMain(m *testing.M) {}\n",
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
	p.IgnoredGoFiles = []string{"alt_linux_test.go"}
	if x := otherTestMains(p); x == nil || x.String() != "!linux" {
		t.Errorf("a // +build line right above the package clause: %v, want !linux", x)
	}
}
