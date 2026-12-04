package engine

import (
	"fmt"
	"go/parser"
	"go/token"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
)

// TestTestMainPackage: the generated TestMain goes into the external test
// package, which is new or imports os and testing already, else into the
// package's tests if they do, unless a declaration named TestMain
// (TestMain(t *testing.T)) is there. No new external test package where a
// package the tests link has its import path (taken).
func TestTestMainPackage(t *testing.T) {
	both := &listPkg{Name: "p", TestGoFiles: []string{"p_test.go"}, XTestGoFiles: []string{"x_test.go"}}
	ext := &listPkg{Name: "p", XTestGoFiles: []string{"x_test.go"}}
	in := &listPkg{Name: "p", TestGoFiles: []string{"p_test.go"}}
	none := &listPkg{Name: "p"}
	all, noOS, noTesting := []string{"fmt", "os", "testing"}, []string{"fmt", "testing"}, []string{"fmt", "os"}
	for _, c := range []struct {
		p           *listPkg
		deps, xdeps []string
		named       [2]bool
		taken       bool
		want        string
	}{
		{both, all, all, [2]bool{}, false, "p_test"},
		{ext, nil, all, [2]bool{}, false, "p_test"},
		{in, all, nil, [2]bool{}, false, "p_test"}, // a new external test package
		{none, nil, nil, [2]bool{}, false, "p_test"},
		{in, noOS, nil, [2]bool{true, false}, false, "p_test"},
		{both, all, all, [2]bool{true, false}, false, "p_test"},
		{both, all, all, [2]bool{false, true}, false, "p"},
		{both, all, noOS, [2]bool{}, false, "p"},
		{both, all, noTesting, [2]bool{}, false, "p"},
		{both, all, all, [2]bool{true, true}, false, ""},
		{both, noOS, noTesting, [2]bool{}, false, ""},
		{both, noTesting, all, [2]bool{false, true}, false, ""},
		{both, all, noOS, [2]bool{true, false}, false, ""},
		{ext, all, noOS, [2]bool{}, false, ""},      // no test file in the package: none added
		{ext, nil, noTesting, [2]bool{}, false, ""}, // examples alone: fmt, no testing
		{ext, nil, all, [2]bool{false, true}, false, ""},
		{in, all, nil, [2]bool{false, true}, false, "p"},
		{none, all, nil, [2]bool{false, true}, false, ""},
		// The import path of a new external test package is a package's.
		{in, all, nil, [2]bool{}, true, "p"},
		{in, noOS, nil, [2]bool{}, true, ""},
		{in, all, nil, [2]bool{true, false}, true, ""},
		{none, all, nil, [2]bool{}, true, ""},
	} {
		newExt := len(c.p.XTestGoFiles) == 0 && !c.taken
		if got, ok := testMainPackage(c.p, c.deps, c.xdeps, c.named, newExt); got != c.want || ok != (c.want != "") {
			t.Errorf("%+v %v %v %v taken %v: %s %v, want %q", c.p, c.deps, c.xdeps, c.named, c.taken, got, ok, c.want)
		}
	}
}

// TestDeclares: a function, a variable or a type at the top level takes a
// name; a method does not.
func TestDeclares(t *testing.T) {
	for src, want := range map[string]bool{
		"func TestMain(t *testing.T) {}":              true,
		"var TestMain = 1":                            true,
		"var (\n\tx, TestMain = 1, 2\n)":              true,
		"type TestMain int":                           true,
		"type s struct{}\n\nfunc (s) TestMain() {}":   false,
		"func f() { var TestMain int; _ = TestMain }": false,
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "x_test.go", "package p\n\n"+src+"\n", 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := declares(f, "TestMain"); got != want {
			t.Errorf("%q: %v", src, got)
		}
	}
}

// TestNamesTestMain: an import named TestMain takes the name from the
// package block too (a file block's name may not be declared there).
func TestNamesTestMain(t *testing.T) {
	for src, want := range map[string]bool{
		"var TestMain = 1": true,
		"import TestMain \"fmt\"\n\nvar _ = TestMain.Sprint": true,
		"import other \"fmt\"\n\nvar _ = other.Sprint":       false,
		"import \"fmt\"\n\nvar _ = fmt.Sprint":               false,
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "x.go", "package p\n\n"+src+"\n", 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := namesTestMain(f); got != want {
			t.Errorf("%q: %v", src, got)
		}
	}
}

