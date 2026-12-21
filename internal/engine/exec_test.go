package engine

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/gomutator/internal/gitdiff"
	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
)

// TestFingerprint: a test's fingerprint changes with what decides its
// results, and only with that.
func TestFingerprint(t *testing.T) {
	type world struct {
		testHash, scopes, initScopes, files, modules, readHash string
		hashes                                                 map[string]string // scope -> hash
		decls                                                  map[string]string // package dir -> declarations' hash
	}
	base := world{testHash: "t1", scopes: "a/a.go#F", initScopes: "a/a.go#init", files: "a/a.go b/b.go b/c.go", modules: "mods", readHash: "r1",
		hashes: map[string]string{"a/a.go#F": "f1", "a/a.go#init": "i1", "a/a.go#G": "g1"},
		decls:  map[string]string{"a": "da", "b": "db", "c": "dc"}}
	fingerprint := func(w world) string {
		t.Helper()
		next := newSnapshot()
		for dir, h := range w.decls {
			next.Packages["m/"+dir] = &PkgState{DeclHash: h, Files: []*FileState{{Rel: dir + "/x.go"}}}
		}
		next.Binaries["m/a"] = &BinaryState{Files: strings.Fields(w.files), Scopes: strings.Fields(w.initScopes), Modules: w.modules, Reads: map[string]string{"/etc/x": w.readHash}}
		next.Tests["m/a#TestA"] = &TestState{Pkg: "m/a", Hash: w.testHash, Scopes: strings.Fields(w.scopes)}
		next.Tests["m/old#TestOld"] = &TestState{Pkg: "m/old", Fingerprint: "kept"}
		e := &engine{next: next, scopeHash: w.hashes, pkgs: map[string]*pkgData{
			"m/a":   {list: &listPkg{TestGoFiles: []string{"a_test.go"}}},
			"m/old": {list: &listPkg{}}, // no tests now: its fingerprint stays
		}}
		e.fingerprint()
		if f := next.Tests["m/old#TestOld"].Fingerprint; f != "kept" {
			t.Errorf("a package not tested now: fingerprint %q", f)
		}
		return next.Tests["m/a#TestA"].Fingerprint
	}
	want := fingerprint(base)
	if want == "" {
		t.Fatal("no fingerprint")
	}
	for _, c := range []struct {
		name   string
		change func(w *world)
		same   bool
	}{
		{"the test", func(w *world) { w.testHash = "t2" }, false},
		{"a function it ran", func(w *world) { w.hashes = map[string]string{"a/a.go#F": "f2", "a/a.go#init": "i1", "a/a.go#G": "g1"} }, false},
		{"the functions it ran", func(w *world) { w.scopes = "a/a.go#F a/a.go#G" }, false},
		{"a function initialization ran", func(w *world) { w.hashes = map[string]string{"a/a.go#F": "f1", "a/a.go#init": "i2", "a/a.go#G": "g1"} }, false},
		{"declarations of a package linked", func(w *world) { w.decls = map[string]string{"a": "da", "b": "db2", "c": "dc"} }, false},
		{"the packages linked", func(w *world) { w.files = "a/a.go b/b.go c/c.go" }, false},
		{"the modules", func(w *world) { w.modules = "mods2" }, false},
		{"what the tests read", func(w *world) { w.readHash = "r2" }, false},
		{"a function it did not run", func(w *world) { w.hashes = map[string]string{"a/a.go#F": "f1", "a/a.go#init": "i1", "a/a.go#G": "g2"} }, true},
		{"declarations of a package not linked", func(w *world) { w.decls = map[string]string{"a": "da", "b": "db", "c": "dc2"} }, true},
		{"the files of a package linked", func(w *world) { w.files = "b/c.go a/a.go b/b.go b/b.go" }, true},
	} {
		w := base
		c.change(&w)
		if got := fingerprint(w); (got == want) != c.same {
			t.Errorf("%s: fingerprint %s, before %s", c.name, got, want)
		}
	}
}

