package engine

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
)

// The tests of this file follow one mutant, a comparison negated, over edits
// that change what its tests see without changing a function they enter: the
// order of initialization, a method set, a package named like a test binary,
// the settings of the workers, the engine itself. At every step the verdict
// is taken three ways (keyCase.step): what the cache answers must be what go
// test says of the mutation written in by hand.

// equalityOnly are the mutators besides the one of comparisons: the runs
// here leave them out, for the time their mutants take.
var equalityOnly = slices.DeleteFunc(slices.Clone(instrument.Mutators), func(m string) bool { return m == "EqualityOperator" })

// keyCase is a module and one mutant of it, decided at every step by go test
// on the mutation written in by hand (A), by a run without a cache (B) and
// by a run on the cache of the steps before (C).
type keyCase struct {
	t        *testing.T
	work     string        // what A copies: the module, or the directory that holds it and a module it replaces a requirement with
	sub      string        // the module in work ("": work itself)
	file     string        // the mutant's file, from the module root
	fn       string        // its function
	old, new string        // the comparison and its mutant
	cache    string        // C's
	cfg      func(*Config) // the options of B and C
	env      []string      // of A's go test
}

// newKeyCase follows x == 0 -> x != 0 of F in file of the module dir.
func newKeyCase(t *testing.T, dir, file string) *keyCase {
	return &keyCase{t: t, work: dir, file: file, fn: "F", old: "x == 0", new: "x != 0", cache: filepath.Join(t.TempDir(), "cache")}
}

// keyWant is what a step expects: the verdict a of all three, or bc of B and
// C where they tell more than go test can (NoCoverage, a survivor not
// infected: reason starts their reason); and with cached, that C answers
// from the cache without starting a process.
type keyWant struct {
	a, bc, reason string
	cached        bool
}

func (k *keyCase) step(name string, w keyWant, patterns ...string) {
	k.t.Helper()
	dir := filepath.Join(k.work, k.sub)
	a := plainGoTestVerdict(k.t, k.work, k.sub, k.file, k.old, k.new, patterns, k.env)
	cfg := func(c *Config) {
		c.Patterns, c.ExcludeMutators = patterns, equalityOnly
		if k.cfg != nil {
			k.cfg(c)
		}
	}
	// C first: B has a cache of its own, and cannot bring C's up to date.
	cRes := run(k.t, dir, func(c *Config) { cfg(c); c.CacheDir = k.cache })
	bRes := run(k.t, dir, func(c *Config) { cfg(c); c.NoCache, c.CacheDir = true, k.t.TempDir() })
	b, c := find(k.t, bRes, k.fn, "EqualityOperator", k.new), find(k.t, cRes, k.fn, "EqualityOperator", k.new)
	bc := cmp.Or(w.bc, w.a)
	if a != w.a || b.Status != bc || c.Status != bc || !strings.HasPrefix(b.Reason, w.reason) || c.Reason != b.Reason {
		k.t.Errorf("%s: go test %s, without a cache %s (%q), on the cache %s (%q); want %s, and %s (%q) of both runs",
			name, a, b.Status, b.Reason, c.Status, c.Reason, w.a, bc, w.reason)
	}
	if w.cached && (!c.Reused || cRes.Processes != 0) {
		k.t.Errorf("%s: on the cache: reused %v, %d processes; want the verdict of the cache and no process", name, c.Reused, cRes.Processes)
	}
}

