package engine

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
)

// TestParseDry: the dry run's records, and those of a process the tests
// started, map to the tests that ran: what they reached and infected, the
// scopes they entered, the hit counts. Records outside the files and indices
// known, and malformed ones, are skipped.
func TestParseDry(t *testing.T) {
	var ms []instrument.Mutant
	for _, l := range []int{0, 1, 2, 4} {
		ms = append(ms, instrument.Mutant{Local: l, Key: "k" + string(rune('0'+l))})
	}
	ms = append(ms, instrument.Mutant{Local: -1, Key: "kx"}) // left out (did not compile)
	e := &engine{fileByRel: map[string]*FileState{"p/a.go": {Mutants: ms, Scopes: []instrument.Scope{
		{Probe: 0, Key: "s0"}, {Probe: 2, Key: "s2"}, {Probe: -1, Key: "sx"},
	}}}}
	dir := t.TempDir()
	path := filepath.Join(dir, "dry.txt")
	write := func(p string, lines ...string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(path,
		"F 0 p/a.go",
		"F 1 p/unknown.go",
		"H 0 0 1", // package initialization
		"T TestA",
		"H 0 1 2",
		"H 0 3 9", // local 3 has no mutant
		"I 0 2 1",
		"S 0 2 1",
		"S 0 1 1", // probe 1 has no scope
		"S 0 9 1",
		"C 0 1 5",
		"C 0 1 2",
		"C 0 3 1",
		"H 1 0 1", // a file not instrumented
		"H 7 0 1",
		"H 0 1",
		"H 0 -1 1", // indices are never negative
		"I 0 -1 1",
		"S 0 -1 1",
		"C 0 -1 1",
		"",
		"T TestB",
		"T TestA",
		"I 0 4 1",
		"D 1500000000 TestA",
		"D 250000000 TestA/sub",
		"D 2000000 TestB",
		"E",
	)
	write(path+".child.1",
		"T TestB",
		"T TestC",
		"F 0 p/a.go",
		"H 0 0 2",
		"H 0 4 9",
		"I 0 2 1",
		"I 0 3 1",
		"S 0 0 1",
		"S 0 1 1",
		"H 5 0 1",
		"H 0 0",
		"H 0 -1 1", // indices are never negative
		"I 0 -1 1",
	)
	dr, err := e.parseDry(path)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(dr.order, []string{"TestA", "TestB", "TestC"}) {
		t.Errorf("order %v", dr.order)
	}
	for name, want := range map[string][3][]string{
		"":      {{"k0"}, {}, {}},
		"TestA": {{"k1", "k2", "k4"}, {"k2", "k4"}, {"s2"}},
		"TestB": {{"k0", "k1", "k4"}, {"k2"}, {"s0"}},
		"TestC": {{"k0", "k1", "k4"}, {"k2"}, {"s0"}},
	} {
		dt := dr.tests[name]
		if dt == nil {
			t.Errorf("%q: no records", name)
			continue
		}
		for i, got := range [][]string{keysOf(dt.reached), keysOf(dt.infected), keysOf(dt.scopes)} {
			if !slices.Equal(got, want[i]) {
				t.Errorf("%q %s: %v, want %v", name, []string{"reached", "infected", "scopes"}[i], got, want[i])
			}
		}
	}
	// Counted at the first mutant of a site, for all its mutants: H 0 1 2
	// makes k1's count k2's too, H 0 3 9 the count of 3 k4's.
	if fmt.Sprint(dr.counts) != "map[k1:7 k2:7 k4:1]" {
		t.Errorf("counts %v", dr.counts)
	}

	// How long the tests ran, in seconds: the host's, not the output's.
	if fmt.Sprint(dr.durations, dr.subDurs) != "map[TestA:1.5 TestB:0.002] map[TestA/sub:0.25]" {
		t.Errorf("durations %v %v", dr.durations, dr.subDurs)
	}

	if dr.partial || dr.again {
		t.Error("final records read as provisional, or of m.Run() again")
	}
	write(path, "F 0 p/a.go", "T TestA", "H 0 0 1", "P", "E")
	if dr, err := e.parseDry(path); err != nil || !dr.partial {
		t.Errorf("provisional records (written at m.Run()): %v", err)
	}
	write(path, "F 0 p/a.go", "R", "T TestA", "H 0 0 1", "E")
	if dr, err := e.parseDry(path); err != nil || !dr.again {
		t.Errorf("m.Run() again: %v", err)
	}
	write(path, "F 0 p/a.go", "T TestA", "H 0 0 1")
	if _, err := e.parseDry(path); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Errorf("records without their end: %v", err)
	}
	if _, err := e.parseDry(filepath.Join(dir, "none.txt")); err == nil || !strings.Contains(err.Error(), "no records") {
		t.Errorf("no records: %v", err)
	}
	// A file name with a line break (a package left as it is) would split
	// its line: an error, not a panic.
	write(path, "F 0 p/a", "F.go", "T TestA", "E")
	if _, err := e.parseDry(path); err == nil || !strings.Contains(err.Error(), `malformed record "F.go"`) {
		t.Errorf("a broken file line: %v", err)
	}
}