// TestCollectResults: how each mutant is reported, how its verdict came, in
// which order, and the warnings for accepted mutants that are gone.
func TestCollectResults(t *testing.T) {
	m := func(key, file string, line, col int) instrument.Mutant {
		return instrument.Mutant{Key: key, File: file, Line: line, Col: col}
	}
	compileError := m("ce", "b.go", 1, 1)
	compileError.CompileError = true
	files := []*FileState{
		{Rel: "b.go", Mutants: []instrument.Mutant{compileError, m("acc", "b.go", 2, 1), m("accOnly", "b.go", 2, 5), m("out", "b.go", 3, 1), m("none", "b.go", 3, 1)},
			Scopes: []instrument.Scope{{Key: "b.go#F"}}},
		{Rel: "a.go", Mutants: []instrument.Mutant{m("ran", "a.go", 9, 1), m("decided", "a.go", 1, 2), m("reused", "a.go", 1, 1)}},
	}
	next := newSnapshot()
	next.Tests["m/p#TestA"] = &TestState{Pkg: "m/p", Reached: []string{"ran", "reused"}}
	next.Tests["m/q#TestQ"] = &TestState{Pkg: "m/q", Reached: []string{"ran"}} // not tested now
	for _, k := range []string{"acc", "accOnly", "out", "ran", "decided", "reused"} {
		next.Mutants[k] = &MutantState{Status: Survived, Duration: 1.5}
	}
	next.Mutants["ran"] = &MutantState{Status: Killed, Killer: "m/p#TestA", Duration: 0.5}
	next.Mutants["decided"] = &MutantState{Status: Survived, Reason: ReasonNotInfected}
	run := func(only map[string]bool, ranSet map[string]bool) *Result {
		e := &engine{result: &Result{}, next: next, order: []string{"m/p"},
			cfg:        Config{Patterns: []string{"./..."}},
			pkgs:       map[string]*pkgData{"m/p": {list: &listPkg{TestGoFiles: []string{"p_test.go"}}, files: files}, "m/q": {list: &listPkg{}}},
			accepted:   map[string]string{"acc": "same", "accOnly": "same", "gone2": "two", "gone1": "one"},
			ranSet:     ranSet,
			decidedSet: map[string]bool{"decided": true},
			reusedSet:  map[string]bool{"reused": true},
			fileByRel:  map[string]*FileState{"b.go": files[0], "a.go": files[1]}}
		e.collectResults(nil, only)
		return e.result
	}
	r := run(map[string]bool{"ce": true, "accOnly": true, "ran": true, "decided": true, "reused": true, "none": true}, map[string]bool{"ran": true, "accOnly": true})
	var got []string
	for _, mr := range r.Mutants {
		got = append(got, fmt.Sprintf("%s %s %s %v %v %v %v %v", mr.Key, mr.Status, mr.Reason, mr.KilledBy, mr.CoveredBy, mr.InScope, mr.Reused, mr.Duration))
	}
	want := []string{
		"reused Survived  [] [m/p#TestA] true true 1.5",
		"decided Survived not infected [] [] true false 0",
		"ran Killed  [m/p#TestA] [m/p#TestA] true false 0.5",
		"ce CompileError  [] [] true false 0",
		"acc Ignored accepted: same [] [] false false 0",
		"accOnly Survived  [] [] true false 1.5",
		"none Pending  [] [] true false 0",
		"out Pending  [] [] false false 0",
	}
	if g, w := strings.Join(got, "\n"), strings.Join(want, "\n"); g != w {
		t.Errorf("mutants:\n%s\nwant:\n%s", g, w)
	}
	if r.Ran != 2 || r.Decided != 1 || r.Reused != 1 {
		t.Errorf("ran %d, decided %d, reused %d", r.Ran, r.Decided, r.Reused)
	}
	if len(r.Warnings) != 0 || len(r.Acceptance.Stale) != 0 {
		t.Errorf("--only reported missing ids: %q %v", r.Warnings, r.Acceptance)
	}
	if len(r.Tests) != 1 || r.Tests["m/p#TestA"] == nil {
		t.Errorf("tests %v", r.Tests)
	}
	if len(r.Scopes) != 1 || r.Scopes["b.go#F"].Key != "b.go#F" {
		t.Errorf("scopes %v", r.Scopes)
	}

	// Nothing ran (every verdict from the cache): the verdicts in scope are reused.
	r = run(nil, nil)
	if len(r.Warnings) != 2 || !strings.Contains(r.Warnings[0], "accepted mutant gone1 is gone") || !strings.HasSuffix(r.Warnings[0], ": one") || !strings.HasPrefix(r.Warnings[1], AcceptedFile+": accepted mutant gone2") ||
		!slices.Equal(r.Acceptance.Stale, []string{"gone1", "gone2"}) {
		t.Errorf("warnings %q, acceptance %v", r.Warnings, r.Acceptance)
	}
	if r.Ran != 0 || r.Decided != 1 || r.Reused != 5 {
		t.Errorf("from the cache: ran %d, decided %d, reused %d", r.Ran, r.Decided, r.Reused)
	}
}