// writeModule writes files (by their paths from root) under root.
func writeModule(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, src := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// goModOf returns the go.mod of testdata/shop for the module path.
func goModOf(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile("../../testdata/shop/go.mod")
	if err != nil {
		t.Fatal(err)
	}
	return strings.Replace(string(b), "example.com/shop", path, 1)
}

// bridgeModule returns a module whose package p (F, and a test file of its
// own) is tested from outside by TestF, of the body given, which sees
// package bridge too. bridge, where it imports p, is built for the test
// binary a second time (bridge [p.test]). files are bridge's, and what
// replaces a file of p.
func bridgeModule(t *testing.T, body string, files map[string]string) string {
	t.Helper()
	all := map[string]string{
		"p/x.go":        "package p\n\nfunc F(x int) bool { return x == 0 }\n\ntype Marker struct{}\n",
		"p/int_test.go": "package p\n\nconst internal = 1\n",
		"p/x_test.go": `package p_test

import (
	"testing"

	"example.com/m/bridge"
	"example.com/m/p"
)

// ready reports whether v has the method Ready(), or is a func() bool.
func ready(v any) bool {
	switch v.(type) {
	case interface{ Ready() }, func() bool:
		return true
	}
	return false
}

func TestF(t *testing.T) {
	` + body + `
}
`,
	}
	maps.Copy(all, files)
	return module(t, all)
}

// TestInitOrderCounts: an edit of a function that nothing calls can change
// the order in which the package's variables are initialized (the order
// follows what the initializers refer to, through the bodies of the functions
// they name), and so the state a test finds, with every function a test
// entered as it was; and one more init changes it with no body edited at all.
// The verdicts of before are not reused then. Edits of such functions that
// leave the order alone change nothing a test sees: nothing runs for them
// (Codex review 22, finding 9).
func TestInitOrderCounts(t *testing.T) {
	endToEnd(t)
	const head = "package bridge\n\nvar Seen string\n\nfunc add(s string) int { Seen += s; return 0 }\n\n"
	// As head, of a package built twice (it imports p).
	const headP = "package bridge\n\nimport \"example.com/m/p\"\n\ntype Marker = p.Marker\n\nvar Seen string\n\nfunc add(s string) int { Seen += s; return 0 }\n\n"
	const leaf = "package bridge\n\nfunc latent() int { return deeper() }\n\nfunc deeper() int { return 0 }\n\nfunc tagB() string { return \"B\" }\n"
	for _, tc := range []struct {
		name     string
		files    map[string]string // of package bridge
		seen     string            // bridge.Seen before the edit
		file     string            // the file edited
		old, new string            // the edit
		same     bool              // the edit leaves what a test sees as it was
	}{
		{
			name: "uncalled function names a later variable",
			files: map[string]string{"bridge/bridge.go": head + `var A = func() int { _ = latent; return add("A") }()

var B = add("B")

func latent() int { return 0 }
`},
			seen: "AB", file: "bridge/bridge.go", old: "func latent() int { return 0 }", new: "func latent() int { return B }",
		},
		{
			name: "method expression",
			files: map[string]string{"bridge/bridge.go": head + `type T struct{}

func (T) latent() int { return 0 }

var A = func() int { _ = T.latent; return add("A") }()

var B = add("B")
`},
			seen: "AB", file: "bridge/bridge.go", old: "func (T) latent() int { return 0 }", new: "func (T) latent() int { return B }",
		},
		{
			name: "through a function of another file",
			files: map[string]string{"bridge/bridge.go": headP + `var A = func() int { _ = latent; return add("A") }()

var B = add(tagB())
`, "bridge/z.go": leaf},
			seen: "AB", file: "bridge/z.go", old: "func deeper() int { return 0 }", new: "func deeper() int { return B }",
		},
		{
			name:  "second init",
			files: map[string]string{"bridge/bridge.go": "package bridge\n\nvar Seen string\n\nfunc init() { Seen += \"A\" }\n"},
			seen:  "A", file: "bridge/bridge.go", old: "func init() { Seen += \"A\" }\n", new: "func init() { Seen += \"A\" }\n\nfunc init() { Seen += \"B\" }\n",
		},
		{
			name: "uncalled function, order kept",
			files: map[string]string{"bridge/bridge.go": head + `var A = add("A")

var B = add("B")

func unused() int { return 7 }
`},
			seen: "AB", file: "bridge/bridge.go", old: "return 7", new: "return 8", same: true,
		},
		{
			name: "function an initializer names, order kept",
			files: map[string]string{"bridge/bridge.go": headP + `var A = func() int { _ = latent; return add("A") }()

var B = add(tagB())
`, "bridge/z.go": leaf},
			seen: "AB", file: "bridge/z.go", old: "func deeper() int { return 0 }", new: "func deeper() int { return 1 }", same: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := bridgeModule(t, fmt.Sprintf("if p.F(1) && bridge.Seen == %q {\n\t\tt.Fatal(\"state\", bridge.Seen)\n\t}", tc.seen), tc.files)
			k := newKeyCase(t, dir, "p/x.go")
			k.step("first", keyWant{a: Killed})
			k.step("again", keyWant{a: Killed, cached: true})
			edit(t, filepath.Join(dir, tc.file), tc.old, tc.new)
			if tc.same {
				k.step("edited", keyWant{a: Killed, cached: true})
			} else {
				k.step("edited", keyWant{a: Survived})
			}
			edit(t, filepath.Join(dir, tc.file), tc.new, tc.old)
			k.step("restored", keyWant{a: Killed, cached: tc.same})
		})
	}
}

