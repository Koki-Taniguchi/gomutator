// Package report writes the results of a run: a text summary, the
// mutation-testing-elements JSON report (schema v2, the format StrykerJS
// emits) and a compact JSON for coding agents.
package report

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/gomutator/internal/engine"
)

// Gap names where the tests stopped short for an undetected mutant.
const (
	NotDetected = "not detected"
	NotInfected = "not infected"
	NotReached  = "not reached"
)

var fixes = map[string]string{
	NotDetected: "tests run it but none fails: strengthen an assertion, or accept it as an equivalent mutant",
	NotInfected: "tests run it but never with a value it changes: add an input (a boundary, another case)",
	NotReached:  "no test runs it: add a test case",
}

// Gap returns the gap of an undetected mutant, or "".
func Gap(m *engine.MutantResult) string {
	switch {
	case m.Status == engine.NoCoverage:
		return NotReached
	case m.Reason == engine.ReasonNotInfected: // a survivor's reason only
		return NotInfected
	case m.Status == engine.Survived && len(m.CoveredBy) == 0 && m.Reason != engine.ReasonUnobserved:
		return NotReached // run by --only, though no test reaches it
	case m.Status == engine.Survived:
		return NotDetected
	}
	return ""
}

// Counts summarizes the mutants in scope.
type Counts struct {
	Mutants      int     `json:"mutants"`
	Killed       int     `json:"killed"`
	Timeout      int     `json:"timeout"`
	NotDetected  int     `json:"notDetected"`
	NotInfected  int     `json:"notInfected"`
	NotReached   int     `json:"notReached"`
	CompileError int     `json:"compileError"`
	Pending      int     `json:"pending"`
	Ignored      int     `json:"ignored"`  // accepted as equivalent
	Score        float64 `json:"score"`    // detected / valid, percent
	Reach        float64 `json:"reach"`    // reached / valid, percent
	Strength     float64 `json:"strength"` // detected / reached, percent
}

// Count counts the in-scope mutants of r.
func Count(r *engine.Result) Counts {
	var c Counts
	for _, m := range r.Mutants {
		if !m.InScope {
			continue
		}
		c.Mutants++
		switch m.Status {
		case engine.Killed:
			c.Killed++
		case engine.Timeout:
			c.Timeout++
		case engine.CompileError:
			c.CompileError++
		case engine.Pending:
			c.Pending++
		case engine.Ignored:
			c.Ignored++
		}
		switch Gap(m) {
		case NotDetected:
			c.NotDetected++
		case NotInfected:
			c.NotInfected++
		case NotReached:
			c.NotReached++
		}
	}
	valid := c.Killed + c.Timeout + c.NotDetected + c.NotInfected + c.NotReached
	reached := valid - c.NotReached
	c.Score = pct(c.Killed+c.Timeout, valid)
	c.Reach = pct(reached, valid)
	c.Strength = pct(c.Killed+c.Timeout, reached)
	return c
}

// pct is a of b in percent, rounded half up to 0.1; 0 of none.
func pct(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return float64((int64(a)*1000+int64(b)/2)/int64(b)) / 10 // int64: no overflow on 32 bits
}

// Text writes the summary.
func Text(out io.Writer, r *engine.Result) error {
	w := new(strings.Builder)
	c := Count(r)
	scope := ""
	switch {
	case r.Only:
		scope = " (--only)"
	case r.Since != "":
		scope = fmt.Sprintf(" (in git diff %s)", r.Since)
	}
	if r.Shard != "" && !r.Only {
		scope += fmt.Sprintf(" (shard %s)", r.Shard)
	}
	fmt.Fprintf(w, "gomutator %s: %d mutants%s\n", engine.Version, c.Mutants, scope)
	fmt.Fprintf(w, "  killed %d, timeout %d, not detected %d, not infected %d, not reached %d, compile error %d",
		c.Killed, c.Timeout, c.NotDetected, c.NotInfected, c.NotReached, c.CompileError)
	if c.Pending > 0 {
		fmt.Fprintf(w, ", pending %d", c.Pending)
	}
	if c.Ignored > 0 {
		fmt.Fprintf(w, ", accepted %d", c.Ignored)
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "  score %.1f%% = reach %.1f%% x strength %.1f%%\n", c.Score, c.Reach, c.Strength)
	t := r.Timing
	fmt.Fprintf(w, "  ran %d, reused %d, decided without running %d; %d processes; %.2fs (list %.2fs, instrument %.2fs, build %.2fs, dry run %.2fs, mutants %.2fs)\n",
		r.Ran, r.Reused, r.Decided, r.Processes, t.Total.Seconds(), t.List.Seconds(), t.Instrument.Seconds(), t.Build.Seconds(), t.DryRun.Seconds(), t.Mutants.Seconds())
	for _, warn := range r.Warnings {
		fmt.Fprintf(w, "  warning: %s\n", warn)
	}
	acceptedList(w, r, r.Acceptance.CompileError, "compileError", "the mutation site no longer compiles")
	acceptedList(w, r, r.Acceptance.Killed, "killed", "tests now detect the mutant")
	for _, gap := range []string{NotDetected, NotInfected, NotReached} {
		var ms []*engine.MutantResult
		for _, m := range r.Mutants {
			if m.InScope && Gap(m) == gap {
				ms = append(ms, m)
			}
		}
		if len(ms) == 0 {
			continue
		}
		fmt.Fprintf(w, "\n%s (%d) - %s:\n", gap, len(ms), fixes[gap])
		for _, m := range ms {
			fmt.Fprintf(w, "  %s:%d:%d  %s  %s: %s -> %s  [%s]\n", m.File, m.Line, m.Col, m.Func, m.Mutator, short(m.Original), short(m.Shown()), m.Key)
		}
	}
	_, err := io.WriteString(out, w.String())
	return err
}