// TestStaleCode: the functions and package directories that changed since
// the snapshot.
func TestStaleCode(t *testing.T) {
	file := func(rel string, scopes map[string]string, keys ...string) *FileState {
		f := &FileState{Rel: rel}
		for k, h := range scopes {
			f.Scopes = append(f.Scopes, instrument.Scope{Key: k, Hash: h})
		}
		for _, k := range keys {
			f.Mutants = append(f.Mutants, instrument.Mutant{Key: k, Scope: rel + "#F"})
		}
		return f
	}
	snap := newSnapshot()
	snap.Packages = map[string]*PkgState{
		"m/a":     {DeclHash: "a1", Files: []*FileState{file("a/a.go", map[string]string{"a/a.go#Same": "1", "a/a.go#Edited": "1", "a/a.go#Gone": "1"}, "k1")}},
		"m/b":     {DeclHash: "b1", Files: []*FileState{file("b/b.go", nil)}},
		"m/gone":  {Files: []*FileState{file("gone/g.go", nil), file("gone/sub/s.go", nil)}},
		"m/cgo":   {Files: []*FileState{file("cgo/c.go", nil)}},
		"m/keeps": {DeclHash: "k1", Files: []*FileState{file("keeps/k.go", map[string]string{"keeps/k.go#F": "1"}, "k2")}},
	}
	pkg := func(dir, decl string, target bool, files ...*FileState) *pkgData {
		return &pkgData{list: &listPkg{Dir: "/m/" + dir}, declHash: decl, target: target, files: files}
	}
	e := &engine{root: "/m", snap: snap,
		scopeHash: map[string]string{"a/a.go#Same": "1", "a/a.go#Edited": "2", "keeps/k.go#F": "1", "new/n.go#F": "1"},
		pkgs: map[string]*pkgData{
			"m/a":     pkg("a", "a1", true, file("a/a.go", nil, "k1")),
			"m/b":     pkg("b", "b2", true),
			"m/cgo":   pkg("cgo", "", false),
			"m/keeps": pkg("keeps", "k1", true, file("keeps/k.go", nil, "k2", "k3")),
			"m/new":   pkg("new", "n1", true, file("new/n.go", nil, "k4")),
			"m/dep":   pkg("dep", "d1", false),
		}}
	c := e.staleCode()
	if got := strings.Join(slices.Sorted(maps.Keys(c.scopes)), " "); got != "a/a.go#Edited a/a.go#Gone keeps/k.go#F new/n.go#F" {
		t.Errorf("scopes %s", got)
	}
	if got := strings.Join(slices.Sorted(maps.Keys(c.dirs)), " "); got != "b cgo gone gone/sub new" {
		t.Errorf("dirs %s", got)
	}
}

