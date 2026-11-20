package report

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/gomutator/internal/engine"
	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
)

func result(t *testing.T) *engine.Result {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\n\nfunc F(x int) bool {\n\treturn x > 0\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := func(key, status, reason string, in bool) *engine.MutantResult {
		return &engine.MutantResult{
			Mutant: instrument.Mutant{Key: key, File: "a.go", Scope: "a.go#F", Func: "F", Mutator: "EqualityOperator", Original: "x > 0", Replacement: "x >= 0", Line: 4, Col: 9, EndLine: 4, EndCol: 14},
			Status: status, Reason: reason, InScope: in, CoveredBy: []string{"m#TestF"},
		}
	}
	return &engine.Result{
		Root: root,
		Mutants: []*engine.MutantResult{
			m("k1", engine.Killed, "", true),
			m("k2", engine.Survived, "", true),
			m("k3", engine.Survived, engine.ReasonNotInfected, true),
			m("k4", engine.NoCoverage, "", true),
			m("k5", engine.Pending, "", false),
		},
		Tests:  map[string]*engine.TestState{"m#TestF": {Pkg: "m", Name: "TestF", File: "a_test.go", Line: 3}},
		Scopes: map[string]instrument.Scope{"a.go#F": {Key: "a.go#F", Line: 3, EndLine: 5}},
	}
}

func TestCount(t *testing.T) {
	c := Count(result(t))
	if c.Mutants != 4 || c.Killed != 1 || c.NotDetected != 1 || c.NotInfected != 1 || c.NotReached != 1 {
		t.Fatalf("counts = %+v", c)
	}
	// score = reach x strength: 1/4 = 3/4 x 1/3
	if c.Score != 25 || c.Reach != 75 || c.Strength != 33.3 {
		t.Errorf("score %v reach %v strength %v", c.Score, c.Reach, c.Strength)
	}
}

func TestText(t *testing.T) {
	var b bytes.Buffer
	Text(&b, result(t))
	out := b.String()
	for _, want := range []string{"not detected (1)", "not infected (1)", "not reached (1)", "a.go:4:9  F  EqualityOperator: x > 0 -> x >= 0  [k2]"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "[k5]") {
		t.Error("out-of-scope mutant listed")
	}
}

func TestMTE(t *testing.T) {
	path, err := MTE(t.TempDir(), result(t))
	if err != nil {
		t.Fatal(err)
	}
	var rep struct {
		SchemaVersion string `json:"schemaVersion"`
		Files         map[string]struct {
			Language string `json:"language"`
			Source   string `json:"source"`
			Mutants  []struct {
				ID, Status, StatusReason string
				CoveredBy                []string
			} `json:"mutants"`
		} `json:"files"`
		TestFiles map[string]struct {
			Tests []struct{ ID string } `json:"tests"`
		} `json:"testFiles"`
	}
	b, _ := os.ReadFile(path)
	if err := json.Unmarshal(b, &rep); err != nil {
		t.Fatal(err)
	}
	f := rep.Files["a.go"]
	if rep.SchemaVersion != "2" || f.Language != "go" || !strings.Contains(f.Source, "func F") || len(f.Mutants) != 5 {
		t.Fatalf("report = %s", b)
	}
	if f.Mutants[2].StatusReason == "" || f.Mutants[4].Status != "Pending" {
		t.Errorf("mutants = %+v", f.Mutants)
	}
	if ids := rep.TestFiles["a_test.go"].Tests; len(ids) != 1 || ids[0].ID != f.Mutants[0].CoveredBy[0] {
		t.Errorf("coveredBy does not refer to a test: %+v", rep.TestFiles)
	}
}

func TestAgent(t *testing.T) {
	var b bytes.Buffer
	if err := Agent(&b, result(t)); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Gaps []AgentGap `json:"gaps"`
	}
	if err := json.Unmarshal(b.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Gaps) != 3 || out.Gaps[0].Gap != NotDetected || !strings.Contains(out.Gaps[0].FunctionSource, "return x > 0") {
		t.Errorf("gaps = %+v", out.Gaps)
	}
}

func TestShortKeepsUTF8(t *testing.T) {
	s := short("a" + strings.Repeat("あ", 30))
	if !utf8.ValidString(s) || !strings.HasSuffix(s, "...") {
		t.Errorf("short = %q", s)
	}
	if short("abc") != "abc" {
		t.Error("short text changed")
	}
}
