package engine

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseGoMod(t *testing.T) {
	for _, c := range []struct{ src, mod, goVersion string }{
		{"module example.com/m\n\ngo 1.27\n", "example.com/m", "1.27"},
		{"module \"example.com/m\" // quoted\ngo 1.27.1\ntoolchain go1.27.2\n", "example.com/m", "1.27.1"},
		{"module\ngo\n", "", ""},
		{"go 1.27\nrequire (\n\tx.org/y v1.0.0\n)\ngodebug (\n\tdefault=go1.21\n)\n", "", "1.27"},
		{"", "", ""},
	} {
		mod, goVersion := parseGoMod([]byte(c.src))
		if mod != c.mod || goVersion != c.goVersion {
			t.Errorf("%q: %q %q, want %q %q", c.src, mod, goVersion, c.mod, c.goVersion)
		}
	}
}

// testMainRow is the row go list -deps -test gives for the main package go
// test generates for the test binary of package ip in dir: named ip.test, a
// package main in the package's directory, its one file the _testmain.go
// written into the build cache, an absolute path (the shape of go 1.27.4's
// output: cmd/go/internal/list puts the cache's file in GoFiles[0]).
func testMainRow(ip, dir string, mod *listModule, deps ...string) *listPkg {
	gen, err := filepath.Abs("/gocache/4e/4e7c0e6d3e9baedf0c902a9e0792ef7b2ced87e4e56b0694c796f347cf9120c6-d")
	if err != nil {
		panic(err)
	}
	return &listPkg{ImportPath: ip + ".test", Name: "main", Dir: dir, GoFiles: []string{gen}, Deps: deps, Module: mod}
}