// TestInitOrderWithTestFiles: a package's own test binary builds it with its
// test files, and what one of them declares changes what the package's
// other files refer to: a method (the selector was the embedded type's), a
// name of the universe (len was the built-in). An edit of a function no
// test enters changes the order of initialization there alone, with the
// order of the package as every other binary has it, of its files without
// the tests', as it was: the verdicts of before are not reused (Codex review
// 23, finding 2). An edit that keeps the order there too starts nothing.
func TestInitOrderWithTestFiles(t *testing.T) {
	endToEnd(t)
	const src = `package p

var Order string

func note(v string) int { Order += v; return 0 }

type Inner struct{}

func (Inner) Load() int { return 0 }

type T struct{ Inner }

func F(x int) bool { return x == 0 }

func latent() int { return 0 }
`
	const test = `package p

import "testing"

var A = func() int { _ = latent; return note("A") }()

var B = note("B")

func TestF(t *testing.T) {
	if F(1) && Order == "AB" {
		t.Fatal("mutant", Order)
	}
}
`
	const method, builtin = "\nfunc (T) Load() int { return B }\n", "\nfunc len(s string) int { return B }\n"
	const latent = "func latent() int { return 0 }"
	for _, tc := range []struct {
		name     string
		src      string // p/p.go
		decl     string // what the test file declares besides
		file     string // the file edited
		old, new string // the edit
		same     bool   // the edit leaves what a test sees as it was
	}{
		{name: "a method of a test file", src: src, decl: method, file: "p/p.go", old: latent, new: "func latent() int { return T{}.Load() }"},
		{name: "a name of the universe a test file declares", src: src, decl: builtin, file: "p/p.go", old: latent, new: `func latent() int { return len("") }`},
		{name: "the method called, the order kept", src: strings.Replace(src, "type T struct{ Inner }", "type T struct{ Inner }\n\ntype U struct{ Inner }", 1), decl: method, file: "p/p.go", old: latent, new: "func latent() int { return U{}.Load() }", same: true},
		{name: "the built-in called, the order kept", src: src, decl: method, file: "p/p.go", old: latent, new: `func latent() int { return len("") }`, same: true},
		// The test file's side: its tests are of the file.
		{name: "the test file's method", src: strings.Replace(src, latent, "func latent() int { return T{}.Load() }", 1), decl: "\nfunc (T) Load() int { return 0 }\n", file: "p/p_test.go", old: "func (T) Load() int { return 0 }", new: "func (T) Load() int { return B }"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := module(t, map[string]string{"p/p.go": tc.src, "p/p_test.go": test + tc.decl})
			k := newKeyCase(t, dir, "p/p.go")
			k.step("first", keyWant{a: Killed})
			k.step("again", keyWant{a: Killed, cached: true})
			edit(t, filepath.Join(dir, tc.file), tc.old, tc.new)
			if tc.same {
				k.step("edited", keyWant{a: Killed, cached: true})
			} else {
				k.step("edited", keyWant{a: Survived})
			}
			edit(t, filepath.Join(dir, tc.file), tc.new, tc.old)
			k.step("restored", keyWant{a: Killed, cached: tc.same})
		})
	}
	// The order with the test files is of the test files of now: a test
	// file declares the method (the order changes, and its tests run for
	// the file's sake), then the function is edited back to the order of
	// the first run, which is not the order of the run before.
	t.Run("the test files of the run before", func(t *testing.T) {
		t.Parallel()
		dir := module(t, map[string]string{"p/p.go": strings.Replace(src, latent, "func latent() int { return T{}.Load() }", 1), "p/p_test.go": test})
		k := newKeyCase(t, dir, "p/p.go")
		k.step("first", keyWant{a: Killed})
		edit(t, filepath.Join(dir, "p/p_test.go"), "var B = note(\"B\")\n", "var B = note(\"B\")\n"+method)
		k.step("the method declared", keyWant{a: Survived})
		edit(t, filepath.Join(dir, "p/p.go"), "func latent() int { return T{}.Load() }", latent)
		k.step("the function edited", keyWant{a: Killed})
	})
}