// A missing id only means the code is gone if the entire module was
// instrumented. Dependencies and packages with only tests don't count.
func TestStaleAcceptanceScope(t *testing.T) {
	src := &listPkg{GoFiles: []string{"p.go"}}
	for _, c := range []struct {
		name   string
		list   *listPkg
		target bool
		state  *PkgState
		stale  bool
	}{
		{"whole package", src, true, &PkgState{}, true},
		{"tests only", &listPkg{TestGoFiles: []string{"p_test.go"}}, false, nil, true},
		{"not a target", src, false, &PkgState{}, false},
		{"cgo", &listPkg{GoFiles: src.GoFiles, CgoFiles: []string{"c.go"}}, false, nil, false},
		{"cgo only", &listPkg{CgoFiles: []string{"c.go"}}, false, nil, false},
		{"no snapshot", src, true, nil, false},
		{"hidden builtin", src, true, &PkgState{HiddenUsed: []string{"len"}}, false},
		{"test variant", src, true, &PkgState{Differs: []string{"func:F"}}, false},
	} {
		e := &engine{
			cfg:  Config{Patterns: []string{"./..."}, Shard: 1, Shards: 1},
			next: newSnapshot(), result: &Result{}, accepted: map[string]string{"missing": "same"},
			pkgs: map[string]*pkgData{
				"m/dep": {list: &listPkg{DepOnly: true, GoFiles: src.GoFiles}},
				"m/p":   {list: c.list, target: c.target},
			},
		}
		if c.state != nil {
			e.next.Packages["m/p"] = c.state
		}
		e.collectResults(nil, nil)
		var want []string
		if c.stale {
			want = []string{"missing"}
		}
		if !slices.Equal(e.result.Acceptance.Stale, want) || len(e.result.Warnings) != len(want) {
			t.Errorf("%s: stale %v, warnings %v, want %v", c.name, e.result.Acceptance.Stale, e.result.Warnings, want)
		}
	}
}

// The agent report omits acceptance when there are no entries. Otherwise
// it promises arrays, sorted by id even if the files list them in reverse.
func TestAcceptanceLists(t *testing.T) {
	f := &FileState{Mutants: []instrument.Mutant{
		{Key: "d", CompileError: true}, {Key: "c"}, {Key: "b", CompileError: true}, {Key: "a"},
	}}
	e := &engine{next: newSnapshot(), order: []string{"p"}, cfg: Config{Patterns: []string{"./..."}},
		pkgs: map[string]*pkgData{"p": {list: &listPkg{}, files: []*FileState{f}}}}
	for _, k := range []string{"c", "a"} {
		e.next.Mutants[k] = &MutantState{Status: Killed}
	}
	check := func(only map[string]bool, want Acceptance) {
		t.Helper()
		e.result = &Result{}
		e.collectResults(nil, only)
		if got := e.result.Acceptance; !reflect.DeepEqual(got, want) {
			t.Errorf("acceptance: %#v, want %#v", got, want)
		}
	}
	check(nil, Acceptance{})
	e.accepted = map[string]string{"d": "same", "c": "same", "b": "same", "a": "same"}
	check(nil, Acceptance{Killed: []string{}, CompileError: []string{"b", "d"}, Stale: []string{}})
	check(map[string]bool{"a": true, "c": true}, Acceptance{Killed: []string{"a", "c"}, CompileError: []string{}, Stale: []string{}})
	for _, k := range []string{"z", "y", "x", "w", "v", "u"} {
		e.accepted[k] = "gone"
	}
	check(nil, Acceptance{Killed: []string{}, CompileError: []string{"b", "d"}, Stale: []string{"u", "v", "w", "x", "y", "z"}})
}

