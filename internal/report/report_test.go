package report

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	mrand "math/rand"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/quick"
	"time"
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
			Key: key, File: "a.go", Scope: "a.go#F", Func: "F", Mutator: "EqualityOperator", Original: "x > 0", Replacement: "x >= 0", Line: 4, Col: 9, EndLine: 4, EndCol: 14,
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
	// A survivor run via partial/kids fallback (unobserved dry-run reach) must
	// not be reported as NotReached, whereas a --only survivor with no reach
	// still is (Codex review 28, 3).
	unobs := &engine.MutantResult{Status: engine.Survived, Reason: engine.ReasonUnobserved, InScope: true}
	if got := Gap(unobs); got != NotDetected {
		t.Errorf("Gap(unobserved survivor) = %q, want %q", got, NotDetected)
	}
	onlyUnreached := &engine.MutantResult{Status: engine.Survived, InScope: true}
	if got := Gap(onlyUnreached); got != NotReached {
		t.Errorf("Gap(--only unreached survivor) = %q, want %q", got, NotReached)
	}
}

func TestText(t *testing.T) {
	var b bytes.Buffer
	if err := Text(&b, result(t)); err != nil {
		t.Fatal(err)
	}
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

// TestAgent: the gaps in scope, with the function's source, and the test
// processes started. A survivor of --only that no test reaches is not
// reached.
func TestAgent(t *testing.T) {
	r := result(t)
	r.Processes = 7
	only := *r.Mutants[1]
	only.Key, only.CoveredBy = "k6", nil
	r.Mutants = append(r.Mutants, &only)
	var b bytes.Buffer
	if err := Agent(&b, r); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Summary   Counts     `json:"summary"`
		Processes int        `json:"processes"`
		Gaps      []AgentGap `json:"gaps"`
	}
	if err := json.Unmarshal(b.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Gaps) != 4 || out.Gaps[0].Gap != NotDetected || !strings.Contains(out.Gaps[0].FunctionSource, "return x > 0") || out.Gaps[3].Gap != NotReached {
		t.Errorf("gaps = %+v", out.Gaps)
	}
	if out.Processes != 7 || out.Summary.NotReached != 2 {
		t.Errorf("processes %d, summary %+v", out.Processes, out.Summary)
	}
	if strings.Contains(b.String(), `"acceptance"`) {
		t.Errorf("unexpected acceptance section without accepted mutants: %s", b.String())
	}
}