// TestMethodSetCounts: what a test tells of a package without entering a
// function of it, the methods of a type (a type assertion to an interface)
// and the type of a function value, is in its fingerprint, for a package
// built twice for the test binary too: an edit of a method's receiver, name
// or parameters, a method removed or added, a function's result are not
// answered from the cache, whatever of the cache is left (the snapshot
// alone), whichever packages the run before was given, with --since, and
// where the verdict of before was no coverage or not infected (Codex review
// 22, finding 1).
func TestMethodSetCounts(t *testing.T) {
	endToEnd(t)
	const head = "package bridge\n\nimport \"example.com/m/p\"\n\ntype Marker = p.Marker\n\ntype T struct{}\n\ntype Outer struct{ T }\n\n"
	const method = "func (T) Ready() {}\n"
	const pointer = "func (*T) Ready() {}\n"
	const bridge = "bridge/bridge.go"
	fails := func(v string) string { return "if p.F(1) && ready(" + v + ") {\n\t\tt.Fatal(\"ready\")\n\t}" }
	put := func(t *testing.T, dir, src string) {
		t.Helper()
		writeModule(t, dir, map[string]string{bridge: src})
	}
	for _, tc := range []struct {
		name, value, before, after string
	}{
		{"receiver", "bridge.T{}", method, pointer},
		{"name", "bridge.T{}", method, "func (T) Steady() {}\n"},
		{"parameters", "bridge.T{}", method, "func (T) Ready(int) {}\n"},
		{"removed", "bridge.T{}", method, ""},
		{"receiver of an embedded type", "bridge.Outer{}", method, pointer},
		{"result of a function", "bridge.Probe", "func Probe() bool { return true }\n", "func Probe() int { return 1 }\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := bridgeModule(t, fails(tc.value), map[string]string{bridge: head + tc.before})
			k := newKeyCase(t, dir, "p/x.go")
			k.step("first", keyWant{a: Killed})
			put(t, dir, head+tc.after)
			k.step("edited", keyWant{a: Survived})
			put(t, dir, head+tc.before)
			k.step("restored", keyWant{a: Killed})
		})
	}
	t.Run("packages narrowed, then all", func(t *testing.T) {
		t.Parallel()
		dir := bridgeModule(t, fails("bridge.T{}"), map[string]string{bridge: head + method})
		k := newKeyCase(t, dir, "p/x.go")
		k.step("first", keyWant{a: Killed})
		put(t, dir, head+pointer)
		k.step("edited, p alone", keyWant{a: Survived}, "./p") // bridge not instrumented: its files count whole
		k.step("edited, all", keyWant{a: Survived})
		put(t, dir, head+method)
		k.step("restored", keyWant{a: Killed})
	})
	t.Run("snapshot alone", func(t *testing.T) {
		t.Parallel()
		dir := bridgeModule(t, fails("bridge.T{}"), map[string]string{bridge: head + method})
		k := newKeyCase(t, dir, "p/x.go")
		k.step("first", keyWant{a: Killed})
		// What a CI cache restores: the snapshot, without the overlay and the binaries.
		snap, err := os.ReadFile(filepath.Join(k.cache, "snapshot.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(k.cache); err != nil {
			t.Fatal(err)
		}
		writeModule(t, k.cache, map[string]string{"snapshot.json": string(snap)})
		put(t, dir, head+pointer)
		k.step("edited", keyWant{a: Survived})
		put(t, dir, head+method)
		k.step("restored", keyWant{a: Killed})
	})
	t.Run("since", func(t *testing.T) {
		t.Parallel()
		dir := bridgeModule(t, fails("bridge.T{}"), map[string]string{bridge: head + method,
			"p/x.go": "package p\n\nfunc F(x int) bool { return x < 0 }\n\ntype Marker struct{}\n"})
		edit(t, filepath.Join(dir, "p/x.go"), "x < 0", "x == 0") // F's line: changed since HEAD
		k := newKeyCase(t, dir, "p/x.go")
		k.cfg = func(c *Config) { c.Since = "HEAD" }
		k.step("first", keyWant{a: Killed})
		put(t, dir, head+pointer)
		k.step("edited", keyWant{a: Survived})
		put(t, dir, head+method)
		k.step("restored", keyWant{a: Killed})
	})
	// The coverage of before said that no test reaches the mutant: the method
	// added, one does.
	t.Run("no coverage", func(t *testing.T) {
		t.Parallel()
		dir := bridgeModule(t, "if ready(bridge.T{}) && p.F(1) {\n\t\tt.Fatal(\"ready\")\n\t}", map[string]string{bridge: head})
		k := newKeyCase(t, dir, "p/x.go")
		k.step("first", keyWant{a: Survived, bc: NoCoverage})
		put(t, dir, head+method)
		k.step("added", keyWant{a: Killed})
		put(t, dir, head)
		k.step("removed", keyWant{a: Survived, bc: NoCoverage})
	})
	// It said that no test reaches the mutant with a value it changes.
	t.Run("not infected", func(t *testing.T) {
		t.Parallel()
		dir := bridgeModule(t, "x := 1\n\tif ready(bridge.T{}) {\n\t\tx = 0\n\t}\n\tif p.F(x) {\n\t\tt.Fatal(\"edge\")\n\t}", map[string]string{bridge: head,
			"p/x.go": "package p\n\nfunc F(x int) bool { return x < 0 }\n\ntype Marker struct{}\n"})
		k := newKeyCase(t, dir, "p/x.go")
		k.old, k.new = "x < 0", "x <= 0"
		k.step("first", keyWant{a: Survived, reason: ReasonNotInfected})
		put(t, dir, head+method)
		k.step("added", keyWant{a: Killed})
		put(t, dir, head)
		k.step("removed", keyWant{a: Survived, reason: ReasonNotInfected})
	})
}