// TestCarryOver: what the snapshot knows of packages this run was not given
// is kept, and nothing this run decided is replaced.
func TestCarryOver(t *testing.T) {
	snap := newSnapshot()
	other := &PkgState{Files: []*FileState{{Rel: "o/o.go", Mutants: []instrument.Mutant{{Key: "o1"}, {Key: "o2"}, {Key: "o3", CompileError: true}}}}}
	snap.CompileErrors["o3"] = "undefined: x"
	snap.Packages = map[string]*PkgState{"m/p": {}, "m/o": other, "m/done": {}}
	snap.Mutants = map[string]*MutantState{"o1": {Status: Killed}, "o2": {Status: Survived}, "p1": {Status: Killed}}
	snap.Tests = map[string]*TestState{"m/p#TestP": {Pkg: "m/p"}, "m/o#TestO": {Pkg: "m/o"}, "m/o#TestNow": {Pkg: "m/o"}}
	snap.Binaries = map[string]*BinaryState{"m/p": {}, "m/o": {}, "m/now": {}}
	next := newSnapshot()
	donePkg, nowTest, nowBin, nowMutant := &PkgState{}, &TestState{Pkg: "m/o"}, &BinaryState{}, &MutantState{Status: Timeout}
	next.Packages["m/done"], next.Tests["m/o#TestNow"], next.Binaries["m/now"], next.Mutants["o2"] = donePkg, nowTest, nowBin, nowMutant
	e := &engine{snap: snap, next: next, pkgs: map[string]*pkgData{"m/p": {}}}
	e.carryOver()
	if !maps.Equal(next.CompileErrors, snap.CompileErrors) {
		t.Errorf("other package's diagnostics: %v, want %v", next.CompileErrors, snap.CompileErrors)
	}
	if fmt.Sprint(slices.Sorted(maps.Keys(next.Packages))) != "[m/done m/o]" || next.Packages["m/o"] != other || next.Packages["m/done"] != donePkg {
		t.Errorf("packages %v", next.Packages)
	}
	if len(next.Mutants) != 2 || next.Mutants["o1"] != snap.Mutants["o1"] || next.Mutants["o2"] != nowMutant {
		t.Errorf("mutants %v", next.Mutants)
	}
	if fmt.Sprint(slices.Sorted(maps.Keys(next.Tests))) != "[m/o#TestNow m/o#TestO]" || next.Tests["m/o#TestNow"] != nowTest {
		t.Errorf("tests %v", next.Tests)
	}
	if fmt.Sprint(slices.Sorted(maps.Keys(next.Binaries))) != "[m/now m/o]" || next.Binaries["m/now"] != nowBin {
		t.Errorf("binaries %v", next.Binaries)
	}
}

// TestCachedVerdicts: a run where nothing changed reports the cached
// verdicts only if every mutant in scope has one that still holds.
func TestCachedVerdicts(t *testing.T) {
	ms := []instrument.Mutant{
		{Key: "killed", Scope: "a.go#F", File: "a.go", Line: 1, EndLine: 1},
		{Key: "weak", Scope: "a.go#F", File: "a.go", Line: 2, EndLine: 2, Weak: true},
		{Key: "noCov", Scope: "a.go#F", File: "a.go", Line: 3, EndLine: 3},
		{Key: "notInf", Scope: "a.go#F", File: "a.go", Line: 4, EndLine: 4, Weak: true},
		{Key: "accepted", Scope: "a.go#F", File: "a.go", Line: 5, EndLine: 5},
		{Key: "ce", Scope: "a.go#F", File: "a.go", Line: 6, EndLine: 6, CompileError: true},
		{Key: "far", Scope: "a.go#G", File: "a.go", Line: 90, EndLine: 90},
	}
	build := func() *engine {
		next := newSnapshot()
		next.Tests["m/p#TestA"] = &TestState{Pkg: "m/p", Hash: "a", Reached: []string{"killed", "weak", "notInf"}, Infected: []string{"weak"}}
		next.Tests["m/p#TestB"] = &TestState{Pkg: "m/p", Hash: "b", Reached: []string{"killed", "weak", "far"}}
		e := &engine{next: next, order: []string{"m/p"}, scopeHash: map[string]string{"a.go#F": "f", "a.go#G": "g"},
			pkgs:     map[string]*pkgData{"m/p": {list: &listPkg{TestGoFiles: []string{"a_test.go"}}, files: []*FileState{{Rel: "a.go", Mutants: ms}}}},
			accepted: map[string]string{"accepted": "same"}}
		e.fingerprint()
		fp := func(id string) string { return next.Tests[id].Fingerprint }
		next.Mutants = map[string]*MutantState{
			"killed": {Status: Killed, Killer: "m/p#TestB", ScopeHash: "f", Covering: map[string]string{"m/p#TestB": fp("m/p#TestB")}},
			"weak":   {Status: Survived, ScopeHash: "f", Covering: map[string]string{"m/p#TestA": fp("m/p#TestA")}},
			"noCov":  {Status: NoCoverage},
			"notInf": {Status: Survived, Reason: ReasonNotInfected},
			"far":    {Status: Survived, ScopeHash: "g", Covering: map[string]string{"m/p#TestB": fp("m/p#TestB")}},
		}
		return e
	}
	if !build().cachedVerdicts(nil) {
		t.Error("every verdict holds: not reused")
	}
	for _, c := range []struct {
		name   string
		change func(e *engine)
	}{
		{"no verdict", func(e *engine) { delete(e.next.Mutants, "killed") }},
		{"its function changed", func(e *engine) { e.scopeHash["a.go#F"] = "f2" }},
		{"its killer changed", func(e *engine) { e.next.Tests["m/p#TestB"].Hash = "b2" }},
		{"a test that infects a weak survivor changed", func(e *engine) { e.next.Tests["m/p#TestA"].Hash = "a2" }},
		{"a survivor that a new test reaches", func(e *engine) { e.next.Tests["m/p#TestA"].Reached = append(e.next.Tests["m/p#TestA"].Reached, "far") }},
		{"a mutant no longer accepted", func(e *engine) { delete(e.accepted, "accepted") }},
	} {
		e := build()
		c.change(e)
		if e.cachedVerdicts(nil) {
			t.Errorf("%s: reused", c.name)
		}
	}
	// What is outside the diff given needs no verdict.
	e := build()
	delete(e.next.Mutants, "far")
	changes := &gitdiff.Changes{Ranges: map[string][][2]int{"a.go": {{1, 10}}}}
	if !e.cachedVerdicts(changes) {
		t.Error("a mutant outside the diff without a verdict: not reused")
	}
}

