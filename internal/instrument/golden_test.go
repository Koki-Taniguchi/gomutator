package instrument

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the golden files of TestGolden")

// TestGolden: the mutants and the instrumented code of a source with every
// kind of site, compared whole with testdata/all.*.golden (go test -update
// rewrites them; review the diff). TestSwitchingRuns checks what such code
// computes, by building programs; this pins it in microseconds.
func TestGolden(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("testdata", "all.go"))
	if err != nil {
		t.Fatal(err)
	}
	res := instrumentSrc(t, string(src), nil)
	var ms strings.Builder
	for _, m := range res.Mutants {
		weak := ""
		if m.Weak {
			weak = " weak"
		}
		fmt.Fprintf(&ms, "%d %d:%d-%d:%d %s %s %q -> %q%s\n", m.Local, m.Line, m.Col, m.EndLine, m.EndCol, m.Func, m.Mutator, m.Original, m.Replacement, weak)
	}
	for name, got := range map[string]string{"all.mutants.golden": ms.String(), "all.out.golden": string(res.Out)} {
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
