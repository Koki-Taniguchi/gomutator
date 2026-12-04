package instrument

import (
	"flag"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the golden files of TestGolden")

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