// TestCoverageIndex: the tests that reach and infect each mutant, and the
// tests of each binary; what a binary's initialization reached counts for
// all its tests.
func TestCoverageIndex(t *testing.T) {
	next := newSnapshot()
	next.Tests["m/p#TestB"] = &TestState{Pkg: "m/p", Reached: []string{"k1", "k2"}, Infected: []string{"k1"}}
	next.Tests["m/p#TestA"] = &TestState{Pkg: "m/p", Reached: []string{"k1"}}
	next.Tests["m/q#TestQ"] = &TestState{Pkg: "m/q", Reached: []string{"k1", "init"}, Infected: []string{"init"}}
	next.Tests["m/old#TestOld"] = &TestState{Pkg: "m/old", Reached: []string{"k1"}}
	next.Binaries["m/p"] = &BinaryState{Reached: []string{"init", "k2"}, Infected: []string{"init"}}
	next.Binaries["m/old"] = &BinaryState{Reached: []string{"init"}}
	tested := &listPkg{TestGoFiles: []string{"x_test.go"}}
	e := &engine{next: next, order: []string{"m/p"},
		pkgs: map[string]*pkgData{"m/p": {list: tested, files: []*FileState{{Mutants: []instrument.Mutant{{Key: "k1"}, {Key: "init"}}}}}, "m/q": {list: tested}, "m/old": {list: &listPkg{}}}}
	c := e.coverageIndex()
	if got := fmt.Sprint(c.reached); got != "map[init:[m/p#TestA m/p#TestB m/q#TestQ] k1:[m/p#TestA m/p#TestB m/q#TestQ] k2:[m/p#TestA m/p#TestB]]" {
		t.Errorf("reached %s", got)
	}
	if got := fmt.Sprint(c.infected); got != "map[init:[m/p#TestA m/p#TestB m/q#TestQ] k1:[m/p#TestB]]" {
		t.Errorf("infected %s", got)
	}
	if got := fmt.Sprint(c.testsOf); got != "map[m/p:[m/p#TestA m/p#TestB] m/q:[m/q#TestQ]]" {
		t.Errorf("tests of binaries %s", got)
	}
}

// TestTimeouts: a run's time limit is twice its tests' dry-run time with the
// binary's startup, scaled by the 90th percentile of the slowdowns of
// passing runs of a second or more, plus 5 s.
func TestTimeouts(t *testing.T) {
	setSlowTest(t, 1)
	next := newSnapshot()
	next.Binaries["m/p"] = &BinaryState{Startup: 0.5}
	e := &engine{next: next}
	if got := e.timeout("m/p", 2); got != 10*time.Second {
		t.Errorf("no slowdown seen: %s", got)
	}
	if got := e.timeout("m/q", 2); got != 9*time.Second {
		t.Errorf("a binary without a dry run: %s", got)
	}
	e.observe("m/q", 0.99, 50*time.Second) // under a second: not counted
	e.observe("m/p", 0.5, 30*time.Second)  // 1 s with the startup: 30 times slower
	if got := e.timeout("m/p", 2); got != 155*time.Second {
		t.Errorf("one slowdown of 30: %s", got)
	}
	for _, f := range []float64{0.5, 2, 2, 2, 2, 2, 2, 2, 2} {
		e.observe("m/q", 1, time.Duration(f*float64(time.Second)))
	}
	// Ten slowdowns, 0.5 to 30: the 90th percentile is the tenth, 30.
	if fmt.Sprint(e.slowdowns) != "[0.5 2 2 2 2 2 2 2 2 30]" {
		t.Errorf("slowdowns %v", e.slowdowns)
	}
	e.observe("m/q", 1, 3*time.Second)
	// Eleven: the tenth, 3.
	if got := e.timeout("m/q", 1); got != 11*time.Second {
		t.Errorf("slowdowns %v: %s", e.slowdowns, got)
	}
	e.slowdowns = []float64{0.2, 0.5}
	if got := e.timeout("m/q", 1); got != 7*time.Second {
		t.Errorf("only speedups: %s", got)
	}
}