// TestStaleTests: which tests collect coverage again, by what changed.
func TestStaleTests(t *testing.T) {
	c := staleCode{scopes: map[string]bool{"a/a.go#F": true}, dirs: map[string]bool{"b": true}}
	for _, x := range []struct {
		scopes, files []string
		want          bool
	}{
		{nil, nil, false},
		{[]string{"a/a.go#G", "c/c.go#F"}, []string{"a/a.go", "c/c.go"}, false},
		{[]string{"a/a.go#G", "a/a.go#F"}, nil, true},
		{[]string{"b/b.go#G"}, nil, true},
		{nil, []string{"c/c.go", "b/b.go"}, true},
		{nil, []string{"b/sub/s.go"}, false},
	} {
		if got := c.touch(x.scopes, x.files); got != x.want {
			t.Errorf("touch %v %v: %v", x.scopes, x.files, got)
		}
	}

	same := func(map[string]string) bool { return false }
	bin := &BinaryState{Modules: "mods", Files: []string{"c/c.go"}, Scopes: []string{"c/c.go#init"}, Reads: map[string]string{"/etc/x": "1"}}
	var read map[string]string
	readsChanged := func(r map[string]string) bool { read = r; return true }
	for _, x := range []struct {
		name         string
		bin          *BinaryState
		modules      string
		readsChanged func(map[string]string) bool
		want         bool
	}{
		{"unchanged", bin, "mods", same, false},
		{"new", nil, "mods", same, true},
		{"modules", bin, "other", same, true},
		{"reads", bin, "mods", readsChanged, true},
		{"initialization", &BinaryState{Modules: "mods", Scopes: []string{"a/a.go#F"}}, "mods", same, true},
		{"declarations of a file", &BinaryState{Modules: "mods", Files: []string{"b/b.go"}}, "mods", same, true},
	} {
		if got := c.staleBinary(x.bin, x.modules, x.readsChanged); got != x.want {
			t.Errorf("binary %s: %v", x.name, got)
		}
	}
	if read["/etc/x"] != "1" {
		t.Errorf("reads checked: %v", read)
	}

	for _, x := range []struct {
		name string
		old  *TestState
		want bool
	}{
		{"unchanged", &TestState{Hash: "h", Scopes: []string{"c/c.go#F"}}, false},
		{"new", nil, true},
		{"edited", &TestState{Hash: "old"}, true},
		{"ran changed code", &TestState{Hash: "h", Scopes: []string{"c/c.go#F", "a/a.go#F"}}, true},
	} {
		if got := c.staleTest(x.old, "h"); got != x.want {
			t.Errorf("test %s: %v", x.name, got)
		}
	}
}

