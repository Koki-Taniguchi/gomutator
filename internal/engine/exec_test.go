package engine

import (
	"strings"
	"testing"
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