// TestReadPackages: which packages of go list's output are mutated, probed
// or tested, and what else is kept of it.
func TestReadPackages(t *testing.T) {
	main := &listModule{Path: "m", Main: true}
	y := &listModule{Path: "x.org/y", Version: "v1.0.0"}
	z := &listModule{Path: "x.org/z", Version: "v1.0.0", Replace: &listModule{Path: "../z"}}
	list := []*listPkg{
		{ImportPath: "m/b", Dir: "/m/b", GoFiles: []string{"b.go"}, TestGoFiles: []string{"b_test.go"}, Module: main},
		{ImportPath: "m/a", Dir: "/m/a", GoFiles: []string{"a.go"}, XTestGoFiles: []string{"x_test.go"}, Module: main},
		{ImportPath: "m/a", Dir: "/m/a", Module: main}, // listed once more: the first counts
		{ImportPath: "m/a [m/a.test]", Dir: "/m/a", GoFiles: []string{"a.go"}, ForTest: "m/a", Module: main},
		testMainRow("m/a", "/m/a", main, "m/a", "m/dep [m/a.test]", "x.org/y"),
		{ImportPath: "m/a_test [m/a.test]", ForTest: "m/a", Module: main},
		{ImportPath: "m/dep", Dir: "/m/dep", GoFiles: []string{"dep.go"}, DepOnly: true, Module: main},
		{ImportPath: "m/cgo", Dir: "/m/cgo", GoFiles: []string{"c.go"}, CgoFiles: []string{"cgo.go"}, TestGoFiles: []string{"c_test.go"}, Module: main},
		testMainRow("m/cgo", "/m/cgo", main, "m/cgo", "m/dep"),
		{ImportPath: "m/embeds", Dir: "/m/embeds", GoFiles: []string{"e.go"}, EmbedFiles: []string{"../gen/gen.go"}, Module: main},
		{ImportPath: "m/gen", Dir: "/m/gen", GoFiles: []string{"gen.go"}, TestGoFiles: []string{"gen_test.go"}, Module: main},
		testMainRow("m/gen", "/m/gen", main, "m/gen", "m/b [m/gen.test]"),
		{ImportPath: "m/tembeds", Dir: "/m/tembeds", GoFiles: []string{"t.go"}, TestEmbedFiles: []string{"t.go"}, Module: main},
		{ImportPath: "m/xembeds", Dir: "/m/xembeds", GoFiles: []string{"x.go"}, XTestEmbedFiles: []string{"x.go"}, Module: main},
		{ImportPath: "m/shared", Dir: "/m/shared", GoFiles: []string{"s.go"}, Module: main},
		{ImportPath: "m/broken", Dir: "/m/broken", GoFiles: []string{"broken.go"}, DepOnly: true, Module: main, Error: &struct{ Err string }{"syntax error"}},
		{ImportPath: "m/broken [m/a.test]", ForTest: "m/a", Module: main, Error: &struct{ Err string }{"syntax error"}},
		{ImportPath: "m/empty", Dir: "/m/empty", Module: main},
		testMainRow("m/probed", "/m/probed", main, "m/probed"),
		{ImportPath: "m/probed", Dir: "/m/probed", GoFiles: []string{"p.go"}, TestGoFiles: []string{"p_test.go"}, Module: main},
		{ImportPath: "x.org/y", Dir: "/mod/y", GoFiles: []string{"y.go"}, Module: y},
		{ImportPath: "x.org/z", Dir: "/z", GoFiles: []string{"z.go"}, Module: z},
		{ImportPath: "x.org/z [m/a.test]", ForTest: "m/a", Module: z},
		{ImportPath: "fmt", Standard: true},
	}
	e := &engine{modPath: "m", cfg: Config{SerialOn: []string{"./shared", "./probed"}}}
	if err := e.readPackages(list); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, ip := range e.order {
		d := e.pkgs[ip]
		got = append(got, fmt.Sprintf("%s target=%v probe=%v shared=%v mutantless=%v tested=%v", ip, d.target, d.probeOnly, d.shared, d.mutantless, d.tested()))
	}
	want := []string{
		"m/a target=true probe=false shared=false mutantless=false tested=true",
		"m/b target=true probe=false shared=false mutantless=false tested=true",
		"m/broken target=false probe=false shared=false mutantless=true tested=false",
		"m/cgo target=false probe=false shared=false mutantless=true tested=false",
		"m/dep target=true probe=true shared=false mutantless=true tested=false",
		"m/embeds target=true probe=false shared=false mutantless=false tested=false",
		"m/empty target=false probe=false shared=false mutantless=true tested=false",
		"m/gen target=false probe=false shared=false mutantless=false tested=true",
		"m/probed target=true probe=true shared=true mutantless=true tested=false",
		"m/shared target=true probe=true shared=true mutantless=true tested=false",
		"m/tembeds target=false probe=false shared=false mutantless=true tested=false",
		"m/xembeds target=false probe=false shared=false mutantless=true tested=false",
	}
	if g, w := strings.Join(got, "\n"), strings.Join(want, "\n"); g != w {
		t.Errorf("packages:\n%s\nwant:\n%s", g, w)
	}
	if fmt.Sprint(e.modOf) != "map[x.org/y:x.org/y@v1.0.0 x.org/z:x.org/z@v1.0.0=>../z@ x.org/z [m/a.test]:x.org/z@v1.0.0=>../z@]" {
		t.Errorf("modules %v", e.modOf)
	}
	if fmt.Sprint(e.testDeps) != "map[m/a:[m/a m/dep [m/a.test] x.org/y] m/cgo:[m/cgo m/dep] m/gen:[m/gen m/b [m/gen.test]] m/probed:[m/probed]]" {
		t.Errorf("test binaries' packages %v", e.testDeps)
	}
	if e.pkgs["m/a"].list.GoFiles == nil {
		t.Error("m/a: the second listing replaced the first")
	}
}