// TestTestStates: a test's hash changes with its own code and with what the
// package's tests share, and not with the rest.
func TestTestStates(t *testing.T) {
	type world struct {
		testHash, support, testdata, otherTestdata, embed, ext, cgo, c, h, asm, extOther, asmOther string
	}
	base := world{"t1", "s1", "d1", "o1", "e1", "x1", "g1", "c1", "h1", "a1", "y1", "b1"}
	states := func(w world) []*TestState {
		e := &engine{root: "/m",
			pkgs: map[string]*pkgData{
				"m/cgo": {list: &listPkg{Dir: "/m/cgo", GoFiles: []string{"c.go"}, CgoFiles: []string{"wrap.go"}, EmbedFiles: []string{"c.txt"},
					CFiles: []string{"x.c"}, HFiles: []string{"x.h"}}},
				// Instrumented, with assembly: its Go code counts by function.
				"m/asm":   {target: true, list: &listPkg{Dir: "/m/asm", GoFiles: []string{"a.go"}, SFiles: []string{"a_arm64.s"}}},
				"m/other": {list: &listPkg{Dir: "/m/other", GoFiles: []string{"o.go"}, SFiles: []string{"o.s"}}},
			},
			testDeps: map[string][]string{"m/p": {"m/p", "m/cgo", "m/asm"}},
			next:     newSnapshot()}
		e.next.Hashes = map[string]FileHash{
			"p/testdata/in.txt": {Hash: w.testdata}, "p/testdata2/in.txt": {Hash: w.otherTestdata}, "p/te.txt": {Hash: w.embed},
			"cgo/c.go": {Hash: "c"}, "cgo/c.txt": {Hash: w.ext}, "cgo/wrap.go": {Hash: w.cgo}, "cgo/x.c": {Hash: w.c}, "cgo/x.h": {Hash: w.h},
			"asm/a.go": {Hash: "a"}, "asm/a_arm64.s": {Hash: w.asm},
			"other/o.go": {Hash: w.extOther}, "other/o.s": {Hash: w.asmOther},
		}
		d := &pkgData{list: &listPkg{Dir: "/m/p", XTestEmbedFiles: []string{"te.txt"}},
			testFiles: []*instrument.TestFileResult{
				{Rel: "p/a_test.go", SupportHash: w.support, Tests: []instrument.TestFunc{{Name: "TestA", File: "p/a_test.go", Line: 3, Hash: w.testHash}}},
				{Rel: "p/b_test.go", SupportHash: "s2", Tests: []instrument.TestFunc{{Name: "TestB", File: "p/b_test.go", Line: 5, Hash: "t2"}, {Name: "TestC", File: "p/b_test.go", Line: 9, Hash: "t3"}}},
			}}
		return e.testStates("m/p", d, e.externalFiles(), nil)
	}
	before := states(base)
	var names []string
	for _, s := range before {
		names = append(names, fmt.Sprintf("%s %s %s:%d", s.Pkg, s.Name, s.File, s.Line))
	}
	if fmt.Sprint(names) != "[m/p TestA p/a_test.go:3 m/p TestB p/b_test.go:5 m/p TestC p/b_test.go:9]" {
		t.Errorf("tests %v", names)
	}
	if before[0].Hash == before[1].Hash {
		t.Error("two tests, one hash")
	}
	for _, c := range []struct {
		name         string
		change       func(w *world)
		own, sharing bool // TestA's hash, TestB's hash change
	}{
		{"its code", func(w *world) { w.testHash = "t9" }, true, false},
		{"support code", func(w *world) { w.support = "s9" }, true, true},
		{"testdata", func(w *world) { w.testdata = "d9" }, true, true},
		{"an embedded file", func(w *world) { w.embed = "e9" }, true, true},
		{"a file of a package not instrumented, linked", func(w *world) { w.ext = "x9" }, true, true},
		{"its cgo file", func(w *world) { w.cgo = "g9" }, true, true},
		{"its C file", func(w *world) { w.c = "c9" }, true, true},
		{"its header", func(w *world) { w.h = "h9" }, true, true},
		{"the assembly of an instrumented package, linked", func(w *world) { w.asm = "a9" }, true, true},
		{"a file of a package not instrumented, not linked", func(w *world) { w.extOther = "y9" }, false, false},
		{"its assembly", func(w *world) { w.asmOther = "b9" }, false, false},
		{"another directory's testdata", func(w *world) { w.otherTestdata = "o9" }, false, false},
	} {
		w := base
		c.change(&w)
		after := states(w)
		if own, sharing := after[0].Hash != before[0].Hash, after[1].Hash != before[1].Hash; own != c.own || sharing != c.sharing {
			t.Errorf("%s: TestA changed %v, TestB changed %v; want %v, %v", c.name, own, sharing, c.own, c.sharing)
		}
	}
}