// TestNeedsLock: runs of a binary given to --serial are never in parallel,
// nor runs of tests that ran code of a --serial-on package.
func TestNeedsLock(t *testing.T) {
	next := newSnapshot()
	next.Tests["m/p#TestShared"] = &TestState{Scopes: []string{"p/p.go#F", "db/db.go#Open"}}
	next.Tests["m/p#TestOwn"] = &TestState{Scopes: []string{"p/p.go#F", "db/sub/x.go#G"}}
	e := &engine{next: next, serialAll: map[string]bool{"m/serial": true}, sharedDirs: map[string]bool{"db": true}}
	for _, c := range []struct {
		pkg   string
		names []string
		want  bool
	}{
		{"m/serial", nil, true},
		{"m/p", []string{"TestOwn"}, false},
		{"m/p", []string{"TestGone", "TestOwn", "TestShared"}, true},
	} {
		if got := e.needsLock(c.pkg, c.names); got != c.want {
			t.Errorf("%s %v: %v", c.pkg, c.names, got)
		}
	}
	e.sharedDirs = nil
	if e.needsLock("m/p", []string{"TestShared"}) {
		t.Error("no --serial-on: locked")
	}
}

// TestLocksFree: a job whose --serial binary's lock is held waits behind
// the others; one that takes no lock never does.
func TestLocksFree(t *testing.T) {
	next := newSnapshot()
	next.Tests["m/serial#TestA"] = &TestState{Pkg: "m/serial", Name: "TestA"}
	next.Tests["m/p#TestB"] = &TestState{Pkg: "m/p", Name: "TestB"}
	e := &engine{next: next, serialAll: map[string]bool{"m/serial": true}}
	serial := map[string]*sync.Mutex{"m/serial": {}, "m/p": {}}
	both := &job{cands: []string{"m/p#TestB", "m/serial#TestA"}}
	own := &job{cands: []string{"m/p#TestB"}}
	if !e.locksFree(both, serial) {
		t.Error("no lock held: not free")
	}
	serial["m/serial"].Lock()
	if e.locksFree(both, serial) || !e.locksFree(own, serial) {
		t.Errorf("the serial binary's lock held: free %v %v", e.locksFree(both, serial), e.locksFree(own, serial))
	}
	serial["m/p"].Lock() // not a --serial binary: its lock is not its tests'
	if !e.locksFree(own, serial) {
		t.Error("a binary that is not serial: not free")
	}
}

// TestInShard: every key is in exactly one shard of n; all are without
// shards.
func TestInShard(t *testing.T) {
	for _, key := range []string{"0000000000000000", "ffffffffffffffff", "3b8e90fa25604366", "12345678"} {
		for _, n := range []int{2, 3, 7} {
			in := 0
			for k := 1; k <= n; k++ {
				if inShard(key, k, n) {
					in++
				}
			}
			if in != 1 || !inShard(key, 1, 1) || !inShard(key, 0, 0) {
				t.Errorf("%s in %d of %d shards", key, in, n)
			}
		}
	}
}