// TestCommandsThroughDependencies: a test binary can start a command built
// with the mutants when code in it outside the standard library imports
// os/exec: the module's, or a dependency's (a test helper that runs go run).
func TestCommandsThroughDependencies(t *testing.T) {
	main := &listModule{Path: "m", Main: true}
	dep := &listModule{Path: "x.org/runner", Version: "v1.0.0"}
	list := []*listPkg{
		{ImportPath: "m/a", Dir: "/m/a", GoFiles: []string{"a.go"}, TestGoFiles: []string{"a_test.go"}, Module: main},
		testMainRow("m/a", "/m/a", main, "m/a", "x.org/runner"),
		{ImportPath: "m/b", Dir: "/m/b", GoFiles: []string{"b.go"}, TestGoFiles: []string{"b_test.go"}, Module: main},
		testMainRow("m/b", "/m/b", main, "m/b", "net/http/cgi", "os/exec"),
		{ImportPath: "m/c", Dir: "/m/c", GoFiles: []string{"c.go"}, TestGoFiles: []string{"c_test.go"}, Module: main},
		testMainRow("m/c", "/m/c", main, "m/c", "m/cli"),
		{ImportPath: "m/cli", Dir: "/m/cli", GoFiles: []string{"cli.go"}, Imports: []string{"os/exec"}, DepOnly: true, Module: main},
		{ImportPath: "x.org/runner", Dir: "/mod/runner", GoFiles: []string{"r.go"}, Imports: []string{"os/exec"}, Module: dep},
		{ImportPath: "net/http/cgi", Imports: []string{"os/exec"}, Standard: true},
		{ImportPath: "os/exec", Standard: true},
	}
	e := &engine{modPath: "m"}
	if err := e.readPackages(list); err != nil {
		t.Fatal(err)
	}
	for ip, want := range map[string]bool{"m/a": true, "m/b": false, "m/c": true} {
		if got := e.pkgs[ip].commands; got != want {
			t.Errorf("%s: commands %v, want %v", ip, got, want)
		}
	}
}

// TestReadPackagesError: a package given that go list could not load fails
// the run, as go test fails.
func TestReadPackagesError(t *testing.T) {
	e := &engine{modPath: "m"}
	err := e.readPackages([]*listPkg{
		{ImportPath: "m/a", Dir: "/m/a", GoFiles: []string{"a.go"}, Module: &listModule{Path: "m", Main: true}},
		{ImportPath: "m/broken", Module: &listModule{Path: "m", Main: true}, Error: &struct{ Err string }{"syntax error"}},
	})
	if err == nil || err.Error() != "m/broken: syntax error" {
		t.Errorf("error %v", err)
	}
}

// TestEnvHash: every input of the cache key changes it, and nothing else
// does.
func TestEnvHash(t *testing.T) {
	fields := []string{"go1.27", "darwin", "arm64", "", "", ""}
	goMod := []byte("module m\n\ngo 1.27\n\nrequire x.org/y v1.0.0\n")
	base := envHash(fields, false, goMod, nil)
	// Fixed: a change starts every cache over (bump cacheRev for that).
	if base != "6712cd9cd181aad2" {
		t.Errorf("hash %s", base)
	}
	differ := func(name, h string) {
		t.Helper()
		if h == base {
			t.Errorf("%s: same hash", name)
		}
	}
	for i := range fields {
		f := slices.Clone(fields)
		f[i] = "x"
		differ(fmt.Sprintf("field %d", i), envHash(f, false, goMod, nil))
	}
	differ("fields run together", envHash([]string{"go1.27darwin", "", "arm64", "", "", ""}, false, goMod, nil))
	differ("short", envHash(fields, true, goMod, nil))
	differ("go line", envHash(fields, false, []byte("module m\n\ngo 1.28\n\nrequire x.org/y v1.0.0\n"), nil))
	differ("go.work", envHash(fields, false, goMod, []byte("go 1.27\n")))
	differ("go.mod against go.work", envHash(fields, false, nil, []byte(goModHeader(goMod))))
	if h := envHash(fields, false, []byte("module m\n\ngo 1.27\n\nrequire x.org/y v1.1.0\n"), nil); h != base {
		t.Errorf("requirements: hash %s, want %s", h, base)
	}
}

// TestCachedSnapshot: a snapshot of another environment (another cacheRev
// among them) is dropped whole, the verdicts of mutant runs too.
func TestCachedSnapshot(t *testing.T) {
	loaded := func() *Snapshot {
		s := newSnapshot()
		s.Env = "env"
		s.Mutants["run"] = &MutantState{Status: Killed}
		return s
	}
	same := loaded()
	if got := cachedSnapshot(same, "env"); got != same {
		t.Errorf("same environment: %+v", got)
	}
	if got := cachedSnapshot(loaded(), "other"); len(got.Mutants) != 0 || got.Env != "" {
		t.Errorf("another environment: %+v", got)
	}
}