func TestAcceptedReports(t *testing.T) {
	r := result(t)
	r.Acceptance = engine.Acceptance{Killed: []string{"k1"}, Stale: []string{"gone"}}
	const diagnostic = "cannot use nil (variable of type int) as error value"
	for i := range 22 {
		id := fmt.Sprintf("ce%02d", i)
		r.Acceptance.CompileError = append(r.Acceptance.CompileError, id)
		r.Mutants = append(r.Mutants, &engine.MutantResult{Key: id, File: "a.go", Line: i + 6, Col: 3,
			Mutator: "ErrorReturn", Status: engine.CompileError, Reason: diagnostic, InScope: true})
	}
	for i := range 21 {
		m := *r.Mutants[0]
		m.Key, m.Line = fmt.Sprintf("z%02d", i), i+28
		r.Acceptance.Killed = append(r.Acceptance.Killed, m.Key)
		r.Mutants = append(r.Mutants, &m)
	}
	var b bytes.Buffer
	if err := Text(&b, r); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"\nreview gomutator.accepted.json (22) - the mutation site no longer compiles:\n",
		"[ce00]  " + diagnostic + "\n", "[ce19]  " + diagnostic + "\n  2 more (see acceptance.compileError in --reporter agent)\n",
		"\nreview gomutator.accepted.json (22) - tests now detect the mutant:\n  a.go:4:9  EqualityOperator  [k1]\n",
		"[z18]\n  2 more (see acceptance.killed in --reporter agent)\n",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in %s", want, b.String())
		}
	}
	if strings.Contains(b.String(), "[ce20]") || strings.Contains(b.String(), "[z19]") || strings.Count(b.String(), " more (see ") != 2 {
		t.Errorf("text exceeded the limit: %s", b.String())
	}
	b.Reset()
	if err := Agent(&b, r); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Acceptance map[string][]string
		Summary    Counts
		Gaps       []AgentGap
	}
	if err := json.Unmarshal(b.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(out.Acceptance["killed"], r.Acceptance.Killed) || !slices.Equal(out.Acceptance["stale"], []string{"gone"}) ||
		!slices.Equal(out.Acceptance["compileError"], r.Acceptance.CompileError) {
		t.Errorf("agent acceptance: %v", out.Acceptance)
	}
	if out.Summary.Score != 88 || out.Summary.CompileError != 22 || len(out.Gaps) != 3 {
		t.Errorf("unexpected summary or gaps: %+v", out)
	}
	path, err := MTE(t.TempDir(), r)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rep mteReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatal(err)
	}
	if m := rep.Files["a.go"].Mutants[5]; m.Status != engine.CompileError || m.StatusReason != diagnostic || bytes.Contains(raw, []byte(`"acceptance"`)) {
		t.Errorf("mutation.json: %s", raw)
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

// TestScoreIsReachTimesStrength: score = reach x strength, each a percentage,
// up to the rounding of each to 0.1 (spec/GomutatorSpec/Score.lean).
func TestScoreIsReachTimesStrength(t *testing.T) {
	f := func(killed, timeout, notDetected, notInfected, notReached, other uint8) bool {
		res := &engine.Result{}
		add := func(n uint8, status, reason string, in bool) {
			for range n {
				res.Mutants = append(res.Mutants, &engine.MutantResult{Status: status, Reason: reason, InScope: in})
			}
		}
		add(killed, engine.Killed, "", true)
		add(timeout, engine.Timeout, "", true)
		add(notDetected, engine.Survived, "", true)
		add(notInfected, engine.Survived, engine.ReasonNotInfected, true)
		add(notReached, engine.NoCoverage, "", true)
		add(other, engine.CompileError, "", true) // not valid
		add(other, engine.Ignored, "accepted: x", true)
		add(other, engine.Killed, "", false) // out of scope
		c := Count(res)
		pctOK := func(x float64) bool { return 0 <= x && x <= 100 }
		if !pctOK(c.Score) || !pctOK(c.Reach) || !pctOK(c.Strength) {
			return false
		}
		if c.Killed+c.Timeout+c.NotDetected+c.NotInfected+c.NotReached+c.CompileError+c.Ignored != c.Mutants {
			return false
		}
		return math.Abs(c.Score-c.Reach*c.Strength/100) <= 0.151
	}
	if err := quick.Check(f, quickConfig(t, quick.Config{})); err != nil {
		t.Error(err)
	}
}

// quickConfig makes quick.Check try the same inputs on every run: mutation
// testing and the reuse of its verdicts take a test's result to depend only
// on the code. PBT_SEED (an integer) picks other inputs.
func quickConfig(t *testing.T, c quick.Config) *quick.Config {
	t.Helper()
	seed, err := strconv.ParseInt(cmp.Or(os.Getenv("PBT_SEED"), "0"), 10, 64)
	if err != nil {
		t.Fatalf("PBT_SEED: %v", err)
	}
	c.Rand = mrand.New(mrand.NewSource(seed))
	return &c
}

// TestTextWhole: the whole summary: the scope of the run, the pending and
// accepted mutants when there are any, the timing, the warnings, and every
// undetected mutant under its gap.
func TestTextWhole(t *testing.T) {
	r := result(t)
	r.Mutants[4].InScope = true
	r.Mutants = append(r.Mutants, &engine.MutantResult{Key: "k6", File: "a.go", Func: "F", Status: engine.Ignored, InScope: true})
	r.Since = "main"
	r.Ran, r.Reused, r.Decided, r.Processes = 3, 2, 1, 7
	r.Timing = engine.Timing{Total: 1500 * time.Millisecond, List: 100 * time.Millisecond, Instrument: 200 * time.Millisecond,
		Build: 300 * time.Millisecond, DryRun: 400 * time.Millisecond, Mutants: 500 * time.Millisecond}
	r.Warnings = []string{"w1", "w2"}
	want := "gomutator " + engine.Version + ": 6 mutants (in git diff main)\n" +
		"  killed 1, timeout 0, not detected 1, not infected 1, not reached 1, compile error 0, pending 1, accepted 1\n" +
		"  score 25.0% = reach 75.0% x strength 33.3%\n" +
		"  ran 3, reused 2, decided without running 1; 7 processes; 1.50s (list 0.10s, instrument 0.20s, build 0.30s, dry run 0.40s, mutants 0.50s)\n" +
		"  warning: w1\n  warning: w2\n" +
		"\nnot detected (1) - " + fixes[NotDetected] + ":\n  a.go:4:9  F  EqualityOperator: x > 0 -> x >= 0  [k2]\n" +
		"\nnot infected (1) - " + fixes[NotInfected] + ":\n  a.go:4:9  F  EqualityOperator: x > 0 -> x >= 0  [k3]\n" +
		"\nnot reached (1) - " + fixes[NotReached] + ":\n  a.go:4:9  F  EqualityOperator: x > 0 -> x >= 0  [k4]\n"
	var b bytes.Buffer
	if err := Text(&b, r); err != nil {
		t.Fatal(err)
	}
	if b.String() != want {
		t.Errorf("summary:\n%s\nwant:\n%s", b.String(), want)
	}
	if !strings.HasPrefix(fixes[NotDetected], "tests run it but none fails") || !strings.HasPrefix(fixes[NotInfected], "tests run it but never") ||
		!strings.HasPrefix(fixes[NotReached], "no test runs it") {
		t.Errorf("fixes %q", fixes)
	}

	r = result(t)
	r.Only = true
	r.Since, r.Shard = "main", "2/4"
	b.Reset()
	if err := Text(&b, r); err != nil {
		t.Fatal(err)
	}
	first, _, _ := strings.Cut(b.String(), "\n")
	second := strings.Split(b.String(), "\n")[1]
	if first != "gomutator "+engine.Version+": 4 mutants (--only)" || strings.Contains(second, "pending") || strings.Contains(second, "accepted") {
		t.Errorf("--only summary:\n%s", b.String())
	}
	r.Only, r.Since, r.Shard = false, "", ""
	b.Reset()
	if err := Text(&b, r); err != nil {
		t.Fatal(err)
	}
	if first, _, _ := strings.Cut(b.String(), "\n"); first != "gomutator "+engine.Version+": 4 mutants" {
		t.Errorf("first line %q", first)
	}
	r.Since, r.Shard = "main", "2/4"
	b.Reset()
	if err := Text(&b, r); err != nil {
		t.Fatal(err)
	}
	if first, _, _ := strings.Cut(b.String(), "\n"); first != "gomutator "+engine.Version+": 4 mutants (in git diff main) (shard 2/4)" {
		t.Errorf("first line with a shard %q", first)
	}
}

// TestTextSections: a gap without mutants in scope has no section, and the
// sections after it are still written; a mutant out of scope is not listed.
func TestTextSections(t *testing.T) {
	r := result(t)
	r.Mutants[1].InScope = false // the only one not detected
	var b bytes.Buffer
	if err := Text(&b, r); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	if strings.Contains(out, "not detected (") || strings.Contains(out, "[k2]") || !strings.Contains(out, "not infected (1)") || !strings.Contains(out, "not reached (1)") {
		t.Errorf("sections:\n%s", out)
	}
	b.Reset()
	if err := Agent(&b, r); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), `"k2"`) {
		t.Errorf("agent report lists a mutant out of scope:\n%s", b.String())
	}
}