// TestPackagesNamedDotTest: a package whose import path ends in .test (the
// directory a.test beside a, the root of the module sample.test, a library
// of another module) is a package like any other, mutated, and hashed where
// the tests link it: go list -test names the main package it generates for a
// test binary "<package>.test" too, and those rows are told from the
// package's by what they hold (listPkg.testMain), not by the name (Codex
// review 22, finding 2).
func TestPackagesNamedDotTest(t *testing.T) {
	endToEnd(t)
	src := map[string]string{
		"rules": "package rules\n\nfunc F(x int) bool { return x == 0 }\n",
		"main":  "package main\n\nfunc F(x int) bool { return x == 0 }\n\nfunc main() {}\n",
	}
	touch := func(pkg string) string {
		return "package " + pkg + "\n\nimport \"testing\"\n\nfunc TestTouch(t *testing.T) { _ = F(0) }\n"
	}
	for _, pkg := range []string{"rules", "main"} {
		t.Run("a.test beside a, package "+pkg, func(t *testing.T) {
			t.Parallel()
			dir := module(t, map[string]string{
				"a.test/x.go":      src[pkg],
				"a.test/x_test.go": touch(pkg),
				"a/other.go":       "package a\n\nfunc H(x int) bool { return x == 0 }\n",
				"a/other_test.go":  "package a\n\nimport \"testing\"\n\nfunc TestH(t *testing.T) {\n\tif !H(0) {\n\t\tt.Fatal(\"killed\")\n\t}\n}\n",
			})
			newKeyCase(t, dir, "a.test/x.go").step("a.test", keyWant{a: Survived})
			h := newKeyCase(t, dir, "a/other.go")
			h.fn = "H"
			h.step("a", keyWant{a: Killed})
		})
		t.Run("root of the module sample.test, package "+pkg, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeModule(t, dir, map[string]string{"go.mod": goModOf(t, "sample.test"), "x.go": src[pkg], "x_test.go": touch(pkg)})
			newKeyCase(t, dir, "x.go").step("root", keyWant{a: Survived})
		})
	}
	t.Run("library of another module", func(t *testing.T) {
		t.Parallel()
		work := t.TempDir()
		writeModule(t, work, map[string]string{
			"m/go.mod":     goModOf(t, "example.com/m") + "\nrequire example.org/rules.test v0.0.0\n\nreplace example.org/rules.test => ../lib\n",
			"m/x.go":       "package p\n\nfunc F(x int) bool { return x == 0 }\n",
			"m/x_test.go":  "package p\n\nimport (\n\t\"testing\"\n\n\trules \"example.org/rules.test\"\n)\n\nfunc TestF(t *testing.T) {\n\tif F(1) && rules.Ready() {\n\t\tt.Fatal(\"ready\")\n\t}\n}\n",
			"lib/go.mod":   goModOf(t, "example.org/rules.test"),
			"lib/rules.go": "package rules\n\nfunc Ready() bool { return true }\n",
		})
		k := newKeyCase(t, work, "x.go")
		k.sub = "m"
		k.step("first", keyWant{a: Killed})
		edit(t, filepath.Join(work, "lib/rules.go"), "return true", "return false")
		k.step("edited", keyWant{a: Survived})
		edit(t, filepath.Join(work, "lib/rules.go"), "return false", "return true")
		k.step("restored", keyWant{a: Killed})
	})
}

