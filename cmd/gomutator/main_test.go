package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/gomutator/internal/engine"
	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
	"github.com/Koki-Taniguchi/gomutator/internal/report"
)

// module writes a module whose package add has every mutant killed and whose
// package clamp has no test.
func module(t *testing.T, extra map[string]string) string {
	t.Helper()
	t.Setenv("GOWORK", "off") // the module is no workspace, whatever go test's environment names
	dir := t.TempDir()
	mod, err := os.ReadFile("../../testdata/shop/go.mod")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"go.mod":          strings.Replace(string(mod), "example.com/shop", "example.com/m", 1),
		"add/add.go":      "package add\n\nfunc Add(a, b int) int { return a + b }\n",
		"add/add_test.go": "package add\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 3) != 5 {\n\t\tt.Fatal()\n\t}\n}\n",
		"clamp/clamp.go":  "package clamp\n\nfunc Clamp(x int) int {\n\tif x > 10 {\n\t\treturn 10\n\t}\n\treturn x\n}\n",
	}
	for rel, src := range extra {
		files[rel] = src
	}
	for rel, src := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// gomutator runs the command and returns its exit code, standard output and
// standard error.
func gomutator(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	tmp := t.TempDir()
	out, err := os.Create(filepath.Join(tmp, "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	errf, err := os.Create(filepath.Join(tmp, "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = out, errf
	code = run(args)
	os.Stdout, os.Stderr = oldOut, oldErr
	for _, f := range []*os.File{out, errf} {
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	o, _ := os.ReadFile(out.Name())
	e, _ := os.ReadFile(errf.Name())
	return code, string(o), string(e)
}

// TestReporters: the text summary goes to standard output, or to standard
// error when the agent's JSON takes standard output; mutation.json goes to
// -report-dir, by default the report directory of the cache.
func TestReporters(t *testing.T) {
	if testing.Short() {
		t.Skip("end to end: runs gomutator on a module")
	}
	dir := module(t, nil)
	cache := filepath.Join(t.TempDir(), "cache")
	base := []string{"-C", dir, "-q", "-cache-dir", cache}

	code, stdout, stderr := gomutator(t, append(base, "./add")...)
	if code != exitOK || !strings.HasPrefix(stdout, "gomutator ") || stderr != "" {
		t.Errorf("text: exit %d\nstdout %q\nstderr %q", code, stdout, stderr)
	}

	code, stdout, stderr = gomutator(t, append(base, "-reporter", "agent", "-reporter", "text", "./...")...)
	var agent struct {
		Summary struct{ Mutants int }
		Gaps    []struct{ Function string }
	}
	if err := json.Unmarshal([]byte(stdout), &agent); err != nil || code != exitOK {
		t.Fatalf("agent: exit %d, %v\n%s", code, err, stdout)
	}
	if agent.Summary.Mutants == 0 || len(agent.Gaps) == 0 || agent.Gaps[0].Function != "Clamp" {
		t.Errorf("agent: %+v", agent)
	}
	if !strings.Contains(stderr, "gomutator ") {
		t.Errorf("text with agent: not on stderr: %q", stderr)
	}

	reports := t.TempDir()
	if code, _, stderr := gomutator(t, append(base, "-reporter", "json", "-report-dir", reports, "-exclude-mutator", "ArithmeticOperator", "./add")...); code != exitOK {
		t.Fatalf("json: exit %d\n%s", code, stderr)
	}
	b, err := os.ReadFile(filepath.Join(reports, "mutation.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"mutatorName"`) || strings.Contains(string(b), "ArithmeticOperator") {
		t.Errorf("mutation.json without ArithmeticOperator:\n%s", b)
	}
	if code, _, stderr := gomutator(t, append(base, "-reporter", "json", "./add")...); code != exitOK {
		t.Fatalf("json: exit %d\n%s", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(cache, "report", "mutation.json")); err != nil {
		t.Error(err)
	}
}

// TestParseArgs: every flag reaches the configuration or the options.
func TestParseArgs(t *testing.T) {
	var stderr strings.Builder
	cfg, opts, code, ok := parseArgs([]string{"-C", "dir", "-j", "3", "-test-cpu", "2", "-since", "main", "-only", "k1", "-only", "k2",
		"-reporter", "json", "-reporter", "agent", "-report-dir", "rep", "-cache-dir", "cache", "-serial", "./a/...", "-serial-on", "./db",
		"-worker-env", "DB=db{worker}", "-tags", "it", "-short", "-arid-callee", "x/log.*", "-exclude-mutator", "StringLiteral", "-mutate-noise",
		"-no-cache", "-cache-key", "ci", "-fail-on-survived", "-min-score", "75.5", "./p/...", "./q"}, &stderr)
	if !ok || code != exitOK || stderr.Len() != 0 {
		t.Fatalf("ok %v, code %d, stderr %q", ok, code, stderr.String())
	}
	got := fmt.Sprintf("%s %d %d %s %v %s %v %v %v %s %v %v %v %s %v | %v %s %v %v",
		cfg.Dir, cfg.Jobs, cfg.TestCPU, cfg.Since, cfg.Only, cfg.CacheDir, cfg.Serial, cfg.SerialOn, cfg.WorkerEnv, cfg.Tags, cfg.Short,
		cfg.AridCallees, cfg.ExcludeMutators, cfg.CacheKey, cfg.Patterns, opts.reporters, opts.reportDir, opts.failOnSurvived, opts.minScore.text)
	if want := "dir 3 2 main [k1 k2] cache [./a/...] [./db] [DB=db{worker}] it true [x/log.*] [StringLiteral] ci [./p/... ./q] | [json agent] rep true 75.5"; got != want {
		t.Errorf("parsed:\n%s\nwant:\n%s", got, want)
	}
	if !cfg.NoCache || !cfg.MutateNoise || cfg.Log != &stderr {
		t.Errorf("no-cache %v, mutate-noise %v, progress to %v", cfg.NoCache, cfg.MutateNoise, cfg.Log)
	}

	cfg, opts, _, ok = parseArgs([]string{"-q"}, &stderr)
	if !ok || cfg.Log != nil || fmt.Sprint(opts.reporters) != "[text]" || cfg.Dir != "" || cfg.Jobs != 0 || cfg.TestCPU != 0 || cfg.MutateNoise || cfg.Short || cfg.NoCache || opts.failOnSurvived || opts.minScore.rat != nil || len(cfg.Patterns) != 0 ||
		cfg.Since != "" || cfg.Tags != "" || cfg.CacheKey != "" || cfg.CacheDir != "" || opts.reportDir != "" {
		t.Errorf("defaults: %+v %+v", cfg, opts)
	}
}

// TestParseArgsErrors: -h exits 0 with the usage; a bad command line exits 1
// and says why.
func TestParseArgsErrors(t *testing.T) {
	for _, c := range []struct {
		args   []string
		code   int
		stderr string
	}{
		{[]string{"-h"}, exitOK, "usage: gomutator [flags] [packages]\n\nflags:\n  -C dir\n"},
		{[]string{"-nope"}, exitError, "flag provided but not defined: -nope\nusage: gomutator"},
		{[]string{"-exclude-mutator", "Nope"}, exitError, `gomutator: -exclude-mutator "Nope": no such mutator (ArithmeticOperator, `},
		{[]string{"-worker-env", "DB"}, exitError, `gomutator: -worker-env "DB": want NAME=VALUE` + "\n"},
		{[]string{"-worker-env", "GOMUTATOR_ACTIVE=foo"}, exitError, `gomutator: -worker-env "GOMUTATOR_ACTIVE=foo": GOMUTATOR_* variables are reserved for gomutator` + "\n"},
		{[]string{"-reporter", "html"}, exitError, `gomutator: unknown reporter "html"` + "\n"},
	} {
		var stderr strings.Builder
		_, _, code, ok := parseArgs(c.args, &stderr)
		if ok || code != c.code || !strings.HasPrefix(stderr.String(), c.stderr) {
			t.Errorf("%v: ok %v, code %d, stderr %q", c.args, ok, code, stderr.String())
		}
	}
}

func TestJSONDir(t *testing.T) {
	for _, c := range []struct{ reportDir, cacheDir, want string }{
		{"rep", "cache", "rep"},
		{"", "cache", filepath.Join("cache", "report")},
		{"", "", filepath.Join("/m", ".gomutator", "report")},
	} {
		if got := jsonDir(c.reportDir, c.cacheDir, "/m"); got != c.want {
			t.Errorf("%q %q: %s, want %s", c.reportDir, c.cacheDir, got, c.want)
		}
	}
}

// TestGate: the exit code of the gates, at their boundaries.
func TestGate(t *testing.T) {
	for _, c := range []struct {
		counts report.Counts
		opts   options
		code   int
		msg    string
	}{
		{report.Counts{NotDetected: 1, Score: 50}, options{}, exitOK, ""},
		{report.Counts{Score: 100}, options{failOnSurvived: true}, exitOK, ""},
		{report.Counts{NotDetected: 1}, options{failOnSurvived: true}, exitGate, ""},
		{report.Counts{NotInfected: 1}, options{failOnSurvived: true}, exitGate, ""},
		{report.Counts{NotReached: 1}, options{failOnSurvived: true}, exitGate, ""},
		{report.Counts{Timeout: 1, CompileError: 1, Pending: 1, Ignored: 1}, options{failOnSurvived: true}, exitOK, ""},
		{report.Counts{Killed: 3, Timeout: 1, NotDetected: 1}, options{minScore: percent{"80", big.NewRat(80, 1)}}, exitOK, ""},
		{report.Counts{Killed: 2499, NotInfected: 1, Score: 100}, options{minScore: percent{"100", big.NewRat(100, 1)}}, exitGate, "score 100.0% (2499 of 2500 detected) is below -min-score 100%"},
		{report.Counts{Killed: 2500}, options{minScore: percent{"100", big.NewRat(100, 1)}}, exitOK, ""},
		{report.Counts{NotReached: 1}, options{minScore: percent{"0.01", big.NewRat(1, 100)}}, exitGate, "score 0.0% (0 of 1 detected) is below -min-score 0.01%"},
		{report.Counts{CompileError: 1, Pending: 1, Ignored: 1}, options{minScore: percent{"100", big.NewRat(100, 1)}}, exitOK, ""},     // no valid mutant
		{report.Counts{Killed: 161, NotDetected: 89, Score: 64.4}, options{minScore: percent{"64.4", big.NewRat(644, 10)}}, exitOK, ""}, // exactly 64.4%
		{report.Counts{Killed: 160, NotDetected: 90, Score: 64}, options{minScore: percent{"64.4", big.NewRat(644, 10)}}, exitGate, "score 64.0% (160 of 250 detected) is below -min-score 64.4%"},
	} {
		if code, msg := gate(c.counts, c.opts); code != c.code || msg != c.msg {
			t.Errorf("%+v %+v: %d %q", c.counts, c.opts, code, msg)
		}
	}
	// The command line's number, exactly as written: a hair above 64.4 is
	// above 161 of 250; what is no finite number is an error.
	var stderr strings.Builder
	_, opts, _, ok := parseArgs([]string{"-min-score", "64.4000000000000001"}, &stderr)
	if code, _ := gate(report.Counts{Killed: 161, NotDetected: 89}, opts); !ok || code != exitGate {
		t.Errorf("64.4000000000000001: ok %v, exit %d", ok, code)
	}
	// Decimals only: no fraction (whose parts SetString would read in
	// the base of their prefix: 010/2 is 4), exponent or other base.
	for _, good := range []string{"5.", ".5", "010", "0"} {
		stderr.Reset()
		if _, opts, _, ok := parseArgs([]string{"-min-score", good}, &stderr); !ok || opts.minScore.text != good {
			t.Errorf("-min-score %s: ok %v, %q", good, ok, stderr.String())
		}
	}
	_, opts, _, _ = parseArgs([]string{"-min-score", "010"}, &stderr)
	if opts.minScore.rat.Cmp(big.NewRat(10, 1)) != 0 {
		t.Errorf("010: %v", opts.minScore.rat)
	}
	for _, bad := range []string{"NaN", "+Inf", "x", "", ".", "1.2.3", "-1", "+1", "010/2", "0x40", "1e2", " 1", "0." + strings.Repeat("0", 1_000_000) + "1"} {
		stderr.Reset()
		if _, _, code, ok := parseArgs([]string{"-min-score", bad}, &stderr); ok || code != exitError || !strings.Contains(stderr.String(), "not a decimal number") {
			t.Errorf("-min-score %s: ok %v, exit %d, %q", bad, ok, code, stderr.String())
		}
	}
}

// fakeEngine replaces the engine for the test: it returns res and err, has
// res reported as the engine does (Config.Report), and keeps the
// configuration it was given.
func fakeEngine(t *testing.T, res *engine.Result, err error) *engine.Config {
	t.Helper()
	var got engine.Config
	old := runEngine
	runEngine = func(_ context.Context, cfg engine.Config) (*engine.Result, error) {
		got = cfg
		if err == nil && cfg.Report != nil {
			return res, cfg.Report(res)
		}
		return res, err
	}
	t.Cleanup(func() { runEngine = old })
	return &got
}

// TestRun: what the command does with the engine's result: the reports, on
// which stream, and the exit code. The engine is a fake.
func TestRun(t *testing.T) {
	root := t.TempDir()
	res := &engine.Result{Root: root, Module: "example.com/m", Mutants: []*engine.MutantResult{
		{Mutant: instrument.Mutant{Key: "k1", File: "p/p.go", Func: "F", Mutator: "ArithmeticOperator", Original: "a + b", Replacement: "a - b", Line: 3, Col: 9}, Status: engine.Killed, InScope: true, KilledBy: []string{"p#TestF"}},
		{Mutant: instrument.Mutant{Key: "k2", File: "p/p.go", Func: "F", Mutator: "FnValue", Original: "func F", Replacement: "return 0", Line: 3, Col: 1}, Status: engine.Survived, InScope: true},
	}}
	cfg := fakeEngine(t, res, nil)

	code, stdout, stderr := gomutator(t, "-q", "./p")
	if code != exitOK || !strings.HasPrefix(stdout, "gomutator ") || stderr != "" || fmt.Sprint(cfg.Patterns) != "[./p]" {
		t.Errorf("text: exit %d\nstdout %q\nstderr %q\npatterns %v", code, stdout, stderr, cfg.Patterns)
	}
	code, stdout, stderr = gomutator(t, "-q", "-reporter", "agent", "-reporter", "text")
	if code != exitOK || !strings.HasPrefix(stdout, "{") || !strings.Contains(stderr, "gomutator ") {
		t.Errorf("agent and text: exit %d\nstdout %q\nstderr %q", code, stdout, stderr)
	}
	code, _, stderr = gomutator(t, "-q", "-reporter", "json")
	if _, err := os.Stat(filepath.Join(root, ".gomutator", "report", "mutation.json")); err != nil || code != exitOK || !strings.Contains(stderr, "gomutator: wrote ") {
		t.Errorf("json: exit %d, %v\n%s", code, err, stderr)
	}
	if code, _, _ := gomutator(t, "-q", "-fail-on-survived"); code != exitGate {
		t.Errorf("-fail-on-survived: exit %d", code)
	}
	if code, _, stderr := gomutator(t, "-q", "-min-score", "60"); code != exitGate || stderr != "gomutator: score 50.0% (1 of 2 detected) is below -min-score 60%\n" {
		t.Errorf("-min-score: exit %d, %q", code, stderr)
	}
	if code, _, _ := gomutator(t, "-reporter", "nope"); code != exitError {
		t.Errorf("a bad command line: exit %d", code)
	}

	// A report that cannot be written is an error.
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := gomutator(t, "-q", "-reporter", "json", "-report-dir", filepath.Join(blocked, "dir")); code != exitError || !strings.HasPrefix(stderr, "gomutator: ") {
		t.Errorf("unwritable report: exit %d, %q", code, stderr)
	}
	// So is a standard output that cannot be written to.
	for _, reporter := range []string{"text", "agent"} {
		ro, err := os.Open(blocked)
		if err != nil {
			t.Fatal(err)
		}
		errf, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
		if err != nil {
			t.Fatal(err)
		}
		oldOut, oldErr := os.Stdout, os.Stderr
		os.Stdout, os.Stderr = ro, errf
		code := run([]string{"-q", "-reporter", reporter})
		os.Stdout, os.Stderr = oldOut, oldErr
		_ = ro.Close() // read only
		if err := errf.Close(); err != nil {
			t.Fatal(err)
		}
		msg, _ := os.ReadFile(errf.Name())
		if code != exitError || !strings.HasPrefix(string(msg), "gomutator: ") {
			t.Errorf("-reporter %s to a read-only standard output: exit %d, %q", reporter, code, msg)
		}
	}
}

// TestMultiFlag: a repeatable flag lists its values.
func TestMultiFlag(t *testing.T) {
	m := multi{"text", "json"}
	if m.String() != "text,json" {
		t.Errorf("String() = %q", m.String())
	}
}

// TestRunErrors: an engine error exits 1, failing tests without mutants 4.
func TestRunErrors(t *testing.T) {
	fakeEngine(t, nil, errors.New("go list: broken"))
	if code, _, stderr := gomutator(t, "-q"); code != exitError || stderr != "gomutator: go list: broken\n" {
		t.Errorf("error: exit %d, %q", code, stderr)
	}
	fakeEngine(t, nil, fmt.Errorf("example.com/m/p: %w (exit 1)", engine.ErrBaseline))
	if code, _, _ := gomutator(t, "-q"); code != exitBaseline {
		t.Errorf("baseline: exit %d", code)
	}
	// A report that cannot be written exits 1, whatever its path says.
	dir := filepath.Join(t.TempDir(), engine.ErrBaseline.Error())
	if err := os.WriteFile(dir, nil, 0o644); err != nil { // a file where the directory goes
		t.Fatal(err)
	}
	fakeEngine(t, &engine.Result{Root: t.TempDir()}, nil)
	if code, _, stderr := gomutator(t, "-q", "-reporter", "json", "-report-dir", dir); code != exitError || !strings.Contains(stderr, "not a directory") {
		t.Errorf("report error: exit %d, %q", code, stderr)
	}
}

// TestShardFlag: -shard k/n with 1 <= k <= n, nothing else.
func TestShardFlag(t *testing.T) {
	var stderr strings.Builder
	for _, good := range [][3]any{{"2/3", 2, 3}, {"1/2", 1, 2}, {"2/2", 2, 2}} {
		cfg, _, _, ok := parseArgs([]string{"-shard", good[0].(string)}, &stderr)
		if !ok || cfg.Shard != good[1] || cfg.Shards != good[2] {
			t.Errorf("%s: ok %v, shard %d/%d, %s", good[0], ok, cfg.Shard, cfg.Shards, stderr.String())
		}
	}
	for _, bad := range []string{"0/2", "3/2", "a/b", "1/2x", "1", "-1/2", "1/", "/2", "01/2"} {
		stderr.Reset()
		if _, _, code, ok := parseArgs([]string{"-shard", bad}, &stderr); ok || code != exitError || !strings.Contains(stderr.String(), "want k/n") {
			t.Errorf("%q: ok %v, code %d, %q", bad, ok, code, stderr.String())
		}
	}
}

// TestMainExits: main exits with run's code for the arguments after the
// program's name. It runs in a process of its own.
func TestMainExits(t *testing.T) {
	if os.Getenv("GOMUTATOR_TEST_MAIN") != "" {
		os.Args = []string{"-x", "-h", "-y"} // only "-h -y": the usage, and 0
		main()
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestMainExits$")
	cmd.Env = append(os.Environ(), "GOMUTATOR_TEST_MAIN=1")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.HasPrefix(string(out), "usage: gomutator") {
		t.Errorf("exit %v, output %q", err, out)
	}
}

func TestNeedReaperChild(t *testing.T) {
	for _, tc := range []struct {
		name         string
		pid          int
		subreaper    bool
		alreadyChild bool
		want         bool
	}{
		{"normal", 1234, false, false, false},
		{"pid1", 1, false, false, true},
		{"subreaper", 1234, true, false, true},
		{"pid1_and_subreaper", 1, true, false, true},
		{"already_child_pid1", 1, false, true, false},
		{"already_child_subreaper", 1234, true, true, false},
	} {
		if got := needReaperChild(tc.pid, tc.subreaper, tc.alreadyChild); got != tc.want {
			t.Errorf("%s: needReaperChild(%d, %v, %v) = %v, want %v", tc.name, tc.pid, tc.subreaper, tc.alreadyChild, got, tc.want)
		}
	}
}
