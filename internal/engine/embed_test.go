package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestOwnEmbedded: a //go:embed pattern that takes in a file gomutator adds
// or replaces for the runs stops the run before any verdict, with the
// package, the pattern and the file (Codex review 23, 5). The lists of
// embedded files read before the overlay exists hold none of the files
// added: a test saw zz_gomutator_host_test.go, or the host itself, in its
// embed.FS, and a mutant that only showed there was reported killed where
// go test, which embeds neither, lets it live.
func TestOwnEmbedded(t *testing.T) {
	endToEnd(t)
	const lib = "package lib\n\nfunc F(x int) bool { return x == 0 }\n"
	const libTest = "package lib\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tif F(1) {\n\t\tt.Fatal(\"F(1) holds\")\n\t}\n}\n"
	// A test of p that reads name from what pattern embeds, once the mutant
	// of lib.F holds: go test, which has no such file, lets the mutant live.
	evidence := func(pattern, name string) string {
		return "package p\n\nimport (\n\t\"embed\"\n\t\"testing\"\n\n\t\"example.com/m/lib\"\n)\n\n//go:embed " + pattern + "\nvar assets embed.FS\n\n" +
			"func TestEvidence(t *testing.T) {\n\tif lib.F(1) {\n\t\tif _, err := assets.ReadFile(\"" + name + "\"); err == nil {\n\t\t\tt.Fatal(\"embedded\")\n\t\t}\n\t}\n}\n"
	}
	for _, tc := range []struct {
		name     string
		files    map[string]string
		patterns []string
		want     string // how the error starts; "" when the run goes on
	}{
		{"go_files_of_a_tested_package", map[string]string{
			"lib/f.go": lib, "p/p.go": "package p\n", "p/p_test.go": evidence("*.go", "zz_gomutator_host_test.go"),
		}, nil, "example.com/m/p: the //go:embed pattern *.go takes in p/p_test.go, which the runs build from gomutator's instrumented copy (and 2 more): the tests would not find embedded what go test embeds"},
		{"all_of_a_tested_package", map[string]string{
			"lib/f.go": lib, "p/p.go": "package p\n", "p/orig.txt": "ok\n", "p/p_test.go": evidence("all:*", "_gomutatorhost/host.go"),
		}, nil, "example.com/m/p: the //go:embed pattern all:* takes in p/_gomutatorhost/host.go, which gomutator adds for the runs (and 7 more)"},
		{"external_test_package", map[string]string{
			"lib/f.go": lib, "p/p.go": "package p\n", "p/x_test.go": strings.Replace(evidence("zz_*", "zz_gomutator_host_test.go"), "package p\n", "package p_test\n", 1), "p/zz_notes.txt": "ok\n",
		}, nil, "example.com/m/p: the //go:embed pattern zz_* takes in p/zz_gomutator_host_test.go, which gomutator adds for the runs (and 1 more)"},
		// sub, whose Go file is embedded, is not mutated; its tests, which
		// link lib, run.
		{"directory_of_a_tested_package", map[string]string{
			"a/a.go":          "package a\n\nimport \"embed\"\n\n//go:embed sub\nvar Assets embed.FS\n",
			"a/sub/s.go":      "package sub\n\nimport \"example.com/m/lib\"\n\nfunc G(x int) bool { return lib.F(x) }\n",
			"a/sub/s_test.go": "package sub\n\nimport \"testing\"\n\nfunc TestG(t *testing.T) {\n\tif G(1) {\n\t\tt.Fatal(\"G(1) holds\")\n\t}\n}\n",
			"lib/f.go":        lib, "lib/f_test.go": libTest,
		}, nil, "example.com/m/a: the //go:embed pattern sub takes in a/sub/s_test.go, which the runs build from gomutator's instrumented copy (and 2 more)"},
		{"file_of_the_variables", map[string]string{
			"lib/f.go": "package lib\n\nimport _ \"embed\"\n\n//go:embed 0*\nvar Notes string\n\nfunc F(x int) bool { return x == 0 }\n", "lib/0.txt": "ok\n", "lib/f_test.go": libTest,
		}, nil, "example.com/m/lib: the //go:embed pattern 0* takes in lib/0!gomutator.go, which gomutator adds for the runs (and 1 more):"},
		{"runtime_in_the_root", map[string]string{
			"m.go": "package m\n\nimport \"embed\"\n\n//go:embed gomutator*\nvar Assets embed.FS\n", "gomutator.txt": "ok\n", "lib/f.go": lib, "lib/f_test.go": libTest,
		}, nil, "example.com/m: the //go:embed pattern gomutator* takes in gomutatorrt/rt.go, which gomutator adds for the runs:"},
		// Nothing of gomutator's among what is embedded: the run goes on.
		{"other_files", map[string]string{
			"lib/f.go": lib, "lib/f_test.go": libTest, "p/p.go": "package p\n", "p/orig.txt": "ok\n", "p/testdata/in.txt": "in\n",
			"p/p_test.go": strings.Replace(evidence("*.txt testdata", "orig.txt"), "err == nil", "err != nil", 1),
		}, nil, ""},
		{"go_files_of_a_package_without_tests", map[string]string{
			"lib/f.go": lib, "lib/f_test.go": libTest, "q/q.go": "package q\n\nimport \"embed\"\n\n//go:embed *.go\nvar Source embed.FS\n",
		}, nil, ""},
		// The tests of a package that is only a dependency are not built:
		// what they embed is nobody's.
		{"tests_of_a_dependency", map[string]string{
			"lib/f.go": "package lib\n\nimport \"example.com/m/dep\"\n\nfunc F(x int) bool { return x == dep.Zero }\n", "lib/f_test.go": libTest,
			"dep/dep.go":      "package dep\n\nimport _ \"embed\"\n\n//go:embed data.txt\nvar Data string\n\nconst Zero = 0\n",
			"dep/data.txt":    "ok\n",
			"dep/dep_test.go": "package dep\n\nimport (\n\t\"embed\"\n\t\"testing\"\n)\n\n//go:embed *.go\nvar source embed.FS\n\nfunc TestSource(t *testing.T) {}\n",
		}, []string{"./lib"}, ""},
		// Review 24 #4: an unselected child command that sysCommands adds a
		// Sys file to embeds *.go (count-only check without knowing the name).
		{"unselected_child_command_embeds_go", map[string]string{
			"lib/f.go": lib,
			"app/main.go": `package main

import (
	"embed"
	"fmt"
	"os"

	"example.com/m/lib"
)

//go:embed *.go
var src embed.FS

func main() {
	ents, _ := src.ReadDir(".")
	if lib.F(1) && len(ents) != 1 {
		fmt.Fprintln(os.Stderr, "unexpected embedded go files", len(ents))
		os.Exit(1)
	}
}
`,
			"p/p_test.go": `package p

import (
	"os/exec"
	"testing"
)

func TestChild(t *testing.T) {
	if out, err := exec.Command("go", "run", "../app").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
`,
		}, []string{"./lib", "./p"}, "example.com/m/app: the //go:embed pattern *.go takes in app/0!gomutator_sys.go, which gomutator adds for the runs: a process the tests start that builds it would not find embedded what go test embeds;"},
		// Review 25 #6: tag-gated //go:embed in a file excluded from the parent build.
		{"tag_gated_child_command_embeds_go", map[string]string{
			"lib/f.go": lib,
			"app/main.go": `package main

import "example.com/m/lib"

func main() {
	_ = lib.F(1)
}
`,
			"app/alt.go": `//go:build alt

package main

import "embed"

//go:embed *.go
var src embed.FS
`,
			"p/p_test.go": `package p

import (
	"os/exec"
	"testing"
)

func TestChild(t *testing.T) {
	if out, err := exec.Command("go", "run", "-tags=alt", "../app").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
`,
		}, []string{"./lib", "./p"}, "app/alt.go: the //go:embed pattern *.go takes in app/0!gomutator_sys.go, which gomutator adds for the runs: a process the tests start with other build tags would not find embedded what go test embeds;"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := module(t, tc.files)
			cache := t.TempDir()
			res, err := Run(t.Context(), Config{Dir: dir, CacheDir: cache, Jobs: 2, Patterns: tc.patterns})
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				mutated := "x == 0"
				if tc.name == "tests_of_a_dependency" {
					mutated = "x == dep.Zero"
				}
				a := plainGoTestVerdict(t, dir, "", "lib/f.go", mutated, strings.Replace(mutated, "==", "!=", 1), tc.patterns, nil)
				if m := find(t, res, "F", "EqualityOperator", strings.Replace(mutated, "==", "!=", 1)); m.Status != a || a != Killed {
					t.Errorf("%s/%s, go test: %s, want both Killed", m.Status, m.Reason, a)
				}
				return
			}
			if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
				t.Errorf("%v\nwant an error that starts with %q", err, tc.want)
			}
			if _, statErr := os.Stat(filepath.Join(cache, "snapshot.json")); statErr == nil {
				t.Error("a snapshot was saved")
			}
			// The mutant go test lets live, which a run that went on would
			// have reported killed (the review's case).
			if strings.Contains(tc.files["p/p_test.go"]+tc.files["p/x_test.go"], "TestEvidence") {
				if a := plainGoTestVerdict(t, dir, "", "lib/f.go", "x == 0", "x != 0", nil, nil); a != Survived {
					t.Errorf("go test: %s, want Survived", a)
				}
			}
		})
	}
}