// TestReadPackagesNamedDotTest: the rows of go list -deps -test (go 1.27.4's,
// with the directories shortened) for packages whose import path ends in
// .test. The package a.test is listed beside the main package generated for
// a's tests, of the same import path: both are kept for what they are, the
// first a package to mutate, the second the list of what a's test binary
// links.
func TestReadPackagesNamedDotTest(t *testing.T) {
	sample := &listModule{Path: "example.org/sample", Main: true}
	root := &listModule{Path: "sample.test", Main: true}
	rules := &listModule{Path: "example.org/rules.test", Version: "v0.0.0", Replace: &listModule{Path: "../lib", Dir: "/lib"}}
	const a, dot = "example.org/sample/a", "example.org/sample/a.test"
	for _, tc := range []struct {
		name      string
		module    string
		list      []*listPkg
		pkgs      []string // import path, mutated, tested
		testDeps  string
		localDeps []string
	}{
		{
			name: "a.test beside a", module: "example.org/sample",
			list: []*listPkg{
				{ImportPath: a, Name: "a", Dir: "/m/a", GoFiles: []string{"other.go"}, TestGoFiles: []string{"other_test.go"}, Module: sample},
				{ImportPath: dot, Name: "main", Dir: "/m/a.test", GoFiles: []string{"x.go"}, TestGoFiles: []string{"x_test.go"}, Module: sample},
				{ImportPath: a + " [" + a + ".test]", Name: "a", Dir: "/m/a", GoFiles: []string{"other.go", "other_test.go"}, TestGoFiles: []string{"other_test.go"}, ForTest: a, Module: sample},
				testMainRow(a, "/m/a", sample, a+" ["+a+".test]"),
				{ImportPath: dot + " [" + dot + ".test]", Name: "main", Dir: "/m/a.test", GoFiles: []string{"x.go", "x_test.go"}, TestGoFiles: []string{"x_test.go"}, ForTest: dot, Module: sample},
				testMainRow(dot, "/m/a.test", sample, dot+" ["+dot+".test]"),
			},
			pkgs:     []string{a + " true true", dot + " true true"},
			testDeps: "map[" + a + ":[" + a + " [" + a + ".test]] " + dot + ":[" + dot + " [" + dot + ".test]]]",
		},
		{
			name: "root of the module sample.test", module: "sample.test",
			list: []*listPkg{
				{ImportPath: "sample.test", Name: "rules", Dir: "/r", GoFiles: []string{"x.go"}, TestGoFiles: []string{"x_test.go"}, Module: root},
				{ImportPath: "sample.test [sample.test.test]", Name: "rules", Dir: "/r", GoFiles: []string{"x.go", "x_test.go"}, TestGoFiles: []string{"x_test.go"}, ForTest: "sample.test", Module: root},
				testMainRow("sample.test", "/r", root, "sample.test [sample.test.test]"),
			},
			pkgs:     []string{"sample.test true true"},
			testDeps: "map[sample.test:[sample.test [sample.test.test]]]",
		},
		{
			name: "root of the module sample.test, package main", module: "sample.test",
			list: []*listPkg{
				{ImportPath: "sample.test", Name: "main", Dir: "/r", GoFiles: []string{"x.go"}, TestGoFiles: []string{"x_test.go"}, Module: root},
				{ImportPath: "sample.test [sample.test.test]", Name: "main", Dir: "/r", GoFiles: []string{"x.go", "x_test.go"}, TestGoFiles: []string{"x_test.go"}, ForTest: "sample.test", Module: root},
				testMainRow("sample.test", "/r", root, "sample.test [sample.test.test]"),
			},
			pkgs:     []string{"sample.test true true"},
			testDeps: "map[sample.test:[sample.test [sample.test.test]]]",
		},
		{
			name: "library of another module", module: "example.org/sample",
			list: []*listPkg{
				{ImportPath: "example.org/sample", Name: "p", Dir: "/m", GoFiles: []string{"x.go"}, TestGoFiles: []string{"x_test.go"}, Module: sample},
				{ImportPath: "example.org/rules.test", Name: "rules", Dir: "/lib", GoFiles: []string{"rules.go"}, TestGoFiles: []string{"rules_test.go"}, DepOnly: true, Module: rules},
				{ImportPath: "example.org/sample [example.org/sample.test]", Name: "p", Dir: "/m", GoFiles: []string{"x.go", "x_test.go"}, TestGoFiles: []string{"x_test.go"}, Deps: []string{"example.org/rules.test"}, ForTest: "example.org/sample", Module: sample},
				testMainRow("example.org/sample", "/m", sample, "example.org/rules.test", "example.org/sample [example.org/sample.test]"),
			},
			pkgs:      []string{"example.org/sample true true"},
			testDeps:  "map[example.org/sample:[example.org/rules.test example.org/sample [example.org/sample.test]]]",
			localDeps: []string{"example.org/rules.test"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &engine{modPath: tc.module}
			if err := e.readPackages(tc.list); err != nil {
				t.Fatal(err)
			}
			var pkgs, local []string
			for _, ip := range e.order {
				pkgs = append(pkgs, fmt.Sprintf("%s %v %v", ip, e.pkgs[ip].target, e.pkgs[ip].tested()))
			}
			for _, p := range e.localDeps {
				local = append(local, p.ImportPath)
			}
			if !slices.Equal(pkgs, tc.pkgs) {
				t.Errorf("packages %q, want %q", pkgs, tc.pkgs)
			}
			if got := fmt.Sprint(e.testDeps); got != tc.testDeps {
				t.Errorf("test binaries' packages %s, want %s", got, tc.testDeps)
			}
			if !slices.Equal(local, tc.localDeps) {
				t.Errorf("packages of other modules to hash %q, want %q", local, tc.localDeps)
			}
		})
	}
}

