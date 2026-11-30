package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// module writes a module whose package add has every mutant killed and whose
// package clamp has no test.
func module(t *testing.T, extra map[string]string) string {
	t.Helper()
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

// TestGates: the exit code tells a run that went through (0), a gate that
// failed (2), an error (1) and failing tests without mutants (4).
func TestGates(t *testing.T) {
	dir := module(t, nil)
	cache := filepath.Join(t.TempDir(), "cache")
	base := []string{"-C", dir, "-q", "-cache-dir", cache}
	for _, c := range []struct {
		name string
		args []string
		want int
	}{
		{"all killed", []string{"./add"}, exitOK},
		{"all killed, no survivor allowed", []string{"-fail-on-survived", "./add"}, exitOK},
		{"all killed, score 100 required", []string{"-min-score", "100", "./add"}, exitOK},
		{"survivors", []string{"./..."}, exitOK},
		{"survivors, none allowed", []string{"-fail-on-survived", "./..."}, exitGate},
		{"survivors, score 100 required", []string{"-min-score", "100", "./..."}, exitGate},
		{"survivors, score 1 required", []string{"-min-score", "1", "./..."}, exitOK},
		{"no such mutator", []string{"-exclude-mutator", "Nope", "./add"}, exitError},
		{"worker env without =", []string{"-worker-env", "X", "./add"}, exitError},
		{"no such reporter", []string{"-reporter", "xml", "./add"}, exitError},
		{"no such flag", []string{"-nope"}, exitError},
		{"help", []string{"-h"}, exitOK},
		{"no such package", []string{"./nope"}, exitError},
	} {
		if code, _, stderr := gomutator(t, append(base, c.args...)...); code != c.want {
			t.Errorf("%s: exit %d, want %d\n%s", c.name, code, c.want, stderr)
		}
	}

	failing := module(t, map[string]string{
		"add/add_test.go": "package add\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) { t.Fatal() }\n",
	})
	if code, _, stderr := gomutator(t, "-C", failing, "-q", "-cache-dir", cache+"2", "./add"); code != exitBaseline {
		t.Errorf("failing tests: exit %d, want %d\n%s", code, exitBaseline, stderr)
	}
}

// TestReporters: the text summary goes to standard output, or to standard
// error when the agent's JSON takes standard output; mutation.json goes to
// -report-dir, by default the report directory of the cache.
func TestReporters(t *testing.T) {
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

// TestProgress: progress goes to standard error unless -q.
func TestProgress(t *testing.T) {
	dir := module(t, nil)
	_, _, stderr := gomutator(t, "-C", dir, "-cache-dir", filepath.Join(t.TempDir(), "cache"), "./add")
	if !strings.Contains(stderr, "gomutator: ") {
		t.Errorf("no progress: %q", stderr)
	}
}