// acceptedList shows the locations in source order. The agent report
// carries all the ids, including those beyond the text limit.
func acceptedList(w *strings.Builder, r *engine.Result, ids []string, field, why string) {
	if len(ids) == 0 {
		return
	}
	fmt.Fprintf(w, "\nreview %s (%d) - %s:\n", engine.AcceptedFile, len(ids), why)
	const limit = 20
	shown := 0
	for _, m := range r.Mutants {
		if _, ok := slices.BinarySearch(ids, m.Key); !ok {
			continue
		}
		if shown == limit {
			fmt.Fprintf(w, "  %d more (see acceptance.%s in --reporter agent)\n", len(ids)-limit, field)
			break
		}
		fmt.Fprintf(w, "  %s:%d:%d  %s  [%s]", m.File, m.Line, m.Col, m.Mutator, m.Key)
		if m.Reason != "" {
			fmt.Fprintf(w, "  %s", m.Reason)
		}
		fmt.Fprintln(w)
		shown++
	}
}

func short(s string) string {
	if len(s) <= 60 {
		return s
	}
	n := 57
	for !utf8.RuneStart(s[n]) { // within 3 bytes: s is source text, UTF-8
		n--
	}
	return s[:n] + "..."
}

// mutation-testing-elements schema v2
type mteReport struct {
	SchemaVersion string                  `json:"schemaVersion"`
	Thresholds    map[string]int          `json:"thresholds"`
	ProjectRoot   string                  `json:"projectRoot"`
	Files         map[string]*mteFile     `json:"files"`
	TestFiles     map[string]*mteTestFile `json:"testFiles"`
	Framework     map[string]string       `json:"framework"`
}

type mteFile struct {
	Language string       `json:"language"`
	Source   string       `json:"source"`
	Mutants  []*mteMutant `json:"mutants"`
}

type mtePos struct {
	Line   int `json:"line"`
	Column int `json:"column"`
}

type mteLoc struct {
	Start mtePos  `json:"start"`
	End   *mtePos `json:"end,omitempty"`
}

type mteMutant struct {
	ID           string   `json:"id"`
	MutatorName  string   `json:"mutatorName"`
	Replacement  string   `json:"replacement"`
	Description  string   `json:"description,omitempty"` // the role of a replacement shown alike
	Location     mteLoc   `json:"location"`
	Status       string   `json:"status"`
	StatusReason string   `json:"statusReason,omitempty"`
	KilledBy     []string `json:"killedBy,omitempty"`
	CoveredBy    []string `json:"coveredBy,omitempty"`
	Duration     int      `json:"duration,omitempty"`
}

type mteTestFile struct {
	Tests []*mteTest `json:"tests"`
}

type mteTest struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Location *mteLoc `json:"location,omitempty"`
}

// description returns the MTE description of a mutant with role ("left
// operand alone"), "" for one without: the replacement is its code.
func description(role string) string {
	if role == "" {
		return ""
	}
	return role + " alone"
}