func TestImportsOf(t *testing.T) {
	got := importsOf([]*listPkg{
		{Imports: []string{"fmt", "C", "unsafe", "x.org/y"}, ImportMap: map[string]string{"x.org/y": "m/vendor/x.org/y"}},
		{Imports: []string{"errors", "fmt"}},
	})
	if fmt.Sprint(got) != "[errors fmt m/vendor/x.org/y]" {
		t.Errorf("imports %v", got)
	}
	if got := importsOf([]*listPkg{{Imports: []string{"C"}}}); len(got) != 0 {
		t.Errorf("only C: %v", got)
	}
}

// TestTestInitOrder: the order of a package's variables with its test files
// is of the files type-checked together; where they are not (a test file
// that does not parse, a name no file declares), the hash is of the
// package's files as they are, and changes with any of them.
func TestTestInitOrder(t *testing.T) {
	const src = "package p\n\ntype Inner struct{}\n\nfunc (Inner) Load() int { return 0 }\n\ntype T struct{ Inner }\n\nfunc latent() int { return T{}.Load() }\n"
	const test = "package p\n\nvar A = latent()\n\nvar B = 1\n"
	hash := func(test, fileHash string) string {
		t.Helper()
		dir := t.TempDir()
		for name, s := range map[string]string{"p.go": src, "p_test.go": test} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		e := &engine{root: dir, next: newSnapshot()}
		e.next.Hashes["p.go"] = FileHash{Hash: fileHash}
		fset := token.NewFileSet()
		d := &pkgData{list: &listPkg{ImportPath: "m/p", Dir: dir, GoFiles: []string{"p.go"}, TestGoFiles: []string{"p_test.go"}}}
		h, _, _, err := e.testVariant(d, &listPkg{}, fset, nil, "", nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	base := hash(test, "1")
	if got := hash(test, "2"); got != base {
		t.Errorf("the order known: the hash follows the files' (%s, %s)", base, got)
	}
	if got := hash(test+"\nfunc (T) Load() int { return B }\n", "1"); got == base {
		t.Error("a method of the test file that has A wait for B: the same hash")
	}
	if got := hash(test+"\nfunc (T) Other() int { return B }\n", "1"); got != base {
		t.Error("a method of the test file no initializer names: another hash")
	}
	for name, broken := range map[string]string{"an undeclared name": test + "\nvar C = missing\n", "no Go": test + "\nfunc {\n"} {
		whole := hash(broken, "1")
		if whole == base || whole != hash(broken+"\n// more\n", "1") {
			t.Errorf("%s: %s is not of the package's files alone (the order known: %s)", name, whole, base)
		}
		if whole == hash(broken, "2") {
			t.Errorf("%s: the hash does not follow the package's files", name)
		}
	}
}

func TestLangVersion(t *testing.T) {
	for in, want := range map[string]string{"1.27": "go1.27", "1.27.1": "go1.27", "": "", "1": ""} {
		if got := langVersion(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// TestAPIHash: a package's API hash changes with its declarations and
// function signatures, not with function bodies or layout.
func TestAPIHash(t *testing.T) {
	dir := t.TempDir()
	const src = "package p\n\ntype T struct{ n int }\n\nconst K = 1\n\nfunc F(x int) int {\n\treturn x + K\n}\n\nfunc (t T) M() {}\n"
	hash := func(files map[string]string) string {
		t.Helper()
		for n, s := range files {
			if err := os.WriteFile(filepath.Join(dir, n), []byte(s), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		names := slices.Sorted(maps.Keys(files))
		e := &engine{root: dir, next: newSnapshot(), pkgs: map[string]*pkgData{"m/p": {list: &listPkg{Dir: dir, GoFiles: append(names, "missing.go")}}}}
		return e.apiHash("m/p", map[string]string{})
	}
	base := hash(map[string]string{"p.go": src})
	for _, c := range []struct {
		old, new string
		same     bool
	}{
		{"return x + K", "return x - K", true},
		{"func F(x int) int {\n", "func F(x int) int { // F\n", true},
		{"func F(x int) int", "func F(x int64) int", false},
		{"n int", "n uint", false},
		{"K = 1", "K = 2", false},
		{"func (t T) M() {}", "func (t *T) M() {}", false},
	} {
		if got := hash(map[string]string{"p.go": strings.Replace(src, c.old, c.new, 1)}); (got == base) != c.same {
			t.Errorf("%q -> %q: same %v", c.old, c.new, got == base)
		}
	}
	if hash(map[string]string{"p.go": src, "q.go": "package p\n"}) == base {
		t.Error("a file added: same hash")
	}
	broken := hash(map[string]string{"p.go": "package p\n\nfunc {"})
	if broken == base || broken == hash(map[string]string{"p.go": "package p\n\nfunc {", "q.go": "package p\n"}) {
		t.Error("an unparsable file: not hashed")
	}
	memo := map[string]string{"m/p": "memo"}
	if h := (&engine{}).apiHash("m/p", memo); h != "memo" {
		t.Errorf("memo not used: %s", h)
	}
}

// TestTestIdents: the identifiers of a package's test files, read once.
func TestTestIdents(t *testing.T) {
	dir := t.TempDir()
	for n, s := range map[string]string{
		"a_test.go": "package p\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { _ = limit /* comment */ + 1 }\n",
		"x_test.go": "package p_test\n\nvar _ = \"quoted\"\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e := &engine{pkgs: map[string]*pkgData{"m/p": {list: &listPkg{Dir: dir, TestGoFiles: []string{"a_test.go", "missing_test.go"}, XTestGoFiles: []string{"x_test.go"}}}}}
	words := e.testIdents("m/p")
	if got := strings.Join(slices.Sorted(maps.Keys(words)), " "); got != "T TestA _ limit p p_test t testing" {
		t.Errorf("identifiers %s", got)
	}
	words["added"] = true
	if !e.testIdents("m/p")["added"] {
		t.Error("read again")
	}
	if len(e.testIdents("m/none")) != 0 {
		t.Error("an unknown package has identifiers")
	}
}

// TestStaticTests: the tests that can observe a mutant reached during
// initialization.
func TestStaticTests(t *testing.T) {
	next := newSnapshot()
	next.Binaries["m/p"] = &BinaryState{Scopes: []string{"p/p.go#init"}}
	next.Binaries["m/old"] = &BinaryState{} // before initialization's scopes were recorded
	next.Tests["m/p#TestA"] = &TestState{Scopes: []string{"p/p.go#Read"}}
	next.Tests["m/p#TestB"] = &TestState{Scopes: []string{"p/p.go#Other"}}
	e := &engine{next: next,
		scopes: map[string]instrument.Scope{
			"p/p.go#var:table": {Local: true, Readers: []string{"p/p.go#Read"}, Vars: []string{"table"}},
			"p/p.go#var:named": {Local: true, Readers: []string{"p/p.go#Read"}, Vars: []string{"named"}},
			"p/p.go#var:init":  {Local: true, Readers: []string{"p/p.go#init"}, Vars: []string{"early"}},
			"p/p.go#var:pub":   {Readers: []string{"p/p.go#Read"}, Vars: []string{"Pub"}},
		},
		testWords: map[string]map[string]bool{"m/p": {"named": true}}}
	all := []string{"m/p#TestA", "m/p#TestB"}
	for _, c := range []struct {
		m    *instrument.Mutant
		bin  string
		want string
	}{
		{&instrument.Mutant{Scope: "p/p.go#var:table"}, "m/p", "[m/p#TestA]"},
		{&instrument.Mutant{Scope: "p/p.go#var:named"}, "m/p", "[m/p#TestA m/p#TestB]"}, // a test names it
		{&instrument.Mutant{Scope: "p/p.go#var:init"}, "m/p", "[m/p#TestA m/p#TestB]"},  // read during initialization
		{&instrument.Mutant{Scope: "p/p.go#var:pub"}, "m/p", "[m/p#TestA m/p#TestB]"},   // other packages can read it
		{&instrument.Mutant{Scope: "p/p.go#F"}, "m/p", "[m/p#TestA m/p#TestB]"},
		{&instrument.Mutant{Scope: "p/p.go#var:table"}, "m/old", "[m/p#TestA m/p#TestB]"},
		{&instrument.Mutant{Scope: "p/p.go#var:table"}, "m/none", "[m/p#TestA m/p#TestB]"},
		{nil, "m/p", "[m/p#TestA m/p#TestB]"},
	} {
		if got := fmt.Sprint(e.staticTests(c.m, c.bin, all)); got != c.want {
			t.Errorf("%v in %s: %s, want %s", c.m, c.bin, got, c.want)
		}
	}
}

// TestGivesSys: the call of Sys imports syscall. A package that waits for
// syscall already keeps its place; a package main is the last initialized of
// the binary it is the main of (Go spec, "Package initialization": a package
// after its imports), and the packages syscall brings wait for none of the
// binary's (InitOrder.lean, added_kept). With tests, a test binary links it
// too, before other packages.
//
// The file with the call is there in every build of the package, those of
// the processes the tests start with other tags or for another system too:
// the package must wait for syscall in every one (Codex review 24, 3: a
// file of this build alone made it depend on syscall, and a go run
// -tags=... of the tests initialized it after a package it came before).
// So only a file every build has makes a link of the chain to syscall.
func TestGivesSys(t *testing.T) {
	dir := t.TempDir()
	imp := func(path string) string { return "package p\n\nimport _ \"" + path + "\"\n" }
	files := map[string]string{
		"direct/a.go":       imp("errors"),
		"direct/b.go":       "// Copyright.\n\n" + imp("syscall"),
		"tagged/a.go":       "//go:build !alternate\n\n" + imp("syscall"),
		"plus/a.go":         "// +build !alternate\n\n" + imp("syscall"),
		"doc/a.go":          "// +build !alternate\n" + imp("syscall"), // the package's documentation: no constraint
		"named/a_linux.go":  imp("syscall"),
		"named/a_arm64.go":  imp("syscall"),
		"named/a_test.go":   imp("syscall"),
		"cgo/a.go":          "package p\n\nimport \"C\"\n\nimport _ \"syscall\"\n",
		"mixed/a.go":        "//go:build custom\n\n" + imp("syscall"),
		"mixed/b.go":        imp("syscall"),
		"far/a.go":          imp("m/near"),
		"near/a.go":         imp("m/direct"),
		"farTagged/a.go":    imp("m/tagged"), // the chain breaks at its second link
		"nearTagged/a.go":   "//go:build custom\n\n" + imp("m/direct"),
		"vendored/a.go":     imp("x/sys"),
		"vendor/x/sys/a.go": imp("syscall"),
		"ext/a.go":          imp("other/sys"),
		"other/sys/a.go":    imp("syscall"),
		"pure/a.go":         imp("errors"),
		"broken/a.go":       "package p\n\nimport _ \"syscall\n",
		"twice/a.go":        "//go:build a\n//go:build b\n\n" + imp("syscall"), // the go command refuses the file
	}
	for name, src := range files {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mod := &listModule{Path: "m", Dir: dir, Main: true}
	otherMod := &listModule{Path: "other", Dir: filepath.Join(dir, "other")}
	row := func(ip string, goFiles ...string) *listPkg {
		return &listPkg{ImportPath: ip, Name: "p", Dir: filepath.Join(dir, strings.TrimPrefix(ip, "m/")), GoFiles: goFiles, Deps: []string{"errors", "syscall"}, Module: mod}
	}
	rows := []*listPkg{
		row("m/direct", "a.go", "b.go"), row("m/tagged", "a.go"), row("m/plus", "a.go"), row("m/doc", "a.go"), row("m/named", "a_linux.go", "a_arm64.go"),
		{ImportPath: "m/cgo", Name: "p", Dir: filepath.Join(dir, "cgo"), CgoFiles: []string{"a.go"}, Deps: []string{"syscall"}, Module: mod},
		row("m/mixed", "a.go", "b.go"), row("m/far", "a.go"), row("m/near", "a.go"), row("m/farTagged", "a.go"), row("m/nearTagged", "a.go"),
		row("m/vendored", "a.go"),
		{ImportPath: "m/vendor/x/sys", Name: "p", Dir: filepath.Join(dir, "vendor/x/sys"), GoFiles: []string{"a.go"}, Deps: []string{"syscall"}},
		row("m/ext", "a.go"),
		{ImportPath: "other/sys", Name: "p", Dir: filepath.Join(dir, "other/sys"), GoFiles: []string{"a.go"}, Deps: []string{"syscall"}, Module: otherMod},
		row("m/broken", "a.go"), row("m/twice", "a.go"),
		{ImportPath: "m/pure", Name: "p", Dir: filepath.Join(dir, "pure"), GoFiles: []string{"a.go"}, Deps: []string{"errors"}, Module: mod},
	}
	e := &engine{listed: map[string]*listPkg{}}
	for _, p := range rows {
		e.listed[p.ImportPath] = p
	}
	e.listed["m/vendored"].ImportMap = map[string]string{"x/sys": "m/vendor/x/sys"}
	for ip, want := range map[string]bool{
		"m/direct": true, "m/tagged": false, "m/plus": false, "m/doc": true, "m/named": false, "m/cgo": false, "m/mixed": true,
		"m/far": true, "m/near": true, "m/farTagged": false, "m/nearTagged": false, "m/vendored": false, "m/ext": false, "m/pure": false, "m/broken": false, "m/twice": false,
		"m/unlisted": false,
	} {
		p := e.listed[ip]
		if p == nil {
			p = &listPkg{ImportPath: ip, Name: "p", Deps: []string{"syscall"}}
		}
		if got := e.givesSys(p); got != want {
			t.Errorf("%s: %v, want %v", ip, got, want)
		}
	}
	// A command: the last initialized of its binary, unless a test binary
	// links it, of this build or of another.
	for _, c := range []struct {
		name string
		p    listPkg
		want bool
	}{
		{"a command", listPkg{Name: "main", Deps: []string{"errors"}}, true},
		{"a command with tests", listPkg{Name: "main", TestGoFiles: []string{"main_test.go"}}, false},
		{"a command with an external test package", listPkg{Name: "main", XTestGoFiles: []string{"x_test.go"}}, false},
		{"a command with tests in another build", listPkg{Name: "main", IgnoredGoFiles: []string{"main_linux_test.go"}}, false},
		{"a command with a file of another build", listPkg{Name: "main", IgnoredGoFiles: []string{"main_linux.go"}}, true},
		{"a command with tests and syscall", listPkg{ImportPath: "m/direct", Name: "main", TestGoFiles: []string{"main_test.go"}, XTestGoFiles: []string{"x_test.go"}}, true},
		{"a command with tests and syscall in this build", listPkg{ImportPath: "m/tagged", Name: "main", TestGoFiles: []string{"main_test.go"}}, false},
	} {
		if got := e.givesSys(&c.p); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// TestStandardLibraryGivesSys holds the premise of alwaysSys against the
// toolchain: the packages of the standard library that the commands and the
// tests of a module usually get syscall from depend on it in every build
// (a file without a constraint imports it, or a package that does so), and
// the ones without syscall among their dependencies do not.
func TestStandardLibraryGivesSys(t *testing.T) {
	e := newEngine(Config{})
	e.root = t.TempDir()
	want := map[string]bool{"fmt": true, "os": true, "os/exec": true, "time": true, "net/http": true, "io/fs": true, "log": true, "testing": true, "flag": true,
		"strings": false, "errors": false, "sync": false, "bytes": false, "strconv": false, "sort": false, "math": false, "unicode/utf8": false}
	list, err := e.goList(t.Context(), append([]string{"-deps", "-json=ImportPath,Dir,GoFiles,ImportMap,Deps,Standard,Module"}, slices.Sorted(maps.Keys(want))...)...)
	if err != nil {
		t.Skip(err)
	}
	e.listed = map[string]*listPkg{}
	for _, p := range list {
		e.listed[p.ImportPath] = p
	}
	for ip, w := range want {
		p := e.listed[ip]
		if p == nil {
			t.Fatalf("%s is not listed", ip)
		}
		if got := e.alwaysSys(ip); got != w || slices.Contains(p.Deps, "syscall") != w {
			t.Errorf("%s: %v, want %v (syscall among its dependencies: %v)", ip, got, w, slices.Contains(p.Deps, "syscall"))
		}
	}
}

// goTakes says whether the go command takes a Go file of this name as one
// of a package's: not the names that start with "_" or "." (go/build), and
// no ASCII first character but a letter or a digit (cmd/go/internal/load,
// SafeArg).
func goTakes(name string) bool {
	c := name[0]
	return '0' <= c && c <= '9' || 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || c >= 0x80
}

// TestDeclsName: the file of the files' variables sorts before every Go
// file of the directory the go command takes, those the build here leaves
// out too, and is one it takes. Spliced into the first file of the build
// here, the variables were missing from a build for another system, which
// has another first file: a test that built its package for one failed.
func TestDeclsName(t *testing.T) {
	check := func(names []string) (string, error) {
		t.Helper()
		dir := t.TempDir()
		for _, n := range names {
			if err := os.WriteFile(filepath.Join(dir, n), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		got, err := declsName(dir)
		if err != nil {
			return "", err
		}
		if !goTakes(got) || !strings.HasSuffix(got, ".go") || strings.HasSuffix(got, "_test.go") || strings.Contains(got, "_") {
			t.Errorf("%q: %q is not a file of the package in every build", names, got)
		}
		for _, n := range names {
			if strings.HasSuffix(n, ".go") && goTakes(n) && got >= n {
				t.Errorf("%q: %q does not sort before %q", names, got, n)
			}
		}
		return got, nil
	}
	for _, c := range []struct {
		names []string
		want  string // "": no name
	}{
		{[]string{"a.go", "b_test.go"}, "0!gomutator.go"},
		{[]string{"0.go", "00_x.go", "0_a.go", "0-b.go", "1.go", "A.go"}, "0!gomutator.go"},
		{[]string{"0!x.go"}, "0!!gomutator.go"},
		{[]string{"0!!gomutator.go", "0!a_linux.go", "0!b_test.go"}, "0!!!gomutator.go"},
		{[]string{"0!notes.txt", "0!!x.s", "a.go"}, "0!gomutator.go"},          // no Go files
		{[]string{"!x.go", "#y.go", "_0!!z.go", ".0!!w.go"}, "0!gomutator.go"}, // none the go command takes
		{[]string{"0 x.go"}, ""},
		{[]string{"0!\tx.go", "a.go"}, ""},
	} {
		if runtime.GOOS == "windows" && slices.ContainsFunc(c.names, func(s string) bool { return strings.Contains(s, "\t") }) {
			continue
		}
		got, err := check(c.names)
		if got != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%q: %q, %v, want %q", c.names, got, err, c.want)
		}
	}
	// Any names: a name, before all of them, unless one of them leaves no
	// room ("0", any number of "!", then a character before "!").
	r := rand.New(rand.NewPCG(11, 4))
	chars := "0!! #-.9A_az\t\u00e9"
	if runtime.GOOS == "windows" {
		chars = "0!! #-.9A_az\u00e9"
	}
	for range 300 {
		var names []string
		noRoom := false
		for range 1 + r.IntN(4) {
			var b strings.Builder
			for range 1 + r.IntN(4) {
				b.WriteRune([]rune(chars)[r.IntN(len([]rune(chars)))])
			}
			n := b.String() + []string{".go", "_test.go", "_linux.go", ".txt"}[r.IntN(4)]
			names = append(names, n)
			rest := strings.TrimLeft(strings.TrimPrefix(n, "0"), "!")
			noRoom = noRoom || strings.HasSuffix(n, ".go") && n[0] == '0' && rest[0] < '!'
		}
		if _, err := check(names); (err != nil) != noRoom {
			t.Errorf("%q: %v, no room %v", names, err, noRoom)
		}
	}
}