func TestUnchanged(t *testing.T) {
	snap := func(inputs string, pkgs int) *Snapshot {
		s := newSnapshot()
		s.Inputs = inputs
		for i := range pkgs {
			s.Packages[fmt.Sprint(i)] = &PkgState{}
		}
		return s
	}
	for _, c := range []struct {
		name string
		cfg  Config
		snap *Snapshot
		want bool
	}{
		{"same inputs", Config{}, snap("in", 1), true},
		{"other inputs", Config{}, snap("old", 1), false},
		{"no packages", Config{}, snap("in", 0), false},
		{"--no-cache", Config{NoCache: true}, snap("in", 1), false},
		{"--only", Config{Only: []string{"k"}}, snap("in", 1), false},
		// Records that stop at m.Run() are taken again on every run.
		{"a partial binary", Config{}, func() *Snapshot {
			s := snap("in", 1)
			s.Binaries["0"] = &BinaryState{Partial: true}
			return s
		}(), false},
	} {
		if got := (&engine{cfg: c.cfg, snap: c.snap}).unchanged("in"); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

// TestReadPackagesMainModForTest verifies Review 21 #1 and #3:
//   - a Main/workspace ForTest package whose plain base is absent from e.pkgs
//     is tracked in modOf, localDeps, and nonStdDeps when linked by a test binary;
//   - synthetic external `.test` binaries and unlinked external ForTest
//     packages are excluded from localDeps.
func TestReadPackagesMainModForTest(t *testing.T) {
	main := &listModule{Path: "m", Main: true}
	sib := &listModule{Path: "sib", Main: true}
	rep := &listModule{Path: "dep.test/lib", Version: "v0.0.0", Replace: &listModule{Path: "../lib"}}
	list := []*listPkg{
		{ImportPath: "m/p", Dir: "/m/p", GoFiles: []string{"p.go"}, XTestGoFiles: []string{"ext_test.go"}, Module: main},
		{ImportPath: "m/p [m/p.test]", Dir: "/m/p", GoFiles: []string{"p.go"}, ForTest: "m/p", Module: main},
		{ImportPath: "m/p_test [m/p.test]", Dir: "/m/p", XTestGoFiles: []string{"ext_test.go"}, ForTest: "m/p", Module: main},
		{ImportPath: "m/internal/bridge [m/p.test]", Dir: "/m/internal/bridge", GoFiles: []string{"bridge.go"}, ForTest: "m/p", Module: main},
		{ImportPath: "sib/bridge [m/p.test]", Dir: "/sib/bridge", GoFiles: []string{"bridge.go"}, ForTest: "m/p", Module: sib},
		{ImportPath: "dep.test/lib", Dir: "/lib", GoFiles: []string{"lib.go"}, Module: rep},
		testMainRow("dep.test/lib", "/lib", rep),
		{ImportPath: "dep.test/lib_test [dep.test/lib.test]", Dir: "/lib", XTestGoFiles: []string{"lib_test.go"}, ForTest: "dep.test/lib", Module: rep},
		testMainRow("m/p", "/m/p", main, "m/p [m/p.test]", "m/internal/bridge [m/p.test]", "sib/bridge [m/p.test]", "dep.test/lib"),
	}
	e := &engine{modPath: "m"}
	if err := e.readPackages(list); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"m/internal/bridge [m/p.test]", "sib/bridge [m/p.test]", "dep.test/lib"} {
		if e.modOf[want] == "" {
			t.Errorf("modOf[%q] is empty, want tracked", want)
		}
		if !slices.ContainsFunc(e.localDeps, func(p *listPkg) bool { return p.ImportPath == want }) {
			t.Errorf("localDeps missing %q", want)
		}
	}
	for _, unwanted := range []string{"dep.test/lib.test", "dep.test/lib_test [dep.test/lib.test]", "m/p [m/p.test]", "m/p_test [m/p.test]"} {
		if slices.ContainsFunc(e.localDeps, func(p *listPkg) bool { return p.ImportPath == unwanted }) {
			t.Errorf("localDeps unexpectedly contains %q", unwanted)
		}
	}
}