// TestWorkerMarkApart: the mark of GOFLAGS that differ by worker, set for
// several workers, is a field of its own in the cache key. Run after the
// last worker variable, it made of -j 2 with MODE= the key of -j 1 with
// MODE=multi-worker-goflags, and each answered with the verdicts of the
// other, whichever came first (Codex review 22, finding 3).
func TestWorkerMarkApart(t *testing.T) {
	endToEnd(t)
	type use struct {
		jobs int
		mode string
		want string
	}
	several, one := use{2, "", Survived}, use{1, "multi-worker-goflags", Killed}
	for name, uses := range map[string][]use{
		"several workers first": {several, one, several},
		"one worker first":      {one, several, one},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := module(t, map[string]string{
				"x.go":      "package p\n\nfunc F(x int) bool { return x == 0 }\n",
				"x_test.go": "package p\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestF(t *testing.T) {\n\tif F(1) && os.Getenv(\"MODE\") != \"\" {\n\t\tt.Fatal(\"mode\")\n\t}\n}\n",
			})
			k := newKeyCase(t, dir, "x.go")
			for i, u := range uses {
				k.env = []string{"MODE=" + u.mode}
				k.cfg = func(c *Config) {
					c.Jobs, c.WorkerEnv = u.jobs, []string{"GOFLAGS=-tags=slot{worker}", "MODE=" + u.mode}
				}
				k.step(fmt.Sprintf("step %d, -j %d", i, u.jobs), keyWant{a: u.want})
			}
		})
	}
}

// rev27Tree is the module testdata/rev27/snapshot.json was written for.
var rev27Tree = map[string]string{
	"go.mod":           "module example.com/m\n\ngo 1.27\n",
	"bridge/bridge.go": "package bridge\n\ntype T struct{}\n\nfunc (*T) Ready() {}\n",
	"p/x.go":           "package p\n\nfunc F(x int) bool { return x == 0 }\n",
	"p/x_test.go":      "package p\n\nimport (\n\t\"testing\"\n\n\t\"example.com/m/bridge\"\n)\n\nfunc TestF(t *testing.T) {\n\t_, ok := any(bridge.T{}).(interface{ Ready() })\n\tif F(1) && ok {\n\t\tt.Fatal(\"ready\")\n\t}\n}\n",
}

