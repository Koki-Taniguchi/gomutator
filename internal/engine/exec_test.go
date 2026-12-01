package engine

import (
	"fmt"
	"strings"
	"testing"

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
	if len(r.Warnings) != 2 || !strings.Contains(r.Warnings[0], "accepted mutant gone1 is gone") || !strings.HasSuffix(r.Warnings[0], ": one") || !strings.HasPrefix(r.Warnings[1], AcceptedFile+": accepted mutant gone2") {
		t.Errorf("warnings %q", r.Warnings)
	}
	if len(r.Tests) != 1 || r.Tests["m/p#TestA"] == nil {
		t.Errorf("tests %v", r.Tests)
	}
	if len(r.Scopes) != 1 || r.Scopes["b.go#F"].Key != "b.go#F" {
		t.Errorf("scopes %v", r.Scopes)
	}

	// Nothing ran (every verdict from the cache): the verdicts in scope are reused.
	r = run(nil, nil)
	if r.Ran != 0 || r.Decided != 1 || r.Reused != 5 {
		t.Errorf("from the cache: ran %d, decided %d, reused %d", r.Ran, r.Decided, r.Reused)
	}
}