// TestKeepCoverage: what the dry run carries over from the snapshot, by the
// tests it runs again.
func TestKeepCoverage(t *testing.T) {
	snap := newSnapshot()
	snap.Tests["m/p#TestA"] = &TestState{Pkg: "m/p", Name: "TestA", File: "p/a_test.go", Line: 1, Hash: "old", Reached: []string{"k1"}}
	snap.Tests["m/p#TestB"] = &TestState{Pkg: "m/p", Name: "TestB", Reached: []string{"k2"}}
	snap.Tests["m/q#TestQ"] = &TestState{Pkg: "m/q", Name: "TestQ", Reached: []string{"k3"}}
	snap.Binaries["m/p"] = &BinaryState{Reached: []string{"init-p"}}
	snap.Binaries["m/q"] = &BinaryState{Reached: []string{"init-q"}}
	snap.Mutants["k1"] = &MutantState{Hits: 5}
	snap.Mutants["k2"] = &MutantState{}
	e := &engine{order: []string{"m/p", "m/q", "m/r"}, snap: snap, next: newSnapshot(), hits: map[string]int64{},
		pkgs: map[string]*pkgData{
			"m/p": {tests: []*TestState{{Pkg: "m/p", Name: "TestA", File: "p/a_test.go", Line: 3, Hash: "new"}, {Pkg: "m/p", Name: "TestB"}, {Pkg: "m/p", Name: "TestNew"}}},
			"m/q": {tests: []*TestState{{Pkg: "m/q", Name: "TestQ"}}},
			"m/r": {},
		}}
	affected := map[string]bool{"m/p#TestB": true, "m/p#TestNew": true}
	byPkg := e.affectedByPkg(affected)
	if fmt.Sprint(byPkg) != "map[m/p:[TestB TestNew]]" {
		t.Errorf("affected by package %v", byPkg)
	}
	e.keepCoverage(affected, byPkg)
	var got []string
	for _, id := range slices.Sorted(maps.Keys(e.next.Tests)) {
		x := e.next.Tests[id]
		got = append(got, fmt.Sprintf("%s %s:%d %s %v", id, x.File, x.Line, x.Hash, x.Reached))
	}
	if g := strings.Join(got, "; "); g != "m/p#TestA p/a_test.go:3 new [k1]; m/q#TestQ :0  [k3]" {
		t.Errorf("tests kept: %s", g)
	}
	if len(e.next.Binaries) != 1 || e.next.Binaries["m/q"] != snap.Binaries["m/q"] {
		t.Errorf("binaries kept: %v", e.next.Binaries)
	}
	if e.hits["k1"] != 5 || e.hits["k2"] != 0 {
		t.Errorf("hits %v", e.hits)
	}
	if snap.Tests["m/p#TestA"].Hash != "old" {
		t.Error("the snapshot's test changed")
	}
}

// TestMergeDry: what a binary's dry run records for its tests and for the
// binary.
func TestMergeDry(t *testing.T) {
	setSlowTest(t, 1)
	dt := func(keys ...string) *dryTest {
		d := newDryTest()
		for _, k := range keys {
			d.reached[k], d.infected[k], d.scopes["s/"+k] = struct{}{}, struct{}{}, struct{}{}
		}
		return d
	}
	merge := func(names []string, wall float64) *engine {
		snap := newSnapshot()
		snap.Binaries["m/p"] = &BinaryState{Reads: map[string]string{"env:OLD": "old"}}
		e := &engine{snap: snap, next: newSnapshot(), hits: map[string]int64{"k1": 10, "k2": 1}, env: []string{"NEW=1"},
			modOf: map[string]string{"x.org/y": "x.org/y@v1"}, testDeps: map[string][]string{"m/p": {"x.org/y", "m/q", "m/p [m/p.test]", "m/p_test [m/p.test]", "m/q"}},
			pkgs: map[string]*pkgData{
				"m/p": {files: []*FileState{{Rel: "p/p.go"}, {Rel: "p/q.go"}}, tests: []*TestState{
					{Name: "TestA", File: "p/a_test.go", Line: 3, Hash: "ha"}, {Name: "TestB", Hash: "hb"}, {Name: "TestC"}}},
				"m/q":      {files: []*FileState{{Rel: "q/q.go"}}},
				"m/r":      {files: []*FileState{{Rel: "r/r.go"}}}, // not linked
				"m/plain":  {},
				"x.org/y2": {},
			}}
		e.mergeDry("m/p", names, &dryResult{
			tests:     map[string]*dryTest{"TestA": dt("k1"), "TestB": dt("k2"), "TestB/x": dt("k2"), "TestB/y": dt(), "": dt("init")},
			order:     []string{"TestA", "TestB/x", "TestB/y", "TestB"},
			subDurs:   map[string]float64{"TestB/x": 1.2, "TestB/y": 0.7},
			durations: map[string]float64{"TestA": 0.5, "TestB": 2},
			wall:      wall,
			counts:    map[string]int64{"k1": 5, "k2": 7},
			reads:     map[string]bool{"env:NEW": true},
		})
		return e
	}
	e := merge([]string{"TestA", "TestB"}, 3)
	a, b := e.next.Tests["m/p#TestA"], e.next.Tests["m/p#TestB"]
	if got := fmt.Sprintf("%s %s %s:%d %s %v %v %v %v %v", a.Pkg, a.Name, a.File, a.Line, a.Hash, a.Duration, a.Reached, a.Infected, a.Scopes, a.Subs); got != "m/p TestA p/a_test.go:3 ha 0.5 [k1] [k1] [s/k1] []" {
		t.Errorf("TestA: %s", got)
	}
	if len(b.Subs) != 2 || b.Subs[0].Name != "x" || b.Subs[1].Duration != 0.7 || b.Duration != 2 {
		t.Errorf("TestB: %+v", b)
	}
	if e.next.Tests["m/p#TestC"] != nil {
		t.Error("TestC did not run")
	}
	bin := e.next.Binaries["m/p"]
	// The files of the instrumented packages the binary links, whether
	// their code ran or not.
	if got := fmt.Sprintf("%v %v %v %v %v", bin.Files, bin.Reached, bin.Infected, bin.Scopes, bin.Startup); got != "[q/q.go p/p.go p/q.go] [init] [init] [s/init] 0.5" {
		t.Errorf("binary: %s", got)
	}
	if fmt.Sprint(bin.Reads) != fmt.Sprintf("map[env:NEW:%s env:OLD:old]", hashStrings("1")) || bin.Modules != e.binModules("m/p") || bin.Modules == hashStrings() {
		t.Errorf("binary reads %v, modules %s", bin.Reads, bin.Modules)
	}
	if fmt.Sprint(e.hits) != "map[k1:10 k2:7]" {
		t.Errorf("hits %v", e.hits)
	}
	// All the tests ran: what they read before is not kept; the binary's
	// startup is never negative.
	bin = merge([]string{"TestA", "TestB", "TestC"}, 2).next.Binaries["m/p"]
	if _, ok := bin.Reads["env:OLD"]; ok || bin.Startup != 0 {
		t.Errorf("all tests: reads %v, startup %v", bin.Reads, bin.Startup)
	}
}