// TestBeyond: what a verdict keeps beyond its tests' fingerprints: what not
// every covering test hashes (its functions, its binary's initialization and
// reads), for a kill by a test what the killer's does not; all of it when
// none of the tests is left.
func TestBeyond(t *testing.T) {
	e := &engine{next: newSnapshot(), scopeHash: map[string]string{"f": "hf", "g": "hg", "i": "hi"}}
	e.next.Tests["p#A"] = &TestState{Pkg: "p", Scopes: []string{"f"}}
	e.next.Tests["p#B"] = &TestState{Pkg: "p", Scopes: []string{"f", "g", "g"}}
	e.next.Tests["q#C"] = &TestState{Pkg: "q", Scopes: []string{"g"}}
	e.next.Binaries["p"] = &BinaryState{Scopes: []string{"i"}, Reads: map[string]string{"a.txt": "x"}}
	e.next.Binaries["q"] = &BinaryState{Reads: map[string]string{"b.txt": "y"}}
	hash := func(s string) string { return e.scopeHash[s] }
	in := map[string]bool{"f": true, "g": true, "i": true}
	for _, c := range []struct {
		st   *MutantState
		want string
	}{
		{&MutantState{Status: Survived, Covering: map[string]string{"p#A": "", "p#B": ""}}, "map[g:hg]"},
		{&MutantState{Status: Survived, Covering: map[string]string{"p#A": "", "q#C": ""}}, "map[f:hf g:hg i:hi]"},
		{&MutantState{Status: Killed, Killer: "p#B", Covering: map[string]string{"p#B": ""}}, "map[]"},
		{&MutantState{Status: Killed, Killer: "p#A", Covering: map[string]string{"p#A": ""}}, "map[g:hg]"},
		{&MutantState{Status: Survived, Covering: map[string]string{"p#gone": ""}}, "map[f:hf g:hg i:hi]"},
	} {
		if got := fmt.Sprint(e.beyond(in, c.st, e.scopesOf, hash)); got != c.want {
			t.Errorf("%+v: %s, want %s", c.st, got, c.want)
		}
	}
	reads := map[string]bool{"a.txt": true, "b.txt": true}
	if got := fmt.Sprint(e.beyond(reads, &MutantState{Status: Survived, Covering: map[string]string{"p#A": "", "q#C": ""}}, e.readsOf, func(k string) string { return "h" + k })); got != "map[a.txt:ha.txt b.txt:hb.txt]" {
		t.Errorf("reads of two binaries: %s", got)
	}
	if got := fmt.Sprint(e.beyond(reads, &MutantState{Status: Survived, Covering: map[string]string{"p#A": ""}}, e.readsOf, func(k string) string { return "h" + k })); got != "map[b.txt:hb.txt]" {
		t.Errorf("reads of one binary: %s", got)
	}
	if got := fmt.Sprint(e.beyond(map[string]bool{"x": true}, &MutantState{Status: Survived}, e.scopesOf, hash)); got != "map[x:]" {
		t.Errorf("no covering test: %s", got)
	}
	if e.readsOf(&TestState{Pkg: "none"}) != nil {
		t.Error("reads of a binary not known")
	}
}

// TestTestsUpTo: the tests go test runs up to a test, and their dry-run
// seconds: the tests, then the fuzz targets' seeds, then the examples, each
// in the order of the source.
func TestTestsUpTo(t *testing.T) {
	e := &engine{next: newSnapshot(), pkgs: map[string]*pkgData{"p": {tests: []*TestState{
		{Name: "TestA"}, {Name: "ExampleX"}, {Name: "FuzzF"}, {Name: "TestB"}, {Name: "TestC"}, {Name: "FuzzG"}, {Name: "ExampleY"},
	}}}}
	for name, d := range map[string]float64{"TestA": 1, "TestC": 2, "FuzzF": 4, "ExampleX": 8} {
		e.next.Tests[testID("p", name)] = &TestState{Pkg: "p", Name: name, Duration: d}
	}
	names := []string{"ExampleX", "TestC", "FuzzF", "TestA", "TestB", "FuzzG", "ExampleY"}
	for _, c := range []struct {
		test, want string
		secs       float64
	}{
		{"TestA", "[TestA]", 1},
		{"TestB", "[TestA TestB]", 1},
		{"TestC", "[TestC TestA TestB]", 3},
		{"FuzzF", "[TestC FuzzF TestA TestB]", 7},
		{"FuzzG", "[TestC FuzzF TestA TestB FuzzG]", 7},
		{"ExampleX", "[ExampleX TestC FuzzF TestA TestB FuzzG]", 15},
		{"ExampleY", "[ExampleX TestC FuzzF TestA TestB FuzzG ExampleY]", 15},
	} {
		got, secs := e.testsUpTo("p", names, c.test)
		if fmt.Sprint(got) != c.want || secs != c.secs {
			t.Errorf("up to %s: %v %v, want %s %v", c.test, got, secs, c.want, c.secs)
		}
	}
}