// TestMTEUnwritable: a report directory that cannot be made is an error.
func TestMTEUnwritable(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := MTE(filepath.Join(file, "dir"), result(t)); err == nil {
		t.Error("no error for a directory under a file")
	}
}

// TestAgentSourceBounds: the source of a function on the first line, and of
// one on the last line of a file without a final line break.
func TestAgentSourceBounds(t *testing.T) {
	r := result(t)
	if err := os.WriteFile(filepath.Join(r.Root, "a.go"), []byte("package a; func F(x int) bool { return x > 0 }"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.Scopes["a.go#F"] = instrument.Scope{Key: "a.go#F", Line: 1, EndLine: 1}
	var b bytes.Buffer
	if err := Agent(&b, r); err != nil {
		t.Fatal(err)
	}
	var out struct{ Gaps []AgentGap }
	if err := json.Unmarshal(b.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	for _, g := range out.Gaps {
		if g.FunctionSource != "package a; func F(x int) bool { return x > 0 }" {
			t.Errorf("gap %s: source %q", g.ID, g.FunctionSource)
		}
	}
}

// TestPct: a percentage is rounded half up to 0.1, and 0 of none.
func TestPct(t *testing.T) {
	for _, c := range []struct {
		a, b int
		want float64
	}{{0, 0, 0}, {1, 16, 6.3}, {2, 3, 66.7}, {1, 3, 33.3}, {3, 3, 100}, {1, 2000, 0.1}, {1, 2001, 0}, {3_000_000, 3_000_000, 100}} {
		if got := pct(c.a, c.b); got != c.want {
			t.Errorf("pct(%d, %d) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// TestCountWithoutMutants: no percentage without mutants to divide by.
func TestCountWithoutMutants(t *testing.T) {
	if c := Count(&engine.Result{}); c != (Counts{}) {
		t.Errorf("no mutants: %+v", c)
	}
	c := Count(&engine.Result{Mutants: []*engine.MutantResult{{Status: engine.NoCoverage, InScope: true}}})
	if c.Score != 0 || c.Reach != 0 || c.Strength != 0 || c.NotReached != 1 {
		t.Errorf("none reached: %+v", c)
	}
}

// TestShortBoundary: 60 bytes stay; longer is cut to 57 and "...", not
// inside a character.
func TestShortBoundary(t *testing.T) {
	s60 := strings.Repeat("a", 60)
	if short(s60) != s60 {
		t.Error("60 bytes cut")
	}
	if got := short(s60 + "b"); got != strings.Repeat("a", 57)+"..." {
		t.Errorf("61 bytes: %q", got)
	}
	if got := short(strings.Repeat("a", 56) + "あいう"); got != strings.Repeat("a", 56)+"..." {
		t.Errorf("cut inside a character: %q", got)
	}
}

// TestMTEWhole: the thresholds, the framework, each mutant's location,
// duration and reason, and the tests by file in the order of their ids.
func TestMTEWhole(t *testing.T) {
	r := result(t)
	r.Mutants[0].Duration = 1.5
	r.Mutants[0].KilledBy = []string{"m#TestF"}
	r.Tests["m#TestB"] = &engine.TestState{Name: "TestB", File: "b_test.go", Line: 7}
	r.Tests["m#TestA"] = &engine.TestState{Name: "TestA", File: "a_test.go", Line: 9}
	for _, n := range []string{"TestC", "TestD", "TestE", "TestG", "TestH"} {
		r.Tests["m#"+n] = &engine.TestState{Name: n, File: "c_test.go", Line: 1}
	}
	path, err := MTE(filepath.Join(t.TempDir(), "new", "dir"), r)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rep mteReport
	if err := json.Unmarshal(b, &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Thresholds["high"] != 80 || rep.Thresholds["low"] != 60 || rep.Framework["name"] != "gomutator" ||
		rep.Framework["version"] != engine.Version || rep.ProjectRoot != r.Root {
		t.Errorf("report: %s", b)
	}
	ms := rep.Files["a.go"].Mutants
	if m := ms[0]; m.Duration != 1500 || m.MutatorName != "EqualityOperator" || m.Replacement != "x >= 0" ||
		m.Location.Start != (mtePos{4, 9}) || *m.Location.End != (mtePos{4, 14}) || len(m.KilledBy) != 1 || m.StatusReason != "" {
		t.Errorf("killed mutant: %+v", m)
	}
	for i, m := range ms {
		if (m.StatusReason != "") != (i == 2) {
			t.Errorf("mutant %d: reason %q", i, m.StatusReason)
		}
	}
	// Any other reason, as it is: an accepted mutant's, a timeout's.
	r.Mutants[1].Status, r.Mutants[1].Reason = engine.Timeout, engine.ReasonHitLimit
	if path, err = MTE(filepath.Join(t.TempDir(), "again"), r); err != nil {
		t.Fatal(err)
	}
	if b, err = os.ReadFile(path); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"statusReason":"hit limit"`) {
		t.Errorf("a timeout's reason: %s", b)
	}
	var tests []string
	for _, f := range []string{"a_test.go", "b_test.go", "c_test.go"} {
		for _, tt := range rep.TestFiles[f].Tests {
			tests = append(tests, f+" "+tt.ID+" "+tt.Name+" "+strconv.Itoa(tt.Location.Start.Line)+":"+strconv.Itoa(tt.Location.Start.Column))
		}
	}
	if strings.Join(tests, ", ") != "a_test.go m#TestA TestA 9:1, a_test.go m#TestF TestF 3:1, b_test.go m#TestB TestB 7:1, "+
		"c_test.go m#TestC TestC 1:1, c_test.go m#TestD TestD 1:1, c_test.go m#TestE TestE 1:1, c_test.go m#TestG TestG 1:1, c_test.go m#TestH TestH 1:1" {
		t.Errorf("tests: %v", tests)
	}
}

// TestAgentWhole: each gap with its fix and the source of its function, and
// the warnings, indented JSON; no source when the scope's lines are not in
// the file.
func TestAgentWhole(t *testing.T) {
	r := result(t)
	r.Warnings = []string{"p: left out"}
	var b bytes.Buffer
	if err := Agent(&b, r); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(b.String(), "{\n  \"summary\": {") {
		t.Errorf("not indented: %.40q", b.String())
	}
	var out struct {
		Warnings []string   `json:"warnings"`
		Gaps     []AgentGap `json:"gaps"`
	}
	if err := json.Unmarshal(b.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Warnings) != 1 || out.Warnings[0] != "p: left out" {
		t.Errorf("warnings %q", out.Warnings)
	}
	for _, g := range out.Gaps {
		if g.FunctionSource != "func F(x int) bool {\n\treturn x > 0\n}" || g.Fix != fixes[g.Gap] {
			t.Errorf("gap %s: source %q, fix %q", g.ID, g.FunctionSource, g.Fix)
		}
	}
	for _, sc := range []instrument.Scope{{Key: "a.go#F", Line: 0, EndLine: 2}, {Key: "a.go#F", Line: 3, EndLine: 9}} {
		r.Scopes["a.go#F"] = sc
		b.Reset()
		if err := Agent(&b, r); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(b.String(), "functionSource") {
			t.Errorf("lines %d-%d: a source", sc.Line, sc.EndLine)
		}
	}
}

// TestOperandRoles: of two mutants that replace alike (the left and the
// right operand alone of at() && at()), the replacement is the code each
// runs; the role tells them apart, in front in the text, as the MTE
// description, and as its own field for agents.
func TestOperandRoles(t *testing.T) {
	r := result(t)
	m := r.Mutants[1] // not detected
	m.Mutator, m.Original, m.Replacement, m.Role = "LogicalOperator", "at() && at()", "at()", "left operand"
	var b bytes.Buffer
	if err := Text(&b, r); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "LogicalOperator: at() && at() -> left operand: at()  [k2]") {
		t.Errorf("text:\n%s", b.String())
	}
	path, err := MTE(t.TempDir(), r)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rep mteReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatal(err)
	}
	if got := rep.Files["a.go"].Mutants[1]; got.Replacement != "at()" || got.Description != "left operand alone" {
		t.Errorf("MTE mutant: replacement %q, description %q", got.Replacement, got.Description)
	}
	if got := rep.Files["a.go"].Mutants[0]; got.Description != "" {
		t.Errorf("MTE mutant with no role: description %q", got.Description)
	}
	b.Reset()
	if err := Agent(&b, r); err != nil {
		t.Fatal(err)
	}
	var out struct{ Gaps []AgentGap }
	if err := json.Unmarshal(b.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if g := out.Gaps[0]; g.ID != "k2" || g.Replacement != "at()" || g.Role != "left operand" {
		t.Errorf("agent gap: %+v", g)
	}
}