// TestPartialRecords: records written at m.Run() (TestMain ended another
// way) mark the binary: a warning, coverage collected again on every run,
// and its tests' verdicts not reused, its mutants run with its tests.
func TestPartialRecords(t *testing.T) {
	e := &engine{snap: newSnapshot(), next: newSnapshot(), hits: map[string]int64{}, result: &Result{},
		modOf: map[string]string{}, testDeps: map[string][]string{"m/p": {"m/p [m/p.test]"}},
		pkgs: map[string]*pkgData{"m/p": {files: []*FileState{{Rel: "p.go"}}, tests: []*TestState{{Name: "TestA"}}, list: &listPkg{TestGoFiles: []string{"p_test.go"}}}}}
	empty := newDryTest()
	e.mergeDry("m/p", []string{"TestA"}, &dryResult{tests: map[string]*dryTest{"": empty, "TestA": empty}, partial: true})
	bin := e.next.Binaries["m/p"]
	if !bin.Partial || len(e.result.Warnings) != 1 || !strings.HasPrefix(e.result.Warnings[0], "m/p: TestMain ended neither") {
		t.Errorf("partial %v, warnings %q", bin.Partial, e.result.Warnings)
	}
	if got := e.partialTests(); len(got) != 1 || !slices.Equal(got["p.go"], []string{"m/p#TestA"}) {
		t.Errorf("tests of a partial binary by file %v", got)
	}
	none := func(map[string]string) bool { return false }
	if !(staleCode{}).staleBinary(bin, bin.Modules, none) {
		t.Error("a binary with provisional records is not collected again")
	}
	bin.Partial = false
	if (staleCode{}).staleBinary(bin, bin.Modules, none) {
		t.Error("a binary with final records, unchanged, is collected again")
	}
	if got := e.partialTests(); len(got) != 0 {
		t.Errorf("tests of a binary with final records %v", got)
	}
	bin.Partial = true
	e.scopeHash = map[string]string{}
	e.next.Tests["m/p#TestA"].Fingerprint = "f"
	old := &MutantState{Status: Survived, ScopeHash: "h", Covering: map[string]string{"m/p#TestA": "f"}}
	if e.reusable(old, "h", []string{"m/p#TestA"}) {
		t.Error("the verdict of a binary with provisional records is reused")
	}
	bin.Partial = false
	if !e.reusable(old, "h", []string{"m/p#TestA"}) {
		t.Error("the verdict of an unchanged binary is not reused")
	}
}