// TestOwnEmbeddedRows: which rows of go list under the overlay stop the run,
// and what the error names. No go list when no package embeds anything.
func TestOwnEmbeddedRows(t *testing.T) {
	root := t.TempDir()
	write := func(rel string) string {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	pTest := write("p/p_test.go")
	added := filepath.Join(root, "p", "zz_gomutator_host_test.go")
	host := filepath.Join(root, "p", "_gomutatorhost", "host.go")
	for _, tc := range []struct {
		name   string
		before listPkg   // the package as it is
		rows   []listPkg // under the overlay
		tags   string
		want   string
	}{
		{"nothing embedded", listPkg{}, nil, "", "no go list"},
		{"nothing of the overlay", listPkg{EmbedFiles: []string{"a.txt"}},
			[]listPkg{{ImportPath: "m/p", EmbedPatterns: []string{"*.txt"}, EmbedFiles: []string{"a.txt", "b.txt"}}}, "", ""},
		{"a file added", listPkg{EmbedFiles: []string{"p.go"}},
			[]listPkg{{ImportPath: "m/p", EmbedPatterns: []string{"*.txt", "*.go"}, EmbedFiles: []string{"a.txt", "p.go", "zz_gomutator_host_test.go"}}}, "",
			"m/p: the //go:embed pattern *.go takes in p/zz_gomutator_host_test.go, which gomutator adds for the runs: the tests would not find embedded what go test embeds; name the files to embed in the pattern, or leave the package out of the run"},
		{"a file replaced, and others", listPkg{TestEmbedFiles: []string{"p_test.go"}},
			[]listPkg{{ImportPath: "m/p", TestEmbedPatterns: []string{"all:*"}, TestEmbedFiles: []string{"_gomutatorhost/host.go", "p_test.go", "zz_gomutator_host_test.go"}}}, "",
			"m/p: the //go:embed pattern all:* takes in p/_gomutatorhost/host.go, which gomutator adds for the runs (and 2 more): "},
		{"a file replaced", listPkg{XTestEmbedFiles: []string{"p_test.go"}},
			[]listPkg{{ImportPath: "m/p", XTestEmbedPatterns: []string{"p_test.go"}, XTestEmbedFiles: []string{"p_test.go"}}}, "blue",
			"m/p: the //go:embed pattern p_test.go takes in p/p_test.go, which the runs build from gomutator's instrumented copy: "},
		{"tests that are not built", listPkg{EmbedFiles: []string{"a.txt"}},
			[]listPkg{{ImportPath: "m/p", EmbedPatterns: []string{"a.txt"}, EmbedFiles: []string{"a.txt"}, TestEmbedPatterns: []string{"*.go"}, TestEmbedFiles: []string{"p_test.go"},
				XTestEmbedPatterns: []string{"*.go"}, XTestEmbedFiles: []string{"p_test.go"}}}, "", ""},
		{"rows of the test binary", listPkg{EmbedFiles: []string{"a.txt"}},
			[]listPkg{{ImportPath: "m/p", EmbedPatterns: []string{"a.txt"}, EmbedFiles: []string{"a.txt"}},
				{ImportPath: "m/p [m/p.test]", ForTest: "m/p", EmbedPatterns: []string{"*.go"}, EmbedFiles: []string{"p_test.go"}},
				{ImportPath: "m/p.test", EmbedFiles: []string{"p_test.go"}}}, "", ""},
	} {
		before := tc.before
		before.ImportPath, before.Dir = "m/p", filepath.Join(root, "p")
		e := &engine{root: root, cache: filepath.Join(root, "cache"), cfg: Config{Tags: tc.tags},
			order: []string{"m/p"}, pkgs: map[string]*pkgData{"m/p": {list: &before}},
			overlay: map[string]string{pTest: "x", added: "x", host: "x"}}
		called := ""
		e.goRun = func(_ context.Context, args ...string) ([]byte, []byte, error) {
			called = strings.Join(args, " ")
			var out []byte
			for _, r := range tc.rows {
				r.Dir = before.Dir
				b, _ := json.Marshal(r)
				out = append(out, b...)
			}
			return out, nil, nil
		}
		err := e.ownEmbedded(t.Context())
		args := "list -e -overlay=" + filepath.Join(root, "cache", "overlay.json") + " -test -json=ImportPath,Dir,GoFiles,ForTest,EmbedPatterns,EmbedFiles,TestEmbedPatterns,TestEmbedFiles,XTestEmbedPatterns,XTestEmbedFiles"
		if tc.tags != "" {
			args += " -tags " + tc.tags
		}
		switch {
		case tc.want == "no go list":
			if err != nil || called != "" {
				t.Errorf("%s: %v, go %s", tc.name, err, called)
			}
		case called != args+" "+before.Dir:
			t.Errorf("%s: go %s\nwant  go %s %s", tc.name, called, args, before.Dir)
		case tc.want == "" && err != nil, tc.want != "" && (err == nil || !strings.HasPrefix(err.Error(), tc.want)):
			t.Errorf("%s: %v\nwant %q", tc.name, err, tc.want)
		}
	}
}

func TestEmbedPattern(t *testing.T) {
	for _, c := range []struct{ patterns, file, want string }{
		{"*.go", "a.go", "*.go"},
		{"*.txt *.go", "a.go", "*.go"},
		{"all:*", "_gomutatorhost/host.go", "all:*"},
		{"sub", "sub/deep/a_test.go", "sub"},
		{"a/*/c x", "a/b/c/d.go", "a/*/c"},
		{"*.txt sub/*.go", "sub/a.go", "sub/*.go"},
		{"[0-9]*", "0!gomutator.go", "[0-9]*"},
		{"a b", "c", "a b"}, // none: all of them
	} {
		if got := embedPattern(strings.Fields(c.patterns), c.file); got != c.want {
			t.Errorf("embedPattern(%q, %q) = %q, want %q", c.patterns, c.file, got, c.want)
		}
	}
}

func TestEmbedMatches(t *testing.T) {
	for _, c := range []struct {
		pat, file string
		want      bool
	}{
		{"*.go", "0!gomutator_sys.go", true},
		{"main.go", "0!gomutator_sys.go", false},
		{".", "0!gomutator_sys.go", true},
		{".", "_gomutatorhost/host.go", false},
		{"all:.", "_gomutatorhost/host.go", true},
		{"sub", "sub/0!gomutator_sys.go", true},
		{"sub", "sub/_gomutatorhost/host.go", false},
		{"all:sub", "sub/_gomutatorhost/host.go", true},
	} {
		if got := embedMatches(c.pat, c.file); got != c.want {
			t.Errorf("embedMatches(%q, %q) = %v, want %v", c.pat, c.file, got, c.want)
		}
	}
}