// TestReadEntered: the scopes a mutant run entered, from "<file> <probe>"
// lines (a file name can hold spaces); a line that names no known scope
// adds nothing; the code m.Run() returned, the last "ran" line's. A run is
// blind with no file, with no "ran" line (m.Run() did not return) or with a
// process the tests started ("child").
// TestRemoveStale: the records of the last run are gone before the next, or
// the next is not taken for complete.
func TestRemoveStale(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "0")
	if err := os.WriteFile(path, []byte("ran 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if removed := removeStale(path); !removed || !removeStale(path) { // and then none
		t.Error("a file removed, or none, is not gone")
	}
	if err := os.WriteFile(path, []byte("ran 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if err := os.WriteFile(filepath.Join(dir, "probe"), nil, 0o644); err == nil {
		t.Skip("the directory is writable anyway (root, an ACL)")
	}
	if removeStale(path) {
		t.Error("a file that stays is gone")
	}
}

// TestReadEntered: the scopes a run entered, and its marks. A scope's line
// is a file key, which ends in .go and can hold spaces, even begin as a
// mark does (a file "fail x.go" at the module's root, which go builds), and
// a number.
func TestReadEntered(t *testing.T) {
	scopes := func(keys ...string) []instrument.Scope {
		var out []instrument.Scope
		for i, k := range keys {
			out = append(out, instrument.Scope{Key: k, Probe: i})
		}
		return out
	}
	e := &engine{fileByRel: map[string]*FileState{
		"a b/c d.go": {Scopes: append(scopes("a b/c d.go#F", "a b/c d.go#G"), instrument.Scope{Key: "a b/c d.go#var:x", Probe: -1})},
		"e.go":       {Scopes: scopes("e.go#H")},
		"fail x.go":  {Scopes: scopes("fail x.go#I")},
		"panic y.go": {Scopes: scopes("panic y.go#J")},
	}}
	path := filepath.Join(t.TempDir(), "entered")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a b/c d.go 1\nnospace\ne.go x\ne.go -1\ne.go 1\nfail TestA/sub x\nother.go 0\nfail x.go 0\npanic y.go 0\nfail TestA\ne.go 0\nran 1\nend 12\n")
	got := map[string]bool{}
	if rec := e.readEntered(path, got); !rec.complete() || rec.ran != 1 || strings.Join(rec.fails, ",") != "TestA/sub x,TestA" || rec.panics != nil || rec.diedAt() != "" {
		t.Fatalf("complete %v, ran %d, failed %q, panics %q", rec.complete(), rec.ran, rec.fails, rec.panics)
	}
	if fmt.Sprint(got) != "map[a b/c d.go#G:true e.go#H:true fail x.go#I:true panic y.go#J:true]" {
		t.Errorf("entered %v", got)
	}
	// No m.Run() return, a child, m.Run() twice (the test log holds the
	// first call's reads); no end, an end that counts a line not there (a
	// write failed), lines after the end, an end cut short ("end 20\n"
	// written as far as "end 2", which counts the lines there).
	for _, s := range []string{"e.go 0\nend 1\n", "e.go 0\nchild\nran 0\nend 3\n", "ran x\nend 1\n", "ran 0\ne.go 1\nran 1\nend 3\n",
		"e.go 0\nran 0\n", "e.go 0\nran 0\nend 3\n", "ran 0\nend 1\ne.go 0\n", "e.go 0\nran 0\nend 2"} {
		write(s)
		if e.readEntered(path, got).complete() {
			t.Errorf("%q: complete", s)
		}
	}
	if rec := e.readEntered(filepath.Join(t.TempDir(), "none"), got); rec.complete() || rec.diedAt() != "" {
		t.Error("no file: complete, or died")
	}
	// A run go test ended at a panic: one panic, no abort, no return of
	// m.Run(), no child.
	for s, want := range map[string]string{
		"e.go 0\npanic TestA/sub\nfail TestA\n":    "TestA/sub",
		"panic TestA\n":                            "TestA",
		"panic TestA\nabort TestA\n":               "",
		"panic TestA\nabort TestA\nran 0\nend 3\n": "",
		"panic TestA\npanic TestB\n":               "",
		"panic TestA\nran 1\n":                     "",
		"child\npanic TestA\n":                     "",
		// A line without its line break, cut short: not the name the
		// runtime wrote, nor whole records.
		"e.go 0\npanic TestPac":             "",
		"panic TestPacket\nfail TestPacket": "",
	} {
		write(s)
		if rec := e.readEntered(path, got); rec.diedAt() != want {
			t.Errorf("%q: died at %q, want %q", s, rec.diedAt(), want)
		}
	}
	// The test log written out as go test was about to end at the panic.
	for s, want := range map[string]bool{
		"panic TestA/x\nfail TestA\ndying\n": true,
		"panic TestA/x\nfail TestA\n":        false,
	} {
		write(s)
		if rec := e.readEntered(path, got); rec.dying != want || rec.diedAt() != "TestA/x" {
			t.Errorf("%q: dying %v, died at %q", s, rec.dying, rec.diedAt())
		}
	}
	// The failures before m.Run() returned: TestMain's code can then run
	// tests of its own (testing.RunTests).
	write("fail TestA\nran 1\nfail ProbePrivate\ne.go 0\nend 4\n")
	if rec := e.readEntered(path, got); !rec.complete() || strings.Join(rec.fails, ",") != "TestA" {
		t.Errorf("failed %q, complete %v", rec.fails, rec.complete())
	}
}