// TestKidsRecords: all the tests of a binary that started a process (the
// host's K record), or whose test log names a program, are marked (Kids),
// the ones that did not run again too: the binary collects coverage again
// at every run, and the tests run for every mutant of the packages that
// cannot give the runtime the system calls, another binary's too; not for
// those of a package that gives it.
//
// As found (Codex review 24, 8): the record named the test that ran as the
// process was waited for, and that test alone was marked; the one that
// had started it and read what it wrote ran for no mutant, which survived.
func TestKidsRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dry.txt")
	for recs, want := range map[string]bool{"T TestA\nT TestB\nK\nE\n": true, "T TestA\nT TestB\nE\n": false} {
		if err := os.WriteFile(path, []byte(recs), 0o644); err != nil {
			t.Fatal(err)
		}
		dr, err := (&engine{fileByRel: map[string]*FileState{}}).parseDry(path)
		if err != nil || dr.kids != want {
			t.Fatalf("%q: kids %v, %v", recs, dr.kids, err)
		}
	}

	sys, pure := &listPkg{Deps: []string{"syscall"}, TestGoFiles: []string{"p_test.go"}}, &listPkg{TestGoFiles: []string{"q_test.go"}}
	newEngine := func() *engine {
		return &engine{snap: newSnapshot(), next: newSnapshot(), hits: map[string]int64{}, result: &Result{},
			modOf: map[string]string{}, testDeps: map[string][]string{}, order: []string{"m/p", "m/q"},
			pkgs: map[string]*pkgData{
				"m/p": {target: true, sys: true, files: []*FileState{{Rel: "p/p.go"}}, tests: []*TestState{{Name: "TestA"}, {Name: "TestB"}}, list: sys},
				"m/q": {target: true, files: []*FileState{{Rel: "q/q.go"}}, tests: []*TestState{{Name: "TestQ"}}, list: pure},
			}}
	}
	empty := newDryTest()
	tests := map[string]*dryTest{"": empty, "TestA": empty, "TestB": empty}
	both := []string{"TestA", "TestB"}
	for _, c := range []struct {
		name          string
		ran           []string // the tests of m/p that ran in the dry run; the others' records are the last run's
		kids, started bool
		want          []string // the tests that run for the mutants of m/q
	}{
		{"no process", both, false, false, nil},
		{"a process", both, true, false, []string{"m/p#TestA", "m/p#TestB"}},
		{"a program in the test log", both, false, true, []string{"m/p#TestA", "m/p#TestB"}},
		{"a process, as one test ran again", []string{"TestB"}, true, false, []string{"m/p#TestA", "m/p#TestB"}},
		{"no process, as one test ran again", []string{"TestB"}, false, false, nil},
	} {
		e := newEngine()
		if len(c.ran) < len(both) {
			e.next.Tests["m/p#TestA"] = &TestState{Pkg: "m/p", Name: "TestA"} // kept (keepCoverage)
		}
		e.mergeDry("m/p", c.ran, &dryResult{tests: tests, kids: c.kids, started: c.started})
		e.mergeDry("m/q", []string{"TestQ"}, &dryResult{tests: map[string]*dryTest{"": empty, "TestQ": empty}})
		if bin := e.next.Binaries["m/p"]; bin.Kids != (c.want != nil) || collectsAgain(bin) != (c.want != nil) {
			t.Errorf("%s: the binary's Kids %v, collects again %v", c.name, bin.Kids, collectsAgain(bin))
		}
		if bin := e.next.Binaries["m/q"]; bin.Kids || collectsAgain(bin) {
			t.Errorf("%s: a binary whose tests started none: Kids %v", c.name, bin.Kids)
		}
		got := e.partialTests()
		slices.Sort(got["q/q.go"])
		if !slices.Equal(got["q/q.go"], c.want) || len(got["p/p.go"]) != 0 {
			t.Errorf("%s: tests by file %v, want %v for q/q.go alone", c.name, got, c.want)
		}
	}
}