// TestSnapshotOfRev27: the first run of this engine on a cache of the engine
// before (cacheRev 27) takes none of its verdicts. testdata/rev27 holds a
// snapshot that engine (commit e1e374f) wrote: of rev27Tree run with Ready a
// method of T (the mutant killed), then run again with Ready moved to *T,
// which it answered from its cache without a process, Killed still (finding
// 1). Left alone in a cache directory (what a CI cache restores), it answers
// a run of the same inputs in its environment that way again. Its
// environment is its machine's (the Go version, GOROOT, GOMAXPROCS, ...): the
// test gives it the key the engine of cacheRev 27 makes of this one (env27),
// with its inputs hashed again for that key. The control gives it the key of
// this engine instead, and the run is answered from it, wrongly: the other
// key alone keeps the snapshot out.
func TestSnapshotOfRev27(t *testing.T) {
	endToEnd(t)
	const artifact = "testdata/rev27/snapshot.json"
	dir := t.TempDir()
	writeModule(t, dir, rev27Tree)
	if a := plainGoTestVerdict(t, dir, "", "p/x.go", "x == 0", "x != 0", nil, nil); a != Survived {
		t.Fatalf("go test with the mutation written in: %s, want %s", a, Survived)
	}
	// env27 is the cache key of e's run as the engine of cacheRev 27 made it
	// (envHash then): its revision first, and the mark of several workers run
	// after the worker variables, of which this run has none.
	env27 := func(e *engine) string {
		h := sha256.New()
		for _, s := range []string{"27", e.goVersion, runtime.GOOS, runtime.GOARCH, strings.Join(e.buildEnv, "\x00"), e.cfg.Tags, e.cfg.CacheKey, "", strconv.Itoa(e.cfg.TestCPU)} {
			h.Write([]byte(s))
			h.Write([]byte{0})
		}
		h.Write([]byte(goModHeader([]byte(rev27Tree["go.mod"]))))
		h.Write([]byte{0, 0}) // no go.work
		return hex.EncodeToString(h.Sum(nil)[:8])
	}
	// adopt returns a cache directory that holds the snapshot alone, as
	// written in the environment of the key that env gives.
	adopt := func(env func(*engine) string) string {
		t.Helper()
		cache := filepath.Join(t.TempDir(), "cache")
		e := newEngine(Config{Dir: dir, CacheDir: cache, Jobs: 4})
		defer func() { _ = e.cacheLock.Close() }()
		if err := e.discover(context.Background()); err != nil {
			t.Fatal(err)
		}
		s := loadSnapshot(artifact)
		writtenEnv, writtenInputs := s.Env, s.Inputs
		s.Env = env(e)
		e.envHash, e.snap = s.Env, s // the inputs hash the key, and what the snapshot's binaries read
		inputs, err := e.hashInputs()
		if err != nil {
			t.Fatal(err)
		}
		if s.Env == writtenEnv && inputs != writtenInputs {
			t.Errorf("in the environment of the snapshot, its inputs hash to %s; written %s", inputs, writtenInputs)
		}
		s.Inputs = inputs
		if err := s.save(filepath.Join(cache, "snapshot.json")); err != nil {
			t.Fatal(err)
		}
		return cache
	}

	res := run(t, dir, func(c *Config) { c.CacheDir = adopt(env27) })
	m := find(t, res, "F", "EqualityOperator", "x != 0")
	if st := loadSnapshot(artifact).Mutants[m.Key]; st == nil || st.Status != Killed {
		t.Fatalf("%s holds no verdict %s of the mutant %s: %+v", artifact, Killed, m.Key, st)
	}
	if m.Status != Survived || m.Reused || res.Processes == 0 {
		t.Errorf("on the snapshot of cacheRev 27: %s, reused %v, %d processes; want %s from runs of this engine", m.Status, m.Reused, res.Processes, Survived)
	}
	res = run(t, dir, func(c *Config) { c.CacheDir = adopt(func(e *engine) string { return e.envHash }) })
	if m := find(t, res, "F", "EqualityOperator", "x != 0"); m.Status != Killed || res.Processes != 0 {
		t.Errorf("control, the snapshot under this engine's key: %s, %d processes; want its verdict %s without a process", m.Status, res.Processes, Killed)
	}
}
