package instrument

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"go/parser"
	"go/scanner"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/gomutator/internal/rtsrc"
)

var update = flag.Bool("update", false, "rewrite the golden files of TestGolden and the lock of TestCacheRev")

// TestGolden: the mutants and the instrumented code of a source with every
// kind of site, and the instrumentation of a test file with every kind of
// test, compared whole with testdata/all*.golden (go test -update rewrites
// them; review the diff). TestSwitchingRuns checks what such code
// computes, by building programs; this pins it in microseconds.
func TestGolden(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("testdata", "all.go"))
	if err != nil {
		t.Fatal(err)
	}
	res := instrumentSrc(t, string(src), nil)
	var ms strings.Builder
	keys := map[string]bool{} // one each: a node has one site, and its own path
	for _, m := range res.Mutants {
		if keys[m.Key] {
			t.Errorf("key %s twice (%s %q)", m.Key, m.Mutator, m.Replacement)
		}
		keys[m.Key] = true
		weak := ""
		if m.Weak {
			weak = " weak"
		}
		fmt.Fprintf(&ms, "%d %d:%d-%d:%d %s %s %q -> %q%s\n", m.Local, m.Line, m.Col, m.EndLine, m.EndCol, m.Func, m.Mutator, m.Original, m.Replacement, weak)
	}
	fmt.Fprintf(&ms, "\ndeclarations %s\n", res.DeclHash)
	for _, sc := range res.Scopes {
		fmt.Fprintf(&ms, "scope %s %s %s probe %d lines %d-%d local %v readers %v vars %v\n", sc.Key, sc.Name, sc.Hash, sc.Probe, sc.Line, sc.EndLine, sc.Local, sc.Readers, sc.Vars)
	}
	tsrc, err := os.ReadFile(filepath.Join("testdata", "all_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p/all_test.go", tsrc, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	tres := InstrumentTestFile(fset, "p/all_test.go", tsrc, f, rtImport, nil)
	var ts strings.Builder
	fmt.Fprintf(&ts, "TestMain %v, support %s\n", tres.HasTestMain, tres.SupportHash)
	for _, tf := range tres.Tests {
		fmt.Fprintf(&ts, "%s %s:%d %s\n", tf.Name, tf.File, tf.Line, tf.Hash)
	}
	ts.WriteString("\n")
	ts.Write(tres.Out)
	for name, got := range map[string]string{"all.mutants.golden": ms.String(), "all.out.golden": string(res.Out), "all_test.out.golden": ts.String()} {
		path := filepath.Join("testdata", name)
		if *update {
			if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got != string(want) {
			t.Errorf("%s differs (go test -run TestGolden -update rewrites it):\n%s", name, got)
		}
	}
}

// TestCacheRev holds the engine's cacheRev, with which every cache starts
// over, to the code a cache's verdicts were made with as far as it is here:
// the tokens of this package's sources and of the runtime's.
// testdata/cacherev.lock is cacheRev and their hash: another hash under the
// same cacheRev fails, and -update writes the lock once cacheRev is another.
func TestCacheRev(t *testing.T) {
	engine, err := os.ReadFile(filepath.Join("..", "engine", "engine.go"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^const cacheRev = "(\w+)"`).FindSubmatch(engine)
	if m == nil {
		t.Fatal("no cacheRev in ../engine/engine.go")
	}
	rev := string(m[1])
	h := sha256.New()
	add := func(name, src string) {
		_, _ = fmt.Fprintf(h, "\n%s\n", name)
		var s scanner.Scanner
		fset := token.NewFileSet()
		s.Init(fset.AddFile(name, -1, len(src)), []byte(src), nil, 0)
		for {
			_, tok, lit := s.Scan()
			if tok == token.EOF {
				break
			}
			_, _ = fmt.Fprintf(h, "%s %s\n", tok, lit)
		}
	}
	own, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range own {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		add(name, string(src))
	}
	add("rt.go", rtsrc.Source())
	host := rtsrc.HostFiles(rtImport)
	for _, name := range slices.Sorted(maps.Keys(host)) {
		add(name, host[name])
	}
	want := rev + " " + hex.EncodeToString(h.Sum(nil)[:8]) + "\n"
	path := filepath.Join("testdata", "cacherev.lock")
	got, _ := os.ReadFile(path)
	lockRev, _, _ := strings.Cut(string(got), " ")
	switch {
	case string(got) == want:
	case lockRev == rev:
		t.Errorf("the instrumentation or the runtime changed under cacheRev %s, and a cache made before holds verdicts of the old one: bump cacheRev in internal/engine/engine.go, then go test -run TestCacheRev -update", rev)
	case *update:
		if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
	default:
		t.Errorf("testdata/cacherev.lock is of cacheRev %s, and cacheRev is %s (go test -run TestCacheRev -update rewrites it)", lockRev, rev)
	}
}