// TestChildRecordFiles: the records of the processes a dry run's tests started,
// found by name in the directory, whatever its path holds: a pattern's
// characters ([ab], *, ?) match nothing else (another cache's records).
func TestChildRecordFiles(t *testing.T) {
	base := t.TempDir()
	pat, decoy := "c[ab]*?", "ca*?"
	if runtime.GOOS == "windows" {
		pat, decoy = "c[ab]", "ca"
	}
	for _, name := range []string{pat + "/x.txt", pat + "/x.txt.child.1", pat + "/x.txt.child.22", pat + "/y.txt.child.3", decoy + "/x.txt.child.9", "cb/x.txt.child.8"} {
		p := filepath.Join(base, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := childRecords(filepath.Join(base, pat, "x.txt"))
	if err != nil || len(got) != 2 || filepath.Base(got[0]) != "x.txt.child.1" || filepath.Base(got[1]) != "x.txt.child.22" {
		t.Errorf("records %v, %v", got, err)
	}
	if _, err := childRecords(filepath.Join(base, "none", "x.txt")); err == nil {
		t.Error("no directory, no error")
	}
}

// TestDryNameLength: very long import paths still produce dry-run file names
// well below 255-byte filesystem component limits, while keeping distinct
// hashes for paths that share a 64-byte prefix (Codex review 28, 2).
func TestDryNameLength(t *testing.T) {
	prefix := "example.com/m/" + strings.Repeat("deep/", 45)
	a := dryName(prefix + "a")
	b := dryName(prefix + "b")
	if len(a) > 81 || len(b) > 81 {
		t.Errorf("dryName too long: len(a)=%d len(b)=%d", len(a), len(b))
	}
	if a == b {
		t.Errorf("distinct long import paths collided: %q", a)
	}
}

// TestMakeChildDryDir verifies that the Unix fallback directory for dropped-UID
// dry-run children is created under /tmp (never inside a custom TMPDIR) with
// the sticky bit and 0777 permissions set (Codex review 29, 1 & 3 & 4).
func TestMakeChildDryDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		dir, err := makeChildDryDir()
		if err != nil || dir != "" {
			t.Fatalf("windows: dir=%q err=%v, want empty", dir, err)
		}
		return
	}
	customTmp := t.TempDir()
	t.Setenv("TMPDIR", customTmp)
	dir, err := makeChildDryDir()
	if err != nil {
		t.Fatalf("makeChildDryDir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if filepath.Dir(dir) != "/tmp" {
		t.Errorf("dir = %q, want under /tmp (not custom TMPDIR %q)", dir, customTmp)
	}
	if ents, err := os.ReadDir(customTmp); err != nil || len(ents) != 0 {
		t.Errorf("custom TMPDIR polluted: ents=%v err=%v", ents, err)
	}
	st, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode()&os.ModeSticky == 0 || st.Mode().Perm() != 0o777 {
		t.Errorf("mode = %v (sticky=%v perm=%#o), want sticky=true perm=0777", st.Mode(), st.Mode()&os.ModeSticky != 0, st.Mode().Perm())
	}
}