// MTE writes mutation.json (mutation-testing-elements schema v2) into dir.
// Mutants outside the run's scope are Pending.
func MTE(dir string, r *engine.Result) (string, error) {
	rep := &mteReport{
		SchemaVersion: "2",
		Thresholds:    map[string]int{"high": 80, "low": 60},
		ProjectRoot:   r.Root,
		Files:         map[string]*mteFile{},
		TestFiles:     map[string]*mteTestFile{},
		Framework:     map[string]string{"name": "gomutator", "version": engine.Version},
	}
	for _, m := range r.Mutants {
		f := rep.Files[m.File]
		if f == nil {
			src, _ := os.ReadFile(filepath.Join(r.Root, filepath.FromSlash(m.File)))
			f = &mteFile{Language: "go", Source: string(src)}
			rep.Files[m.File] = f
		}
		mm := &mteMutant{
			ID: m.Key, MutatorName: m.Mutator, Replacement: m.Replacement, Description: description(m.Role),
			Location:  mteLoc{Start: mtePos{m.Line, m.Col}, End: &mtePos{m.EndLine, m.EndCol}},
			Status:    m.Status,
			KilledBy:  m.KilledBy,
			CoveredBy: m.CoveredBy,
			Duration:  int(m.Duration * 1000),
		}
		switch {
		case Gap(m) == NotInfected:
			mm.StatusReason = "not infected: no test reaches it with a value it changes"
		default:
			mm.StatusReason = m.Reason // compiler diagnostic, acceptance reason, timeout limit, ...
		}
		f.Mutants = append(f.Mutants, mm)
	}
	ids := make([]string, 0, len(r.Tests))
	for id := range r.Tests {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		t := r.Tests[id]
		tf := rep.TestFiles[t.File]
		if tf == nil {
			tf = &mteTestFile{}
			rep.TestFiles[t.File] = tf
		}
		tf.Tests = append(tf.Tests, &mteTest{ID: id, Name: t.Name, Location: &mteLoc{Start: mtePos{t.Line, 1}}})
	}
	_ = os.MkdirAll(dir, 0o755) // if it fails, so does the write below
	path := filepath.Join(dir, "mutation.json")
	b, _ := json.Marshal(rep) // strings and ints: it cannot fail
	return path, os.WriteFile(path, b, 0o644)
}

// AgentGap is one undetected mutant, with what an agent needs to close it.
type AgentGap struct {
	ID             string   `json:"id"`
	Gap            string   `json:"gap"`
	Fix            string   `json:"fix"`
	File           string   `json:"file"`
	Line           int      `json:"line"`
	Column         int      `json:"column"`
	EndLine        int      `json:"endLine"`
	EndColumn      int      `json:"endColumn"`
	Function       string   `json:"function"`
	Mutator        string   `json:"mutator"`
	Original       string   `json:"original"`
	Replacement    string   `json:"replacement"`
	Role           string   `json:"role,omitempty"` // the operand a replacement shown alike keeps
	CoveredBy      []string `json:"coveredBy,omitempty"`
	FunctionSource string   `json:"functionSource,omitempty"`
}

// Agent writes a JSON report for coding agents: the summary and every
// undetected mutant in scope with its gap, the enclosing function's source
// and the tests that reach it. Re-check one with --only <id>.
func Agent(w io.Writer, r *engine.Result) error {
	out := struct {
		Summary    Counts            `json:"summary"`
		Processes  int               `json:"processes"`          // test processes started
		Warnings   []string          `json:"warnings,omitempty"` // packages left out, accepted mutants gone, ...
		Acceptance engine.Acceptance `json:"acceptance,omitzero"`
		Gaps       []AgentGap        `json:"gaps"`
	}{Summary: Count(r), Processes: r.Processes, Warnings: r.Warnings, Acceptance: r.Acceptance, Gaps: []AgentGap{}}
	sources := map[string][]string{}
	for _, m := range r.Mutants {
		gap := Gap(m)
		if !m.InScope || gap == "" {
			continue
		}
		g := AgentGap{
			ID: m.Key, Gap: gap, Fix: fixes[gap], File: m.File, Line: m.Line, Column: m.Col, EndLine: m.EndLine, EndColumn: m.EndCol,
			Function: m.Func, Mutator: m.Mutator, Original: m.Original, Replacement: m.Replacement, Role: m.Role, CoveredBy: m.CoveredBy,
		}
		if sc := r.Scopes[m.Scope]; sc.Line >= 1 { // none for a scope not known
			lines, ok := sources[m.File]
			if !ok {
				b, _ := os.ReadFile(filepath.Join(r.Root, filepath.FromSlash(m.File)))
				lines = strings.Split(string(b), "\n")
				sources[m.File] = lines
			}
			if sc.EndLine <= len(lines) {
				g.FunctionSource = strings.Join(lines[sc.Line-1:sc.EndLine], "\n")
			}
		}
		out.Gaps = append(out.Gaps, g)
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}
