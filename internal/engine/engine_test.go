package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
)

// shop copies the fixture module into a temporary git repository.
func shop(t *testing.T) string {
	t.Helper()
	return fixture(t, "shop")
}

// fixture copies the module testdata/name into a temporary git repository.
func fixture(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../testdata/"+name)); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "init", "-q")
	git(t, dir, "add", "-A")
	git(t, dir, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-qm", "init")
	return dir
}

// gitCommand is git run in the fixture dir, without the housekeeping a
// command such as commit starts and leaves in the background (git
// maintenance run --auto --detach): that one writes in .git after the
// command returned (.git/objects/maintenance.lock comes and goes), under a
// test that copies the tree or removes it.
func gitCommand(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", append([]string{"-c", "maintenance.auto=false"}, args...)...)
	cmd.Dir = dir
	return cmd
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := gitCommand(dir, args...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// TestFixtureGitStartsNoMaintenance holds gitCommand against the git in use:
// a commit, the command of the fixtures that starts the housekeeping, does
// not start it.
func TestFixtureGitStartsNoMaintenance(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "init", "-q")
	git(t, dir, "add", "-A")
	cmd := gitCommand(dir, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-qm", "init")
	cmd.Env = append(os.Environ(), "GIT_TRACE=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}
	if !bytes.Contains(out, []byte("git commit")) {
		t.Fatalf("no trace of the commit:\n%s", out)
	}
	if bytes.Contains(out, []byte("git maintenance")) {
		t.Errorf("the commit started the housekeeping:\n%s", out)
	}
}

func run(t *testing.T, dir string, mod func(*Config)) *Result {
	t.Helper()
	cfg := Config{Dir: dir, CacheDir: filepath.Join(dir, ".gomutator"), Jobs: 4}
	if mod != nil {
		mod(&cfg)
	}
	res, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func edit(t *testing.T, path, old, new string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), old) {
		t.Fatalf("%s does not contain %q", path, old)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(b), old, new, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// find returns the verdict of the mutant of fn by mutator with the replacement.
func find(t *testing.T, r *Result, fn, mutator, replacement string) *MutantResult {
	t.Helper()
	for _, m := range r.Mutants {
		if m.Func == fn && m.Mutator == mutator && m.Replacement == replacement {
			return m
		}
	}
	t.Fatalf("no %s mutant %q in %s", mutator, replacement, fn)
	return nil
}

func verdicts(r *Result) map[string]string {
	v := map[string]string{}
	for _, m := range r.Mutants {
		v[m.Key] = m.Status + "/" + m.Reason
	}
	return v
}

func sameVerdicts(t *testing.T, got, want *Result) {
	t.Helper()
	g, w := verdicts(got), verdicts(want)
	if len(g) != len(w) {
		t.Errorf("mutant count %d, want %d", len(g), len(w))
	}
	for k, s := range w {
		if g[k] != s {
			t.Errorf("mutant %s: %s, want %s", k, g[k], s)
		}
	}
}

// treeHashes hashes every file of dir but the cache and .git.
func treeHashes(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".gomutator" || d.Name() == ".git") {
			return filepath.SkipDir
		}
		if !d.IsDir() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			files[p] = hashStrings(string(b))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestShop(t *testing.T) {
	endToEnd(t)
	dir := shop(t)
	before := treeHashes(t, dir)
	cold := run(t, dir, nil)

	checks := []struct{ fn, mutator, replacement, status, reason string }{
		{"Discount", "EqualityOperator", "qty > 10", Survived, ReasonNotInfected},
		{"Discount", "EqualityOperator", "qty < 10", Killed, ""},
		{"Label", "MethodExpression", "strings.ToLower(s)", Survived, ""},
		{"Tax", "ArithmeticOperator", "amount / 8", NoCoverage, ""},
		{"(*Cart).Empty", "FnValue", "return true", Survived, ""},
		// Evaluation that a mutant skips is observable: these must run.
		{"Both", "LogicalOperator", "on || c.Ok()", Killed, ""},
		{"Branch", "ConditionalExpression", "true", Killed, ""},
		{"Trim", "MethodExpression", "s", Killed, ""},
		{"Greeting", "MethodExpression", "strings.HasSuffix(greeting, \"hello\")", Killed, ""},
	}
	for _, c := range checks {
		m := find(t, cold, c.fn, c.mutator, c.replacement)
		if m.Status != c.status || m.Reason != c.reason {
			t.Errorf("%s %s %q: %s/%s, want %s/%s", c.fn, c.mutator, c.replacement, m.Status, m.Reason, c.status, c.reason)
		}
	}
	if find(t, cold, "Both", "LogicalOperator", "on || c.Ok()").Weak {
		t.Error("a swap that skips a call must not be decided by weak mutation")
	}
	// A variable initializer runs before the tests: only the tests that run
	// a reader of the variable cover its mutants, unless a test names it.
	coverage := map[string]map[string]bool{}
	for _, m := range cold.Mutants {
		if m.Func != "var:units" && m.Func != "var:sizes" {
			continue
		}
		var names []string
		for _, id := range m.CoveredBy {
			names = append(names, id[strings.IndexByte(id, '#')+1:])
		}
		if coverage[m.Func] == nil {
			coverage[m.Func] = map[string]bool{}
		}
		coverage[m.Func][strings.Join(names, ",")] = true
		// Emptied, either breaks what its readers' tests check.
		if want := m.Mutator == "CompositeLiteral" || m.Original == `"tea"` || m.Original == `"cup"` || m.Original == `"L"`; want != (m.Status == Killed) {
			t.Errorf("%s %s: %s", m.Func, m.Original, m.Status)
		}
	}
	if got := keysOf(coverage["var:units"]); strings.Join(got, ";") != "TestUnit" {
		t.Errorf("units covered by %q", got)
	}
	if got := keysOf(coverage["var:sizes"]); strings.Join(got, ";") != "TestCount,TestLargest,TestUnit" {
		t.Errorf("sizes covered by %q", got)
	}

	// Runs that hit a fatal error or end at an unrecovered panic stop before
	// m.Run() writes the test log out (timers/finalizers/callbacks can still
	// run after DyingMark): they are marked blind and run again; all normal
	// verdicts are reused.
	again := run(t, dir, nil)
	var ran []string
	for _, m := range again.Mutants {
		if !m.Reused && m.Status != NoCoverage && m.Reason != ReasonNotInfected {
			ran = append(ran, m.Func+" "+m.Replacement)
		}
	}
	sort.Strings(ran)
	if want := "(*Counter).N (removed);(*Counter).Next (removed);Largest 0;Largest len(sizes)+1;Total sum/Discount(qty);var:sizes []string{}"; strings.Join(ran, ";") != want {
		t.Errorf("unchanged rerun ran %q", ran)
	}
	sameVerdicts(t, again, cold)
	// Nothing but the cache is written.
	if after := treeHashes(t, dir); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("files outside the cache changed:\n%v\nwere:\n%v", after, before)
	}

	// Changing an embedded file changes what Greeting does; the cache
	// answers as a run without it does.
	if err := os.WriteFile(filepath.Join(dir, "order", "greeting.txt"), []byte("hello hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	embed := run(t, dir, nil)
	if m := find(t, embed, "Greeting", "MethodExpression", "strings.HasSuffix(greeting, \"hello\")"); m.Status != Survived {
		t.Errorf("after editing the embedded file: %s, want Survived", m.Status)
	}
	sameVerdicts(t, embed, run(t, dir, func(c *Config) { c.NoCache = true; c.CacheDir = t.TempDir() }))
}

// TestSameBinaryNames: two packages whose test binaries have the same file
// name, built at different times (the dry run of the changed test, then the
// packages whose mutants run), keep their own binaries.
func TestSameBinaryNames(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"a/foo/foo.go":      "package foo\n\nfunc Add(x, y int) int { return x + y }\n",
		"a/foo/foo_test.go": "package foo\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal(Add(1, 2))\n\t}\n}\n",
		"b/foo/foo.go":      "package foo\n\nfunc Sub(x, y int) int { return x - y }\n",
		"b/foo/foo_test.go": "package foo\n\nimport \"testing\"\n\nfunc TestSub(t *testing.T) {\n\tif Sub(3, 1) != 2 {\n\t\tt.Fatal(Sub(3, 1))\n\t}\n}\n",
	})
	edit(t, filepath.Join(dir, "a", "foo", "foo.go"), "x + y", "y + x")
	run(t, dir, func(c *Config) { c.Since = "HEAD" })
	edit(t, filepath.Join(dir, "a", "foo", "foo_test.go"), "t.Fatal(Add(1, 2))", "t.Fatal(Add(1, 2), \"changed\")")
	full := run(t, dir, nil)
	cold := run(t, dir, func(c *Config) { c.NoCache = true; c.CacheDir = filepath.Join(dir, ".cold") })
	sameVerdicts(t, full, cold)
	if m := find(t, cold, "Add", "ArithmeticOperator", "y - x"); m.Status != Killed {
		t.Errorf("Add + -> -: %s", m.Status)
	}
}

// module writes files into a new module (the go.mod of testdata/shop) in a
// temporary git repository.
func module(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	mod, err := os.ReadFile("../../testdata/shop/go.mod")
	if err != nil {
		t.Fatal(err)
	}
	files["go.mod"] = strings.Replace(string(mod), "example.com/shop", "example.com/m", 1)
	for rel, src := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(t, dir, "init", "-q")
	git(t, dir, "add", "-A")
	git(t, dir, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-qm", "init")
	return dir
}

func TestGeneratedTestMainFailsWithoutRecords(t *testing.T) {
	endToEnd(t)
	dir := shop(t)
	run(t, dir, func(c *Config) { c.Patterns = []string{"./order"} })
	bins, _ := filepath.Glob(filepath.Join(dir, ".gomutator", "bin", "*", binaryName("order")))
	if len(bins) != 1 {
		t.Fatalf("binaries %v", bins)
	}
	cmd := exec.Command(bins[0], "-test.run=^TestSum$")
	cmd.Dir = filepath.Join(dir, "order")
	cmd.Env = append(os.Environ(), "GOMUTATOR_MODE=dry", "GOMUTATOR_OUT="+filepath.Join(dir, "missing", "out.txt"))
	err := cmd.Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() == 0 {
		t.Fatalf("exit = %v, want a failure when the records cannot be written", err)
	}
}

func TestMatchPkg(t *testing.T) {
	for _, c := range []struct {
		pattern, ip string
		want        bool
	}{
		{"all", "m/a", true},
		{"./infra/...", "m/infra/db", true},
		{"./infra/...", "m/pkg", false},
		{"m/infra/...", "m/infra", true},
		{"m/*/db", "m/infra/db", true},
		{"m/pkg", "m/pkg", true},
	} {
		if got := matchPkg(c.pattern, c.ip, "m"); got != c.want {
			t.Errorf("matchPkg(%q, %q) = %v", c.pattern, c.ip, got)
		}
	}
}

func TestWorkerEnv(t *testing.T) {
	e := &engine{env: []string{"A=1", "GOFLAGS=-mod=mod"}, goFlags: "-mod=mod", cache: "/c", cfg: Config{WorkerEnv: []string{"TEST_DB_SUFFIX=_w{worker}", "PLAIN=x"}}}
	got := strings.Join(e.workerEnv(3), " ")
	// The overlay is added to GOFLAGS, after what the user set; the last
	// names the engine's process to the runtime.
	engine := " GOMUTATOR_ENGINE=" + strconv.Itoa(os.Getpid())
	ov1 := filepath.Join("/c", "overlay.json")
	if got != "A=1 TEST_DB_SUFFIX=_w3 PLAIN=x GOFLAGS=-mod=mod -overlay="+ov1+" GOMUTATOR_WORKER=3"+engine {
		t.Errorf("env = %s", got)
	}
	// GOFLAGS as go env has it, from the configuration file (GOENV) too:
	// the variable set for the overlay hides the file's.
	e.env, e.goFlags = []string{"A=1"}, "-tags=blue"
	if got := strings.Join(e.workerEnv(3), " "); got != "A=1 TEST_DB_SUFFIX=_w3 PLAIN=x GOFLAGS=-tags=blue -overlay="+ov1+" GOMUTATOR_WORKER=3"+engine {
		t.Errorf("GOFLAGS of the configuration file: env = %s", got)
	}
	// GOFLAGS overridden via --worker-env still keeps -overlay appended last,
	// and a cache directory with spaces is quoted as Go's GOFLAGS parser expects.
	e.cache = "/tmp/my cache"
	ov2 := filepath.Join(e.cache, "overlay.json")
	e.cfg.WorkerEnv = []string{"GOFLAGS=-p=1", "PLAIN=x"}
	if got := strings.Join(e.workerEnv(2), " "); got != "A=1 PLAIN=x GOFLAGS=-p=1 '-overlay="+ov2+"' GOMUTATOR_WORKER=2"+engine {
		t.Errorf("worker GOFLAGS with spaces: env = %s", got)
	}
	// Case-insensitive Windows env matching: reserved GOMUTATOR_* rejected and
	// lowercase goflags merged rather than duplicated.
	if !isReservedWorkerEnv("gomutator_child", true) || isReservedWorkerEnv("gomutator_child", false) {
		t.Error("isReservedWorkerEnv case sensitivity mismatch")
	}
	winEnv := mergeWorkerEnv([]string{"A=1", "goflags=-mod=readonly"}, "-mod=readonly", []string{"GoFlags=-p=1", "X=2"}, "/c/overlay.json", 1, true)
	if got := strings.Join(winEnv, " "); got != "A=1 X=2 GOFLAGS=-p=1 -overlay=/c/overlay.json GOMUTATOR_WORKER=1" {
		t.Errorf("Windows case-insensitive GOFLAGS merge: env = %s", got)
	}
	if _, ok := quoteGoFlag(`-overlay=/tmp/cache 'with' "all"/overlay.json`); ok {
		t.Error("quoteGoFlag should report ok=false when path has whitespace and both quote kinds")
	}
	// Windows case-insensitive readHashEnv and workerTempFor.
	if readHashEnv([]string{"ReviewMode=a"}, "REVIEWMODE", true) == readHashEnv([]string{"ReviewMode=b"}, "REVIEWMODE", true) {
		t.Error("Windows readHashEnv failed to match case-insensitively")
	}
	if readHashEnv([]string{"ReviewMode=a"}, "REVIEWMODE", false) != "unset" {
		t.Error("Unix readHashEnv should stay case-sensitive")
	}
	if dirs := workerTempFor([]string{"TMP=/old", "tmp=/new", "gotmpdir=/go"}, true); len(dirs) != 2 || dirs[0] != "/new" || dirs[1] != "/go" {
		t.Errorf("Windows workerTempFor = %v, want [/new /go]", dirs)
	}
}

// TestGoFlagsOfTheConfigFile: GOFLAGS that the go command takes from its
// configuration file (GOENV), not the environment, holds for a command the
// tests build with go run too: the overlay's GOFLAGS does not replace it.
// The mutant passes its test, as go test has it, only if the command is
// built with the tag.
func TestGoFlagsOfTheConfigFile(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go":      "package calc\n\nfunc Pos(x int) bool { return x > 0 }\n",
		"cmd/tool/blue.go":  "//go:build blue\n\npackage main\n\nimport \"fmt\"\n\nfunc main() { fmt.Print(\"blue\") }\n",
		"cmd/tool/other.go": "//go:build !blue\n\npackage main\n\nimport \"fmt\"\n\nfunc main() { fmt.Print(\"other\") }\n",
		"calc/calc_test.go": `package calc

import (
	"os/exec"
	"testing"
)

func TestPos(t *testing.T) {
	if !Pos(1) {
		t.Fatal(1)
	}
	if Pos(0) { // only under the mutant: the tool, built as the tests build it
		out, err := exec.Command("go", "run", "../cmd/tool").Output()
		if err != nil || string(out) != "blue" {
			t.Fatalf("%q %v", out, err)
		}
	}
}
`,
	})
	goenv := filepath.Join(t.TempDir(), "goenv")
	if err := os.WriteFile(goenv, []byte("GOFLAGS=-tags=blue\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOENV", goenv)
	t.Setenv("GOFLAGS", "")
	res := run(t, dir, func(c *Config) { c.NoCache = true })
	if m := find(t, res, "Pos", "EqualityOperator", "x >= 0"); m.Status != Survived {
		t.Errorf("x >= 0: %s/%s, want Survived (the tool built with -tags=blue)", m.Status, m.Reason)
	}
}

// TestGoWorkOfAParent: the go.work go uses, found in a directory above the
// module, is in the cache key: its godebug line sets the binary's default
// GODEBUG, which a test observes (panic(nil) recovered as nil under
// panicnil=1). Changing it decides the mutant again, as without the cache.
func TestGoWorkOfAParent(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go": "package calc\n\nfunc Pos(x int) bool { return x > 0 }\n",
		"calc/calc_test.go": `package calc

import "testing"

func caught() (r any) {
	defer func() { r = recover() }()
	panic(nil)
}

func TestPos(t *testing.T) {
	if !Pos(1) {
		t.Fatal(1)
	}
	if Pos(0) && caught() == nil { // only under the mutant, and panicnil=1
		t.Fatal(0)
	}
}
`,
	})
	work := filepath.Join(filepath.Dir(dir), "go.work")
	write := func(godebug string) {
		t.Helper()
		src := "go 1.27.4\n\ngodebug panicnil=" + godebug + "\n\nuse ./" + filepath.Base(dir) + "\n"
		if err := os.WriteFile(work, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOWORK", "")
	write("1")
	if m := find(t, run(t, dir, nil), "Pos", "EqualityOperator", "x >= 0"); m.Status != Killed {
		t.Fatalf("panicnil=1: x >= 0 %s/%s, want Killed", m.Status, m.Reason)
	}
	write("0")
	cached := run(t, dir, nil)
	if m := find(t, cached, "Pos", "EqualityOperator", "x >= 0"); m.Status != Survived || cached.Reused != 0 {
		t.Errorf("panicnil=0: x >= 0 %s/%s, reused %d; want Survived, decided again", m.Status, m.Reason, cached.Reused)
	}
	sameVerdicts(t, cached, run(t, dir, func(c *Config) { c.NoCache = true }))
}

func TestPlanRunsCheapTestsFirst(t *testing.T) {
	tests := map[string]*TestState{}
	for name, d := range map[string]float64{"TestSlow": 40, "TestMid": 2, "TestA": 0.1, "TestB": 0.2, "TestSib": 0.3, "TestKiller": 5, "TestUnit": 0.01} {
		tests[testID("m/p", name)] = &TestState{Pkg: "m/p", Name: name, Duration: d}
	}
	tests[testID("m/q", "TestQ")] = &TestState{Pkg: "m/q", Name: "TestQ", Duration: 0.1}
	for name, d := range map[string]float64{"TestR1": 3, "TestR2": 50} {
		tests[testID("m/r", name)] = &TestState{Pkg: "m/r", Name: name, Duration: d}
	}
	bins := map[string]*BinaryState{"m/p": {Startup: 1}, "m/r": {Startup: 3}}
	e := &engine{next: &Snapshot{Tests: tests, Binaries: bins}, scopeKillers: map[string]map[string]bool{"f#F": {testID("m/p", "TestSib"): true, testID("m/p", "TestGone"): true}}}
	var cands []string
	for id := range tests {
		cands = append(cands, id)
	}
	sort.Strings(cands)
	j := &job{m: instrument.Mutant{Scope: "f#F"}, cands: cands, killer: testID("m/p", "TestKiller")}
	var got []string
	for _, r := range e.plan(j) {
		got = append(got, r.pkg+":"+strings.Join(r.names, ","))
	}
	// After the killer and the siblings, the tests that together take less
	// than m/p's startup in one process each binary, the cheaper binary
	// first; then batches that double, each costing about what the ones
	// before did: one test each here, cheapest first.
	want := "m/p:TestKiller m/p:TestSib m/q:TestQ m/p:TestUnit,TestA,TestB m/p:TestMid m/r:TestR1 m/p:TestSlow m/r:TestR2"
	if strings.Join(got, " ") != want {
		t.Errorf("plan = %s\nwant   %s", strings.Join(got, " "), want)
	}
}

// TestSlowTestsWhole: slow tests whose subtests use what an earlier one
// prepares, or check what an earlier one computed, decide their mutants
// whole.
func TestSlowTestsWhole(t *testing.T) {
	endToEnd(t)
	dir := fixture(t, "slow")
	res := run(t, dir, nil)
	for _, c := range []struct{ fn, mutator, replacement, status string }{
		{"Sum", "AssignmentOperator", "t -= q", Killed},
		{"Pick", "ConditionalExpression", "false", Killed},
		{"Pick", "EqualityOperator", "i <= len(qs)", Survived},
		// Only the subtest that does not reach the mutant sees what it did.
		{"Count", "ArithmeticOperator", "a + b", Killed},
	} {
		if m := find(t, res, c.fn, c.mutator, c.replacement); m.Status != c.status {
			t.Errorf("%s %s: %s, want %s", c.fn, c.replacement, m.Status, c.status)
		}
	}
}

// endToEnd skips an end-to-end test (the go command, real test binaries)
// under -short. These check what only the real toolchain and runtime show;
// the engine's decisions and steps are the unit tests' (run_test.go, on a
// fake go command and fake test binaries).
//
// The fixture of such a test is no workspace unless the test says so: the
// go.work that go test's environment names (GOWORK, or off) is not the
// fixture's. A test of a workspace sets GOWORK=auto, for go to find the
// fixture's own.
func endToEnd(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("end to end")
	}
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", testGoFlags())
}

// startGoFlags is GOFLAGS as the tests started. Where gomutator runs on
// itself (make mutate), that is the GOFLAGS of its runs, which name its
// overlay: an engine a test runs would take the overlay for the user's and
// stop. The module of a test has the GOFLAGS the test sets, and no other.
var startGoFlags = os.Getenv("GOFLAGS")

// testGoFlags returns GOFLAGS as the test set it, "" where it did not.
func testGoFlags() string {
	if v := os.Getenv("GOFLAGS"); v != startGoFlags {
		return v
	}
	return ""
}

// setSlowTest sets the duration from which a run is slow, for the test.
func setSlowTest(t *testing.T, secs float64) {
	old := slowTest
	slowTest = secs
	t.Cleanup(func() { slowTest = old })
}

func TestResultLines(t *testing.T) {
	res := &procResult{}
	w := &lineWriter{res: res}
	for _, s := range []string{"--- FAIL: TestA (1.50s)\n    --- FAIL: TestA/x_y (0.25s)\n    --- PASS: TestA/z (0.10s)\n--- PASS: TestB (0.20s)\n--- FA", "IL: TestC (0.00s)\nno line break", "--- FAIL: TestD (0.00s)\n"} {
		if _, err := w.Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(res.failed, ",") != "TestA,TestC,TestD" {
		t.Errorf("failed %v", res.failed)
	}
}

// TestSelectedOnly: of the results, those of the tests selected.
func TestSelectedOnly(t *testing.T) {
	r := &procResult{failed: []string{"TestA", "TestOther", "ProbePrivate"}}
	r.selectedOnly([]string{"TestA", "TestB"})
	if fmt.Sprint(r.failed) != "[TestA]" {
		t.Errorf("%v", r.failed)
	}
}

// TestFromRecords: the failures are the runtime's records; the examples
// the output names stand in only where no test failed (no record names an
// example).
func TestFromRecords(t *testing.T) {
	for _, c := range []struct {
		output, fails []string
		want          string
	}{
		{[]string{"TestInner", "ExampleF"}, []string{"TestOuter/sub", "TestOuter"}, "[TestOuter]"},
		{[]string{"TestInner", "ExampleF", "ExampleG"}, nil, "[ExampleF ExampleG]"},
	} {
		r := &procResult{failed: slices.Clone(c.output)}
		r.fromRecords(c.fails)
		if got := fmt.Sprint(r.failed); got != c.want {
			t.Errorf("output %v, records %v: %s, want %s", c.output, c.fails, got, c.want)
		}
	}
}

func TestTimeoutFollowsSlowdown(t *testing.T) {
	e := &engine{next: &Snapshot{Binaries: map[string]*BinaryState{"p": {Startup: 0.5}}}}
	if got := e.timeout("p", 1.5); got != 9*time.Second {
		t.Errorf("timeout before any run = %v", got)
	}
	e.observe("p", 0.2, 10*time.Second) // under a second: left out
	for range 19 {
		e.observe("p", 1.5, 6*time.Second)
	}
	e.observe("p", 1.5, 60*time.Second) // a mutant that slowed its test down
	if got := e.timeout("p", 1.5); got != 17*time.Second {
		t.Errorf("timeout at 3x slower = %v", got)
	}
}

// fakeTest stands for a test binary whose tests make an external resource:
// while it runs it leaves a marker behind, and a run that finds one fails, as
// a test fails to create a database that a killed run is still creating.
const fakeTest = `#!/bin/sh
m="$(dirname "$0")/marker"
if [ -e "$m" ]; then rm "$m"; echo "--- FAIL: TestX (0.00s)"; exit 1; fi
if [ "$1" = hang ]; then touch "$m"; sleep 10; fi
exit 0
`

// TestBinaryThatDoesNotStart: a binary that cannot be started gives no
// verdict and stops the run with the error.
func TestBinaryThatDoesNotStart(t *testing.T) {
	dir := t.TempDir()
	e := &engine{bins: map[string]string{"p": filepath.Join(dir, "missing.test")}, pkgs: map[string]*pkgData{"p": {list: &listPkg{Dir: dir}}}, runBin: runProcess,
		killed: make([]bool, 1), next: &Snapshot{Binaries: map[string]*BinaryState{}}, hits: map[string]int64{}}
	status, _ := e.runMutant(context.Background(), &job{m: instrument.Mutant{Key: "k", File: "f.go"}}, "p", []string{"TestX"}, "^TestX$", 0.1, 0, nil)
	if status != Pending || e.procErr == nil {
		t.Errorf("status %s, error %v", status, e.procErr)
	}
}

// TestPipeHeldByAnotherGroup: a process left in another process group that
// keeps the output open does not hold the run up. It holds the output 5 s,
// and the run may take up to 4 s: a machine busy with a mutation run (load
// 35) took 2.7 s.
func TestPipeHeldByAnotherGroup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the test binary")
	}
	if _, err := exec.LookPath("perl"); err != nil {
		t.Skip("needs perl to leave a process in another group")
	}
	old := waitDelay
	waitDelay = 100 * time.Millisecond
	t.Cleanup(func() { waitDelay = old })
	bin := filepath.Join(t.TempDir(), "p.test")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nperl -e 'setpgrp(0, 0); sleep 5' &\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	r := runProcess(context.Background(), bin, nil, filepath.Dir(bin), nil, 10*time.Second)
	if took := time.Since(start); took > 4*time.Second || r.exit != 0 || r.err != nil {
		t.Errorf("took %s, exit %d, err %v", took, r.exit, r.err)
	}
}

func TestFailureAfterKillRunsAgain(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the test binary")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "p.test")
	if err := os.WriteFile(bin, []byte(fakeTest), 0o755); err != nil {
		t.Fatal(err)
	}
	e := &engine{bins: map[string]string{"p": bin}, pkgs: map[string]*pkgData{"p": {list: &listPkg{Dir: dir}}}, killed: make([]bool, 1), runBin: runProcess}
	ctx := context.Background()
	// The run is killed after it left its marker: a longer time when it was
	// killed before, as the first start of a new executable can take longer
	// (macOS looks at it; 0.2 s to 1.3 s on a busy machine).
	for timeout := 300 * time.Millisecond; ; timeout *= 2 {
		if r := e.runOn(ctx, 0, "p", []string{"hang"}, nil, timeout, nil); !r.timedOut {
			t.Fatalf("hanging run not killed: exit %d", r.exit)
		}
		if _, err := os.Stat(filepath.Join(dir, "marker")); err == nil {
			break
		} else if timeout > 5*time.Second {
			t.Fatalf("the hanging run left no marker in %s", timeout)
		}
	}
	before := 0 // the hook runs before each process: what one left is not the next one's
	if r := e.runOn(ctx, 0, "p", nil, nil, 5*time.Second, func() { before++ }); r.exit != 0 || before != 2 {
		t.Errorf("run after the kill: %s; hook ran %d times, want 2", r.tail(), before)
	}
	if err := os.WriteFile(filepath.Join(dir, "marker"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if r := e.runOn(ctx, 0, "p", nil, nil, 5*time.Second, nil); r.exit == 0 {
		t.Error("a failure with no kill before it was run again")
	}
}

// TestFloatSitesRun: -0.0 == 0.0, but a test can tell them apart, so a float
// site is never decided "not infected" from the dry run.
func TestFloatSitesRun(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"num/num.go":      "package num\n\nfunc Neg(x float64) float64 { return -x }\n",
		"num/num_test.go": "package num\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\nfunc TestNeg(t *testing.T) {\n\tif got := fmt.Sprint(Neg(0)); got != \"-0\" {\n\t\tt.Fatal(got)\n\t}\n}\n",
	})
	res := run(t, dir, nil)
	if m := find(t, res, "Neg", "UnaryOperator", "x"); m.Status != Killed {
		t.Errorf("-x -> x: %s/%s, want Killed", m.Status, m.Reason)
	}
}

// TestCompileErrorLeftOut: a site that does not compile is left out and the
// run goes on. A local variable named nil hides the predeclared nil that
// ErrorReturn writes. Once the package changes, the site is tried again.
func TestCompileErrorLeftOut(t *testing.T) {
	endToEnd(t)
	// A successful package also prints positions under -m. Its inlining
	// decisions must not be mistaken for errors when calc fails to build.
	t.Setenv("GOFLAGS", "-gcflags=example.com/m/...=-m=2")
	t.Setenv("GODEBUG", "gotestjsonbuildtext=1")
	// A local nil: return err -> return nil fails to compile (int is not
	// error), while other sites in the function compile and run.
	dir := module(t, map[string]string{
		"other/other.go": "package other\nfunc Add(a, b int) int { return a + b }\n",
		"other/other_test.go": `package other
import ("os"; "testing")
func TestAdd(t *testing.T) {
	if os.Getenv("GODEBUG") != "gotestjsonbuildtext=1" { t.Fatal("GODEBUG changed") }
	if Add(2, 3) != 5 { t.Fatal() }
}
`,
		"calc/calc.go":      "package calc\n\nfunc Check(a, b int, err error) (int, error) {\n\tnil := 0\n\t_ = nil\n\tif a > b {\n\t\treturn a, err\n\t}\n\treturn b, err\n}\n",
		"calc/calc_test.go": "package calc\n\nimport (\n\t\"errors\"\n\t\"testing\"\n)\n\nfunc TestCheck(t *testing.T) {\n\te := errors.New(\"bad\")\n\tif n, err := Check(3, 2, e); n != 3 || err != e {\n\t\tt.Fatal(n, err)\n\t}\n\tif n, err := Check(2, 3, e); n != 3 || err != e {\n\t\tt.Fatal(n, err)\n\t}\n}\n",
	})
	res := run(t, dir, nil)
	if m := find(t, res, "Add", "ArithmeticOperator", "a - b"); m.Status != Killed {
		t.Errorf("successful package under -m: %s (%q)", m.Status, m.Reason)
	}
	rejected := find(t, res, "Check", "ErrorReturn", "return a, nil")
	if rejected.Status != CompileError || !strings.Contains(rejected.Reason, "cannot use nil") || strings.Contains(rejected.Reason, ".go:") {
		t.Errorf("return a, nil: %s (%q), want the compiler's diagnostic", rejected.Status, rejected.Reason)
	}
	if m := find(t, res, "Check", "EqualityOperator", "a <= b"); m.Status != Killed {
		t.Errorf("a <= b: %s, want Killed", m.Status)
	}
	writeModule(t, dir, map[string]string{AcceptedFile: `{"` + rejected.Key + `":"previously equivalent"}`})
	cached := run(t, dir, nil)
	if m := find(t, cached, "Check", "ErrorReturn", "return a, nil"); m.Status != CompileError || m.Reason != rejected.Reason ||
		cached.Processes != 0 || !slices.Equal(cached.Acceptance.CompileError, []string{rejected.Key}) {
		t.Errorf("cached: %s (%q), %d processes, %+v", m.Status, m.Reason, cached.Processes, cached.Acceptance)
	}
	edit(t, filepath.Join(dir, "calc", "calc.go"), "nil := 0\n\t_ = nil", "n := 0\n\t_ = n")
	recheck := run(t, dir, func(c *Config) { c.Only = []string{rejected.Key} })
	if m := find(t, recheck, "Check", "ErrorReturn", "return a, nil"); m.Status != Killed || m.Reason != "" ||
		!slices.Equal(recheck.Acceptance.Killed, []string{rejected.Key}) || len(recheck.Acceptance.CompileError) != 0 {
		t.Errorf("return a, nil once it compiles: %s (%q), %+v", m.Status, m.Reason, recheck.Acceptance)
	}
}

// TestOperandsShownAlike: the left and the right operand alone of
// eq(s, "a  b") && eq(s, "a b") show alike, but are two mutants, each with
// its verdict: the test kills the right one alone, not the left one.
func TestOperandsShownAlike(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go":      "package calc\n\nfunc eq(a, b string) bool { return a == b }\n\nfunc F(s string) bool { return eq(s, \"a  b\") && eq(s, \"a b\") }\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tif F(\"a b\") {\n\t\tt.Fatal()\n\t}\n}\n",
	})
	var got []string
	for _, m := range run(t, dir, nil).Mutants {
		if m.Func == "F" && m.Mutator == "LogicalOperator" {
			got = append(got, m.Shown()+" "+m.Status)
		}
	}
	slices.Sort(got)
	if want := `[eq(s, "a b") || eq(s, "a b") Killed left operand: eq(s, "a b") Survived right operand: eq(s, "a b") Killed]`; fmt.Sprint(got) != want {
		t.Errorf("logical mutants %v, want %s", got, want)
	}
}

// TestExitZeroInTestKills: a mutant that makes a test call os.Exit(0) is
// killed, as under go test.
func TestExitZeroInTestKills(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go":      "package calc\n\nimport \"os\"\n\nfunc Check(ok bool) {\n\tif !ok {\n\t\tos.Exit(0)\n\t}\n}\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestCheck(t *testing.T) {\n\tCheck(true)\n}\n",
	})
	res := run(t, dir, nil)
	if m := find(t, res, "Check", "ConditionalExpression", "true"); m.Status != Killed {
		t.Errorf("!ok -> true: %s, want Killed", m.Status)
	}
}

// TestPanicInfects: the original panics where a mutant does not (an integer
// division by zero); a test that expects the panic kills the mutant, which
// the dry run must not call not infected.
func TestPanicInfects(t *testing.T) {
	endToEnd(t)
	panics := "func panics(t *testing.T, f func()) {\n\tt.Helper()\n\tdefer func() {\n\t\tif recover() == nil {\n\t\t\tt.Fatal(\"no panic\")\n\t\t}\n\t}()\n\tf()\n}\n"
	dir := module(t, map[string]string{
		"calc/calc.go": "package calc\n\nfunc Div(a, b int) int { return a / b }\n\nfunc Rem(a, b int) int { return a % b }\n\n" +
			"func Pos(a, b int) bool {\n\tif a/b > 0 {\n\t\treturn true\n\t}\n\treturn false\n}\n\n" +
			"func Both(p bool, a, b int) bool { return p && a/b > 0 }\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\n" + panics +
			"\nfunc TestDivByZero(t *testing.T) { panics(t, func() { Div(1, 0) }) }\n" +
			"\nfunc TestRemByZero(t *testing.T) { panics(t, func() { Rem(1, 0) }) }\n" +
			"\nfunc TestPosByZero(t *testing.T) { panics(t, func() { Pos(1, 0) }) }\n" +
			"\nfunc TestBothByZero(t *testing.T) { panics(t, func() { Both(true, 1, 0) }) }\n",
	})
	res := run(t, dir, nil)
	for _, c := range []struct{ fn, mutator, replacement string }{
		{"Div", "ArithmeticOperator", "a * b"},      // the original's division panics
		{"Rem", "ArithmeticOperator", "a * b"},      // so does its remainder
		{"Pos", "ConditionalExpression", "true"},    // skips the condition that panics
		{"Both", "LogicalOperator", "p || a/b > 0"}, // skips the operand that panics
	} {
		if m := find(t, res, c.fn, c.mutator, c.replacement); m.Status != Killed {
			t.Errorf("%s %s: %s/%s, want Killed", c.fn, c.replacement, m.Status, m.Reason)
		}
	}
}

// TestInheritedRuntimeEnv: the runtime's variables in gomutator's own
// environment (gomutator run by a test under gomutator) do not reach the
// test binaries.
func TestInheritedRuntimeEnv(t *testing.T) {
	endToEnd(t)
	t.Setenv("GOMUTATOR_MODE", "dry")
	t.Setenv("GOMUTATOR_OUT", filepath.Join(t.TempDir(), "outer.txt"))
	dir := module(t, map[string]string{
		"calc/calc.go":      "package calc\n\nfunc Add(a, b int) int { return a + b }\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 3) != 5 {\n\t\tt.Fatal()\n\t}\n}\n",
	})
	res := run(t, dir, nil)
	if m := find(t, res, "Add", "ArithmeticOperator", "a - b"); m.Status != Killed {
		t.Errorf("a - b: %s, want Killed", m.Status)
	}
}

// TestOutsideInputsRunAgain: a file outside testdata and an environment
// variable that the tests read are part of their fingerprints.
func TestOutsideInputsRunAgain(t *testing.T) {
	endToEnd(t)
	t.Setenv("CALC_MODE", "a")
	dir := module(t, map[string]string{
		"fixtures/limit.txt": "5\n",
		"calc/calc.go":       "package calc\n\nfunc Over(n, limit int) bool { return n > limit }\n",
		"calc/calc_test.go":  "package calc\n\nimport (\n\t\"os\"\n\t\"strconv\"\n\t\"strings\"\n\t\"testing\"\n)\n\nfunc TestOver(t *testing.T) {\n\tb, _ := os.ReadFile(\"../fixtures/limit.txt\")\n\tlimit, _ := strconv.Atoi(strings.TrimSpace(string(b)))\n\t_ = os.Getenv(\"CALC_MODE\")\n\tif !Over(limit+1, limit) || Over(limit, limit) {\n\t\tt.Fatal()\n\t}\n}\n",
	})
	run(t, dir, nil)
	if again := run(t, dir, nil); again.Ran != 0 {
		t.Fatalf("ran %d mutants with nothing changed", again.Ran)
	}
	if err := os.WriteFile(filepath.Join(dir, "fixtures", "limit.txt"), []byte("7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := run(t, dir, nil); res.Ran == 0 || res.Timing.DryRun == 0 {
		t.Errorf("a file the tests read changed: ran %d, dry run %v", res.Ran, res.Timing.DryRun)
	}
	t.Setenv("CALC_MODE", "b")
	if res := run(t, dir, nil); res.Ran == 0 {
		t.Error("a variable the tests read changed: nothing ran")
	}
}

// TestExampleOutputRunsAgain: go test compares what an example prints with
// the comment that ends it, which is part of the example's fingerprint.
func TestExampleOutputRunsAgain(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go":      "package calc\n\nfunc F(up bool) string {\n\tif up {\n\t\treturn \"a\\nb\"\n\t}\n\treturn \"b\\na\"\n}\n",
		"calc/calc_test.go": "package calc\n\nimport \"fmt\"\n\nfunc ExampleF() {\n\tfmt.Println(F(true))\n\t// Output:\n\t// a\n\t// b\n}\n",
	})
	if m := find(t, run(t, dir, nil), "F", "ConditionalExpression", "false"); m.Status != Killed {
		t.Fatalf("up -> false: %s, want Killed", m.Status)
	}
	edit(t, filepath.Join(dir, "calc", "calc_test.go"), "// Output:", "// Unordered output:")
	if m := find(t, run(t, dir, nil), "F", "ConditionalExpression", "false"); m.Status != Survived {
		t.Errorf("up -> false against unordered output: %s, want Survived", m.Status)
	}
}

// TestExampleRecoversExit: an example that recovers the panic of an
// os.Exit(0) in it goes on, and so do the examples after it: what they
// reach counts.
func TestExampleRecoversExit(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go": "package calc\n\nfunc Pos(x int) bool {\n\treturn x > 0\n}\n",
		"calc/calc_test.go": "package calc\n\nimport (\n\t\"fmt\"\n\t\"os\"\n)\n\n" +
			"func ExamplePos_first() {\n\tfunc() {\n\t\tdefer func() { _ = recover() }()\n\t\tos.Exit(0)\n\t}()\n\tfmt.Println(\"OK\")\n\t// Output: OK\n}\n\n" +
			"func ExamplePos_second() {\n\tfmt.Println(Pos(0))\n\t// Output: false\n}\n",
	})
	if m := find(t, run(t, dir, nil), "Pos", "EqualityOperator", "x >= 0"); m.Status != Killed {
		t.Errorf("x > 0 -> x >= 0: %s, want Killed", m.Status)
	}
}

// TestFramesReadInTests: a test file that puts a reader of the stack into
// the package's function value keeps the copies away from the functions
// that call one: the reader sees their own names, as without gomutator.
func TestFramesReadInTests(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go": "package calc\n\nvar Via func() string\n\nfunc Name() string { return Via() }\n\nfunc Double(x int) int { return x * 2 }\n",
		"calc/calc_test.go": "package calc\n\nimport (\n\t\"runtime\"\n\t\"testing\"\n)\n\n" +
			"func init() {\n\tVia = func() string {\n\t\tpc, _, _, _ := runtime.Caller(1)\n\t\treturn runtime.FuncForPC(pc).Name()\n\t}\n}\n\n" +
			"func TestDouble(t *testing.T) {\n\tif Double(2) != 4 && Name() == \"example.com/m/calc.Name\" {\n\t\tt.Fatal(Double(2))\n\t}\n}\n",
	})
	if m := find(t, run(t, dir, nil), "Double", "ArithmeticOperator", "x / 2"); m.Status != Killed {
		t.Errorf("x * 2 -> x / 2: %s, want Killed", m.Status)
	}
}

// TestFramesThroughTestNames: a test that puts the package's own reader of
// the stack into its function value (via = where, without importing runtime
// itself) sees the function that calls it, which has no copy; an edit of the
// test alone that starts or stops doing so decides again what it kills.
func TestFramesThroughTestNames(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go": "package calc\n\nimport \"runtime\"\n\nfunc where() string {\n\tpc, _, _, _ := runtime.Caller(1)\n\treturn runtime.FuncForPC(pc).Name()\n}\n\n" +
			"var via func() string\n\nfunc Name(n int) string {\n\tif n > 0 {\n\t\treturn via()\n\t}\n\treturn \"\"\n}\n\nfunc Double(x int) int { return x * 2 }\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc init() { via = func() string { return \"\" } }\n\n" +
			"func TestDouble(t *testing.T) {\n\tif Double(2) != 4 && Name(1) == \"example.com/m/calc.Name\" {\n\t\tt.Fatal(Double(2))\n\t}\n}\n",
	})
	if m := find(t, run(t, dir, nil), "Double", "ArithmeticOperator", "x / 2"); m.Status != Survived {
		t.Errorf("x * 2 -> x / 2: %s, want Survived", m.Status)
	}
	test := filepath.Join(dir, "calc", "calc_test.go")
	for i, c := range []struct{ from, to, want string }{
		{"via = func() string { return \"\" }", "via = where", Killed},
		{"via = where", "via = func() string { return \"\" }", Survived},
	} {
		edit(t, test, c.from, c.to)
		cached := run(t, dir, nil)
		fresh := run(t, dir, func(c *Config) { c.NoCache, c.CacheDir = true, t.TempDir() })
		if m := find(t, fresh, "Double", "ArithmeticOperator", "x / 2"); m.Status != c.want {
			t.Fatalf("edit %d: x * 2 -> x / 2 without the cache %s, want %s", i, m.Status, c.want)
		}
		sameVerdicts(t, cached, fresh)
	}
}

// TestFramesReadInAnotherPackage: a reader of the stack in another package,
// which a test puts into the package's function value, sees the function
// that calls the value as go test does, both ways (the test fails if it
// sees it, or if it does not): that function has no copy, whatever the
// test files read. An edit of a benchmark that does not run (it starts
// reading the stack itself) changes nothing.
func TestFramesReadInAnotherPackage(t *testing.T) {
	endToEnd(t)
	for _, c := range []struct{ cmp, want string }{{"==", Killed}, {"!=", Survived}} {
		dir := module(t, map[string]string{
			"q/q.go":       "package q\n\nimport \"runtime\"\n\nfunc Where() string {\n\tpc, _, _, _ := runtime.Caller(1)\n\treturn runtime.FuncForPC(pc).Name()\n}\n",
			"calc/calc.go": "package calc\n\nvar via func() string\n\nfunc Name(n int) string {\n\tif n > 0 {\n\t\treturn via()\n\t}\n\treturn \"\"\n}\n\nfunc Double(x int) int { return x * 2 }\n",
			"calc/calc_test.go": "package calc\n\nimport (\n\t\"runtime\"\n\t\"testing\"\n\n\t\"example.com/m/q\"\n)\n\nfunc init() { via = q.Where }\n\n" +
				"func TestDouble(t *testing.T) {\n\tif Double(2) != 4 && Name(1) " + c.cmp + " \"example.com/m/calc.Name\" {\n\t\tt.Fatal(Double(2))\n\t}\n}\n\n" +
				"func BenchmarkUnused(b *testing.B) { _ = runtime.GOOS }\n",
		})
		if m := find(t, run(t, dir, nil), "Double", "ArithmeticOperator", "x / 2"); m.Status != c.want {
			t.Errorf("Name(1) %s Name: x * 2 -> x / 2 %s, want %s", c.cmp, m.Status, c.want)
		}
		edit(t, filepath.Join(dir, "calc", "calc_test.go"), "_ = runtime.GOOS", "_, _, _, _ = runtime.Caller(0)")
		cached := run(t, dir, nil)
		fresh := run(t, dir, func(c *Config) { c.NoCache, c.CacheDir = true, t.TempDir() })
		if m := find(t, fresh, "Double", "ArithmeticOperator", "x / 2"); m.Status != c.want {
			t.Errorf("Name(1) %s Name, the benchmark reading the stack: x * 2 -> x / 2 %s, want %s", c.cmp, m.Status, c.want)
		}
		sameVerdicts(t, cached, fresh)
	}
}

// TestFileHash: a file's hash of this run or the last is taken while its
// size, modification time and change time are the same; past an edit with
// the modification time set back, the file is hashed again.
func TestFileHash(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(path, []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	e := &engine{root: dir, snap: newSnapshot(), next: newSnapshot()}
	h, err := e.fileHash(path)
	if err != nil || !e.hashesChanged {
		t.Fatalf("hash %q, %v; changed %v", h, err, e.hashesChanged)
	}
	fh := e.next.Hashes["a.txt"]
	fh.Hash = "this run"
	e.next.Hashes["a.txt"] = fh
	if got, _ := e.fileHash(path); got != "this run" {
		t.Errorf("hashed again in the same run: %q", got)
	}
	fh.Hash = "last run"
	e.snap, e.next = newSnapshot(), newSnapshot()
	e.snap.Hashes["a.txt"] = fh
	if got, _ := e.fileHash(path); got != "last run" || e.next.Hashes["a.txt"] != fh {
		t.Errorf("hashed again after the last run: %q", got)
	}
	if !hasChangeTime {
		return
	}
	if err := os.WriteFile(path, []byte("two"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	e.next = newSnapshot()
	if got, _ := e.fileHash(path); got == "last run" || got == h {
		t.Errorf("an edit with the modification time set back: hash %q", got)
	}
}

// TestRestoredModTime: a file edited to the same size, its modification time
// set back, is hashed again (its change time cannot be set back).
func TestRestoredModTime(t *testing.T) {
	endToEnd(t)
	if !hasChangeTime {
		t.Skip("no change time here")
	}
	dir := module(t, map[string]string{
		"calc/calc.go":      "package calc\n\nfunc F(x int) int {\n\tif x == 0 {\n\t\treturn hidden()\n\t}\n\treturn 1\n}\n",
		"calc/hidden.go":    "package calc\n\nfunc hidden() int { return 2 }\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tif F(1) != 1 {\n\t\tt.Fatal()\n\t}\n}\n",
	})
	path := filepath.Join(dir, "calc", "hidden.go")
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if m := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0"); m.Status != Killed {
		t.Fatalf("x != 0: %s, want Killed", m.Status)
	}
	edit(t, path, "return 2", "return 1")
	if err := os.Chtimes(path, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	if m := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0"); m.Status != Survived {
		t.Errorf("x != 0 once hidden returns 1: %s, want Survived", m.Status)
	}
}

// TestChildProcessCoverage: a command the tests run with go run contains the
// mutants, and what it reaches counts for the test that started it.
func TestChildProcessCoverage(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"greet/greet.go":          "package greet\n\nfunc Hello(name string) string { return \"hello \" + name }\n",
		"cmd/hello/main.go":       "package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\n\t\"example.com/m/greet\"\n)\n\nfunc main() { fmt.Print(greet.Hello(os.Args[1])) }\n",
		"cmd/hello/hello_test.go": "package main\n\nimport (\n\t\"os/exec\"\n\t\"testing\"\n)\n\nfunc TestHello(t *testing.T) {\n\tout, err := exec.Command(\"go\", \"run\", \".\", \"world\").CombinedOutput()\n\tif err != nil || string(out) != \"hello world\" {\n\t\tt.Fatalf(\"%v: %s\", err, out)\n\t}\n}\n",
	})
	res := run(t, dir, nil)
	m := find(t, res, "Hello", "StringLiteral", `""`)
	if m.Status != Killed || !slices.Contains(m.CoveredBy, testID("example.com/m/cmd/hello", "TestHello")) {
		t.Errorf("\"hello \" -> \"\": %s, covered by %v; want killed by TestHello", m.Status, m.CoveredBy)
	}
}

// TestHotLoopInACommand: the hit limit does not apply in a command the tests
// run, whose hits the dry run does not count: a mutant it runs a million
// times and the tests do not detect survives.
func TestHotLoopInACommand(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go":          "package calc\n\nfunc Pos(x int) bool { return x > 0 }\n",
		"cmd/loop/main.go":      "package main\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/m/calc\"\n)\n\nfunc main() {\n\tfor i := 0; i < 1_000_010; i++ {\n\t\tcalc.Pos(i%3 - 1)\n\t}\n\tfmt.Print(\"ok\")\n}\n",
		"cmd/loop/loop_test.go": "package main\n\nimport (\n\t\"os/exec\"\n\t\"testing\"\n)\n\nfunc TestLoop(t *testing.T) {\n\tout, err := exec.Command(\"go\", \"run\", \".\").CombinedOutput()\n\tif err != nil || string(out) != \"ok\" {\n\t\tt.Fatalf(\"%v: %s\", err, out)\n\t}\n}\n",
	})
	if m := find(t, run(t, dir, nil), "Pos", "EqualityOperator", "x >= 0"); m.Status != Survived {
		t.Errorf("x >= 0: %s/%s, want Survived", m.Status, m.Reason)
	}
}

// TestSwapThatPanicsOtherwise: slices.Min of an empty slice panics with its
// own name, which a test can check: the swap to slices.Max is run, not
// decided not infected.
func TestSwapThatPanicsOtherwise(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go": "package calc\n\nimport \"slices\"\n\nfunc M(v []int) int { return slices.Min(v) }\n",
		"calc/calc_test.go": "package calc\n\nimport (\n\t\"fmt\"\n\t\"strings\"\n\t\"testing\"\n)\n\n" +
			"func TestEmpty(t *testing.T) {\n\tdefer func() {\n\t\tif r := recover(); !strings.Contains(fmt.Sprint(r), \"Min\") {\n\t\t\tt.Fatal(r)\n\t\t}\n\t}()\n\tM(nil)\n}\n",
	})
	if m := find(t, run(t, dir, nil), "M", "MethodExpression", "slices.Max(v)"); m.Status != Killed {
		t.Errorf("slices.Max(v): %s/%s, want Killed", m.Status, m.Reason)
	}
}

// TestNamedConstantOfAnotherPackage: the use of a constant another package
// of the module declares is mutated.
func TestNamedConstantOfAnotherPackage(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"limit/limit.go":    "package limit\n\nconst Max = 3\n",
		"cart/cart.go":      "package cart\n\nimport \"example.com/m/limit\"\n\nfunc Full(n int) bool { return n >= limit.Max }\n",
		"cart/cart_test.go": "package cart\n\nimport \"testing\"\n\nfunc TestFull(t *testing.T) {\n\tif Full(2) || !Full(3) {\n\t\tt.Fatal()\n\t}\n}\n",
	})
	res := run(t, dir, nil)
	for _, repl := range []string{"2", "4"} {
		// limit is used only in limit.Max, so the hand-applicable replacement
		// keeps the import referenced.
		if m := find(t, res, "Full", "NamedConstant", "func() int { if false { _ = limit.Max }; return "+repl+" }()"); m.Status != Killed {
			t.Errorf("limit.Max -> %s: %s/%s, want Killed", repl, m.Status, m.Reason)
		}
	}
}

// A test that sees the uninstrumented copies (twin.go), here through the
// name of its caller, passes in the dry run, which has no copies, and fails
// in every mutant run that uses them. The binary then runs without the
// copies, and a mutant the test does not check survives instead of being
// killed by them.
func TestTwinsOffWhenTestsSeeThem(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go":      "package calc\n\nimport \"runtime\"\n\nfunc where() string {\n\tpc, _, _, _ := runtime.Caller(1)\n\treturn runtime.FuncForPC(pc).Name()\n}\n\nfunc Name(n int) string {\n\tif n > 0 {\n\t\treturn where()\n\t}\n\treturn \"\"\n}\n\nfunc Double(x int) int {\n\treturn x * 2\n}\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestName(t *testing.T) {\n\tDouble(2)\n\tif got := Name(1); got != \"example.com/m/calc.Name\" {\n\t\tt.Fatal(got)\n\t}\n}\n",
	})
	res := run(t, dir, nil)
	if m := find(t, res, "Double", "ArithmeticOperator", "x / 2"); m.Status != Survived {
		t.Errorf("x * 2 -> x / 2: %s, want survived (the test does not check Double)", m.Status)
	}
}

// TestWorkspaceWritesOnlyTheCache: in a go.work workspace, the packages of
// another module of the workspace are outside the module root; their
// instrumentation goes into the cache like any other, and no file outside
// the cache is created or changed.
func TestWorkspaceWritesOnlyTheCache(t *testing.T) {
	endToEnd(t)
	t.Setenv("GOWORK", "auto") // the fixture's go.work, whatever go test's environment names
	ws := t.TempDir()
	files := map[string]string{
		"go.work":                  "go 1.27\n\nuse (\n\t./apps/service\n\t./libs/math\n)\n",
		"apps/service/go.mod":      "module example.com/service\n\ngo 1.27\n\nrequire example.com/math v0.0.0\n",
		"apps/service/svc.go":      "package service\n\nimport \"example.com/math\"\n\nfunc Double(x int) int { return math.Add(x, x) }\n",
		"apps/service/svc_test.go": "package service\n\nimport \"testing\"\n\nfunc TestDouble(t *testing.T) {\n\tif Double(2) != 4 {\n\t\tt.Fatal()\n\t}\n}\n",
		"libs/math/go.mod":         "module example.com/math\n\ngo 1.27\n",
		"libs/math/math.go":        "package math\n\nfunc Add(a, b int) int { return a + b }\n",
	}
	for rel, src := range files {
		p := filepath.Join(ws, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	listing := func() string {
		var out []string
		_ = filepath.WalkDir(ws, func(p string, d os.DirEntry, err error) error {
			if d.IsDir() && d.Name() == ".gomutator" {
				return filepath.SkipDir
			}
			b, _ := os.ReadFile(p)
			rel, _ := filepath.Rel(ws, p)
			out = append(out, fmt.Sprintf("%s %x", rel, b))
			return nil
		})
		return strings.Join(out, "\n")
	}
	before := listing()
	dir := filepath.Join(ws, "apps", "service")
	res := run(t, dir, nil)
	if after := listing(); after != before {
		t.Errorf("files outside the cache changed:\n%s\nbefore:\n%s", after, before)
	}
	if m := find(t, res, "Double", "FnValue", "return 0"); m.Status != Killed {
		t.Errorf("Double: %s", m.Status)
	}
}

// TestHotSiteNotTimedOut: every mutant of a site evaluated more than the
// least hit limit gets a limit from the site's count, not only the first.
func TestHotSiteNotTimedOut(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go": "package calc\n\nfunc Pos(x int) bool { return x > 0 }\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\n" +
			"func TestPos(t *testing.T) {\n\tfor i := range 1_000_010 {\n\t\t_ = Pos(i%2*2 - 1)\n\t}\n}\n",
	})
	res := run(t, dir, nil)
	for _, m := range res.Mutants {
		if m.Func == "Pos" && m.Status == Timeout {
			t.Errorf("%s %s: Timeout", m.Mutator, m.Replacement)
		}
	}
}

// TestLocalReplaceRunsAgain: an edit to a module replaced by a directory is
// not answered with the last run's verdicts: here it breaks the tests, as
// it does without the cache.
func TestLocalReplaceRunsAgain(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"lib/go.mod":        "module dep.example/lib\n\ngo 1.27\n",
		"lib/lib.go":        "package lib\n\nfunc Double(x int) int { return 2 * x }\n",
		"calc/calc.go":      "package calc\n\nimport \"dep.example/lib\"\n\nfunc F(x int) int { return lib.Double(x) + 1 }\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tif F(2) != 5 {\n\t\tt.Fatal(F(2))\n\t}\n}\n",
	})
	f, err := os.OpenFile(filepath.Join(dir, "go.mod"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("\nrequire dep.example/lib v0.0.0\n\nreplace dep.example/lib => ./lib\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	run(t, dir, nil)
	edit(t, filepath.Join(dir, "lib", "lib.go"), "2 * x", "3 * x")
	if _, err := Run(context.Background(), Config{Dir: dir, CacheDir: filepath.Join(dir, ".gomutator"), Jobs: 4}); err == nil {
		t.Error("tests that fail without mutants: no error")
	}
}

// TestLocalReplaceAssembly: so is an edit to the assembly of a package of a
// module replaced by a directory.
func TestLocalReplaceAssembly(t *testing.T) {
	endToEnd(t)
	asm := map[string]string{
		"arm64": "#include \"textflag.h\"\n\nTEXT ·Double(SB), NOSPLIT, $0-16\n\tMOVD x+0(FP), R0\n\tLSL $1, R0, R0\n\tMOVD R0, ret+8(FP)\n\tRET\n",
		"amd64": "#include \"textflag.h\"\n\nTEXT ·Double(SB), NOSPLIT, $0-16\n\tMOVQ x+0(FP), AX\n\tSHLQ $1, AX\n\tMOVQ AX, ret+8(FP)\n\tRET\n",
	}[runtime.GOARCH]
	if asm == "" {
		t.Skip("no assembly for " + runtime.GOARCH)
	}
	dir := module(t, map[string]string{
		"lib/go.mod":                          "module dep.example/lib\n\ngo 1.27\n",
		"lib/lib.go":                          "package lib\n\nfunc Double(x int) int\n",
		"lib/double_" + runtime.GOARCH + ".s": asm,
		"calc/calc.go":                        "package calc\n\nimport \"dep.example/lib\"\n\nfunc F(x int) int { return lib.Double(x) + 1 }\n",
		"calc/calc_test.go":                   "package calc\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tif F(2) != 5 {\n\t\tt.Fatal(F(2))\n\t}\n}\n",
	})
	f, err := os.OpenFile(filepath.Join(dir, "go.mod"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("\nrequire dep.example/lib v0.0.0\n\nreplace dep.example/lib => ./lib\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	run(t, dir, nil)
	edit(t, filepath.Join(dir, "lib", "double_"+runtime.GOARCH+".s"), "$1", "$2")
	if _, err := Run(context.Background(), Config{Dir: dir, CacheDir: filepath.Join(dir, ".gomutator"), Jobs: 4}); err == nil {
		t.Error("tests that fail without mutants: no error")
	}
}

// TestBuildFilesRunAgain: an edit to the assembly of the module's own
// package, or to the C header of a cgo package, changes what the tests see
// through no Go function: the tests that link it run again (Input returns 1:
// x > 0 -> x >= 0 survives).
func TestBuildFilesRunAgain(t *testing.T) {
	endToEnd(t)
	asm := map[string]string{
		"arm64": "TEXT ·Input(SB), $0-8\n\tMOVD $0, R0\n\tMOVD R0, ret+0(FP)\n\tRET\n",
		"amd64": "TEXT ·Input(SB), $0-8\n\tMOVQ $0, ret+0(FP)\n\tRET\n",
	}[runtime.GOARCH]
	if asm == "" {
		t.Skip("no assembly for " + runtime.GOARCH)
	}
	top := "package top\n\nimport (\n\t\"testing\"\n\n\t\"example.com/m/calc\"\n\t\"example.com/m/in\"\n)\n\nfunc TestTop(t *testing.T) {\n\tif x := in.Input(); calc.Pos(x) != (x > 0) {\n\t\tt.Fatal(x)\n\t}\n}\n"
	files := map[string]string{
		"calc/calc.go":                   "package calc\n\nfunc Pos(x int) bool { return x > 0 }\n",
		"in/in.go":                       "package in\n\nfunc Input() int\n",
		"in/in_" + runtime.GOARCH + ".s": asm,
		"top/top_test.go":                top,
	}
	cgo := os.Getenv("CGO_ENABLED") != "0"
	if cgo {
		files["c/c.go"] = "package c\n\n// #include \"c.h\"\nimport \"C\"\n\nfunc Input() int { return int(C.input) }\n"
		files["c/c.h"] = "#define input 0\n"
		files["ctop/ctop_test.go"] = strings.ReplaceAll(strings.ReplaceAll(top, "package top", "package ctop"), "/m/in", "/m/c")
		files["ctop/ctop_test.go"] = strings.ReplaceAll(files["ctop/ctop_test.go"], "in.Input", "c.Input")
	}
	dir := module(t, files)
	run(t, dir, nil)
	edit(t, filepath.Join(dir, "in", "in_"+runtime.GOARCH+".s"), "$0,", "$1,")
	if cgo {
		edit(t, filepath.Join(dir, "c", "c.h"), "input 0", "input 1")
	}
	cached := run(t, dir, nil)
	fresh := run(t, dir, func(c *Config) { c.NoCache, c.CacheDir = true, t.TempDir() })
	sameVerdicts(t, cached, fresh)
	if s := find(t, fresh, "Pos", "EqualityOperator", "x >= 0").Status; s != Survived {
		t.Errorf("x >= 0 without the cache: %s, want Survived", s)
	}
}

// TestTestMainTakingT: TestMain(t *testing.T) is a test (go test runs it
// as one): gomutator's TestMain goes into the external test package, and the
// test after it reaches and kills the mutant.
func TestTestMainTakingT(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go":      "package calc\n\nfunc Pos(x int) bool { return x > 0 }\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestMain(t *testing.T) {}\n\nfunc TestZ(t *testing.T) {\n\tif Pos(0) {\n\t\tt.Fatal(0)\n\t}\n}\n",
	})
	res := run(t, dir, func(c *Config) { c.NoCache = true })
	if m := find(t, res, "Pos", "EqualityOperator", "x >= 0"); m.Status != Killed {
		t.Errorf("x >= 0: %s/%s, want Killed", m.Status, m.Reason)
	}
}

// TestTestMainNamedElsewhere: the name TestMain taken in the package by a
// file that is no test file (var TestMain), or by an import's name in a
// file of the package (a test file's, a non-test file's): gomutator's
// TestMain goes into the external test package, and the test kills the
// mutant.
func TestTestMainNamedElsewhere(t *testing.T) {
	endToEnd(t)
	for name, files := range map[string]map[string]string{
		"a variable":                    {"calc/var.go": "package calc\n\nvar TestMain = 1\n"},
		"an import of a test file":      {"calc/imp_test.go": "package calc\n\nimport TestMain \"fmt\"\n\nvar _ = TestMain.Sprint\n"},
		"an import of a file not tests": {"calc/imp.go": "package calc\n\nimport TestMain \"fmt\"\n\nvar _ = TestMain.Sprint\n"},
	} {
		files["calc/calc.go"] = "package calc\n\nfunc Pos(x int) bool { return x > 0 }\n"
		files["calc/calc_test.go"] = "package calc\n\nimport \"testing\"\n\nfunc TestZ(t *testing.T) {\n\tif Pos(0) {\n\t\tt.Fatal(0)\n\t}\n}\n"
		dir := module(t, files)
		res, err := Run(context.Background(), Config{Dir: dir, CacheDir: filepath.Join(dir, ".gomutator"), Jobs: 4, NoCache: true})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if m := find(t, res, "Pos", "EqualityOperator", "x >= 0"); m.Status != Killed {
			t.Errorf("%s: x >= 0: %s/%s, want Killed", name, m.Status, m.Reason)
		}
	}
}

// TestKillerNotFromPrintedResults: a test that prints the results of a
// test binary it ran (a failing TestGhost, no test here; TestInner, a test
// here that passed) is the killer, not the tests those results name.
func TestKillerNotFromPrintedResults(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go": "package calc\n\nfunc Pos(x int) bool { return x > 0 }\n",
		"calc/calc_test.go": `package calc

import (
	"fmt"
	"testing"
)

func TestInner(t *testing.T) { _ = Pos(1) }

func TestOuter(t *testing.T) {
	if Pos(0) {
		fmt.Print("--- FAIL: TestGhost (0.00s)\n--- FAIL: TestInner (0.00s)\nFAIL\n")
		t.Fatal("Pos(0)")
	}
}
`,
	})
	res := run(t, dir, func(c *Config) { c.NoCache = true })
	if m := find(t, res, "Pos", "EqualityOperator", "x >= 0"); m.Status != Killed || len(m.KilledBy) != 1 || m.KilledBy[0] != "example.com/m/calc#TestOuter" {
		t.Errorf("x >= 0: %s, killed by %v", m.Status, m.KilledBy)
	}
}

// TestTestLogRemoved: a TestMain that removes the test log leaves what the
// tests read unknown: a mutant's run is blind, and an edit to what only the
// mutant reads (mode.txt) is seen.
func TestTestLogRemoved(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/mode.txt": "a",
		"calc/calc.go":  "package calc\n\nfunc Pos(x int) bool { return x > 0 }\n",
		"calc/calc_test.go": `package calc

import (
	"flag"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	code := m.Run()
	if f := flag.Lookup("test.testlogfile"); f != nil && f.Value.String() != "" {
		_ = os.Remove(f.Value.String())
	}
	os.Exit(code)
}

func TestPos(t *testing.T) {
	if !Pos(1) {
		t.Fatal("Pos(1)")
	}
	if Pos(0) {
		if b, _ := os.ReadFile("mode.txt"); string(b) == "a" {
			t.Fatal("mode.txt is a")
		}
	}
}
`,
	})
	run(t, dir, nil)
	edit(t, filepath.Join(dir, "calc", "mode.txt"), "a", "b")
	cached := run(t, dir, nil)
	fresh := run(t, dir, func(c *Config) { c.NoCache, c.CacheDir = true, t.TempDir() })
	sameVerdicts(t, cached, fresh)
	if s := find(t, fresh, "Pos", "EqualityOperator", "x >= 0").Status; s != Survived {
		t.Errorf("x >= 0 without the cache: %s, want Survived", s)
	}
}

// TestTestLogInputs: what a mutant's tests read only under it, as the test
// log has it, decides whether its verdict holds after a change, as the
// mutant applied by hand decides: a file through a link and "..", not there
// yet; a directory changed to; TEMP, which on Unix picks no temporary
// directory; a file read, in a log TestMain garbled after m.Run() (it is
// not whole: blind).
func TestTestLogInputs(t *testing.T) {
	endToEnd(t)
	const calc = "package calc\n\nfunc F(x int) bool { return x == 0 }\n"
	for _, c := range []struct {
		name, test string
		setup      func(t *testing.T, dir string) // before the first run
		change     func(t *testing.T, dir string) // after it: x != 0 survives
	}{
		{"a path through a link and ..", `package calc

import (
	"os"
	"testing"
)

func TestF(t *testing.T) {
	if F(1) {
		b, err := os.ReadFile("redir/../mode")
		if err != nil || string(b) == "a" {
			t.Fatal("mode")
		}
	}
}
`, func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "calc", "mode"), []byte("a"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(dir, "calc", "d", "inner"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join("d", "inner"), filepath.Join(dir, "calc", "redir")); err != nil {
				t.Fatal(err)
			}
		}, func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "calc", "d", "mode"), []byte("b"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"a directory changed to", `package calc

import (
	"os"
	"testing"
)

func TestF(t *testing.T) {
	if F(1) {
		wd, _ := os.Getwd()
		if os.Chdir("gate") == nil {
			t.Cleanup(func() { _ = os.Chdir(wd) })
			t.Fatal("gate")
		}
	}
}
`, func(t *testing.T, dir string) {
			if err := os.Mkdir(filepath.Join(dir, "calc", "gate"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "calc", "gate")); err != nil {
				t.Fatal(err)
			}
		}},
		{"TEMP", `package calc

import (
	"os"
	"testing"
)

func TestF(t *testing.T) {
	if F(1) && os.Getenv("TEMP") == "a" {
		t.Fatal("TEMP")
	}
}
`, func(t *testing.T, _ string) { t.Setenv("TEMP", "a") }, func(t *testing.T, _ string) { t.Setenv("TEMP", "b") }},
		{"a log TestMain garbled", `package calc

import (
	"bytes"
	"flag"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	code := m.Run()
	if f := flag.Lookup("test.testlogfile"); f != nil && f.Value.String() != "" {
		if b, err := os.ReadFile(f.Value.String()); err == nil {
			_ = os.WriteFile(f.Value.String(), bytes.ReplaceAll(b, []byte("open mode\n"), []byte("xpen mode\n")), 0o644)
		}
	}
	os.Exit(code)
}

func TestF(t *testing.T) {
	if F(1) {
		if b, _ := os.ReadFile("mode"); string(b) == "a" {
			t.Fatal("mode a")
		}
	}
}
`, func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "calc", "mode"), []byte("a"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "calc", "mode"), []byte("b"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if runtime.GOOS == "windows" && c.name == "a path through a link and .." {
				t.Skip("Windows resolves .. lexically before symlinks")
			}
			dir := module(t, map[string]string{"calc/calc.go": calc, "calc/calc_test.go": c.test})
			c.setup(t, dir)
			if s := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0").Status; s != Killed {
				t.Fatalf("x != 0: %s, want Killed", s)
			}
			c.change(t, dir)
			if m := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0"); m.Status != Survived {
				t.Errorf("x != 0 after the change: %s (reused %v), want Survived", m.Status, m.Reused)
			}
			if s := find(t, run(t, dir, func(c *Config) { c.NoCache, c.CacheDir = true, t.TempDir() }), "F", "EqualityOperator", "x != 0").Status; s != Survived {
				t.Errorf("x != 0 without the cache: %s, want Survived", s)
			}
		})
	}
}

// TestPanicInATestNotReused: a mutant that makes a subtest panic (a division
// by zero) kills it, by the test that panicked; the verdict is not reused
// when nothing changed (a run that ended at a panic is blind).
func TestPanicInATestNotReused(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go":      "package calc\n\nfunc Div(a, b int) int {\n\tif b == 0 {\n\t\treturn 0\n\t}\n\treturn a / b\n}\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestDiv(t *testing.T) {\n\tt.Run(\"zero\", func(t *testing.T) {\n\t\tif Div(4, 0) != 0 {\n\t\t\tt.Fatal(\"Div(4, 0)\")\n\t\t}\n\t})\n\tif Div(4, 2) != 2 {\n\t\tt.Fatal(\"Div(4, 2)\")\n\t}\n}\n",
	})
	m := find(t, run(t, dir, nil), "Div", "EqualityOperator", "b != 0")
	if m.Status != Killed || len(m.KilledBy) != 1 || m.KilledBy[0] != "example.com/m/calc#TestDiv" {
		t.Errorf("b != 0: %s, killed by %v", m.Status, m.KilledBy)
	}
	if m := find(t, run(t, dir, nil), "Div", "EqualityOperator", "b != 0"); m.Status != Killed || m.Reused {
		t.Errorf("b != 0 with nothing changed: %s, reused %v (want Killed, reused false: panic runs are blind)", m.Status, m.Reused)
	}
}

// TestPanicAsGoTestHasIt: a mutant that makes a test panic is decided as
// go test has it, which ends at the panic, against the mutant applied by
// hand: a cleanup that skips the test ends the panic (it passes); TestMain's
// code after m.Run() does not run, nor, where it exits 0 after a failure,
// does -test.failfast keep a later test's panic from ending go test, which
// does not stop at a failure; a panic(nil) under GODEBUG=panicnil=1
// fails; the panic's value is not formatted (its Format skips the test); a
// test binary the tests start ends with code 2.
func TestPanicAsGoTestHasIt(t *testing.T) {
	endToEnd(t)
	const calc = "package calc\n\nfunc F(x int) bool { return x == 0 }\n"
	for _, c := range []struct {
		name, test, want string
	}{
		{"a cleanup skips", "package calc\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tt.Cleanup(func() { t.SkipNow() })\n\tif F(1) {\n\t\tpanic(\"boom\")\n\t}\n}\n", Survived},
		{"a cleanup skips unless failed", "package calc\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tt.Cleanup(func() {\n\t\tif !t.Failed() {\n\t\t\tt.SkipNow()\n\t\t}\n\t})\n\tif F(1) {\n\t\tpanic(\"boom\")\n\t}\n}\n", Survived},
		{"TestMain exits 0", "package calc\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\tm.Run()\n\tos.Exit(0)\n}\n\nfunc TestF(t *testing.T) {\n\tif F(1) {\n\t\tpanic(\"boom\")\n\t}\n}\n", Killed},
		{"TestMain exits 0 after a failure, before a panic", "package calc\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\tm.Run()\n\tos.Exit(0)\n}\n\nfunc TestA(t *testing.T) {\n\tif F(1) {\n\t\tt.Error(\"A\")\n\t}\n}\n\nfunc TestZ(t *testing.T) {\n\tif F(1) {\n\t\tpanic(\"Z\")\n\t}\n}\n", Killed},
		{"panic(nil)", "//go:debug panicnil=1\n\npackage calc\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tif F(1) {\n\t\tpanic(nil)\n\t}\n}\n", Killed},
		{"a value that skips as formatted", "package calc\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\ntype skipper struct{ t *testing.T }\n\nfunc (s skipper) Format(fmt.State, rune) { s.t.SkipNow() }\n\nfunc TestF(t *testing.T) {\n\tif F(1) {\n\t\tpanic(skipper{t})\n\t}\n}\n", Killed},
		{"a test binary the test starts", "package calc\n\nimport (\n\t\"errors\"\n\t\"os\"\n\t\"os/exec\"\n\t\"testing\"\n)\n\nfunc TestWorker(t *testing.T) {\n\tif os.Getenv(\"WORKER\") == \"\" {\n\t\tt.Skip()\n\t}\n\tif F(1) {\n\t\tpanic(\"worker\")\n\t}\n}\n\nfunc TestParent(t *testing.T) {\n\tcmd := exec.Command(os.Args[0], \"-test.run=^TestWorker$\")\n\tcmd.Env = append(os.Environ(), \"WORKER=1\")\n\terr := cmd.Run()\n\tvar ee *exec.ExitError\n\tif err != nil && !(errors.As(err, &ee) && ee.ExitCode() == 2) {\n\t\tt.Fatalf(\"worker: %v\", err)\n\t}\n}\n", Survived},
	} {
		t.Run(c.name, func(t *testing.T) {
			if runtime.GOOS == "windows" && c.name == "a path through a link and .." {
				t.Skip("Windows resolves .. lexically before symlinks")
			}
			dir := module(t, map[string]string{"calc/calc.go": calc, "calc/calc_test.go": c.test})
			if s := find(t, run(t, dir, func(c *Config) { c.NoCache = true }), "F", "EqualityOperator", "x != 0").Status; s != c.want {
				t.Errorf("x != 0: %s, want %s", s, c.want)
			}
		})
	}
}

// TestPanicCleanupReads: the cleanups of a test a panic left run, in the
// run that recovers it for the records, as go test runs them: before the
// test fails. One that reads a file only then (not failed yet) has the read
// in the records, and the verdict is not reused once the file is there.
func TestPanicCleanupReads(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go": "package calc\n\nfunc F(x int) bool { return x == 0 }\n",
		"calc/calc_test.go": `package calc

import (
	"os"
	"testing"
)

var panicked bool

func TestF(t *testing.T) {
	t.Cleanup(func() {
		if panicked && !t.Failed() {
			if _, err := os.Stat("skip"); err == nil {
				t.SkipNow()
			}
		}
	})
	if F(1) {
		panicked = true
		panic("boom")
	}
}
`,
	})
	if s := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0").Status; s != Killed {
		t.Fatalf("x != 0: %s, want Killed", s)
	}
	if err := os.WriteFile(filepath.Join(dir, "calc", "skip"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if m := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0"); m.Status != Survived {
		t.Errorf("x != 0 once the cleanup skips: %s (reused %v), want Survived", m.Status, m.Reused)
	}
}

// TestPanicRunsAsGoTest: what decides a mutant whose test panics is the
// runs that end at the panic, and what they read, as go test runs them: no
// other run, whose code after the panic (TestMain's after m.Run()) would
// change the files the next mutants' tests read; the cleanups a parent runs
// as its subtest panics read what they read in go test (the parent is still
// in t.Run); a test that keeps a count on disk reads in the runs that
// decided what the verdict is reused by.
func TestPanicRunsAsGoTest(t *testing.T) {
	endToEnd(t)
	const calc = "package calc\n\nfunc F(x int) bool { return x == 0 }\n\nfunc G(x int) bool { return x == 0 }\n"
	t.Run("TestMain's code after a failing m.Run()", func(t *testing.T) {
		dir := module(t, map[string]string{"calc/calc.go": calc, "calc/calc_test.go": `package calc

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	c := m.Run()
	if c != 0 {
		_ = os.WriteFile("stamp", nil, 0o644)
	}
	os.Exit(c)
}

func TestA(t *testing.T) {
	if F(1) {
		panic("A")
	}
}

func TestB(t *testing.T) {
	if G(1) {
		if _, err := os.Stat("stamp"); err == nil {
			t.Fatal("stamp")
		}
	}
}
`})
		res := run(t, dir, func(c *Config) { c.NoCache, c.Jobs = true, 1 })
		if f, g := find(t, res, "F", "EqualityOperator", "x != 0").Status, find(t, res, "G", "EqualityOperator", "x != 0").Status; f != Killed || g != Survived {
			t.Errorf("F's x != 0: %s, G's: %s; want Killed, Survived", f, g)
		}
		if _, err := os.Stat(filepath.Join(dir, "calc", "stamp")); err == nil {
			t.Error("stamp written: TestMain's code after a panic ran")
		}
	})
	t.Run("a parent's cleanup as its subtest panics", func(t *testing.T) {
		dir := module(t, map[string]string{"calc/calc.go": calc, "calc/mode": "a", "calc/calc_test.go": `package calc

import (
	"os"
	"syscall"
	"testing"
)

func TestF(t *testing.T) {
	continued := false
	t.Cleanup(func() {
		if !continued {
			if b, _ := os.ReadFile("mode"); string(b) == "b" {
				syscall.Exit(0)
			}
		}
	})
	t.Run("sub", func(t *testing.T) {
		if F(1) {
			panic("sub")
		}
	})
	continued = true
}
`})
		if s := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0").Status; s != Killed {
			t.Fatalf("x != 0: %s, want Killed", s)
		}
		edit(t, filepath.Join(dir, "calc", "mode"), "a", "b")
		if m := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0"); m.Status != Survived {
			t.Errorf("x != 0 once the cleanup exits 0: %s (reused %v), want Survived", m.Status, m.Reused)
		}
	})
	t.Run("a count on disk", func(t *testing.T) {
		dir := module(t, map[string]string{"calc/calc.go": calc, "calc/mode": "a", "calc/turn": "0", "calc/calc_test.go": `package calc

import (
	"os"
	"strconv"
	"testing"
)

func TestF(t *testing.T) {
	if !F(1) {
		return
	}
	b, _ := os.ReadFile("turn")
	n, _ := strconv.Atoi(string(b))
	_ = os.WriteFile("turn", []byte(strconv.Itoa((n+1)%3)), 0o644)
	if n < 2 {
		if m, _ := os.ReadFile("mode"); string(m) == "b" {
			return
		}
	}
	panic("same location")
}
`})
		serial := func(c *Config) { c.Jobs = 1 }
		if s := find(t, run(t, dir, serial), "F", "EqualityOperator", "x != 0").Status; s != Killed {
			t.Fatalf("x != 0: %s, want Killed", s)
		}
		edit(t, filepath.Join(dir, "calc", "mode"), "a", "b")
		if m := find(t, run(t, dir, serial), "F", "EqualityOperator", "x != 0"); m.Reused {
			t.Error("x != 0 reused once the mode its runs read changed")
		}
	})
}

// TestPanicInTheDryRun: a test that panics without a mutant fails the dry
// run, whatever TestMain's code after m.Run() does: go test ends at the
// panic.
func TestPanicInTheDryRun(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go":      "package calc\n\nfunc F(x int) bool { return x == 0 }\n",
		"calc/calc_test.go": "package calc\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\tm.Run()\n\tos.Exit(0)\n}\n\nfunc TestF(t *testing.T) {\n\tif !F(1) {\n\t\tpanic(\"always\")\n\t}\n}\n",
	})
	if _, err := Run(context.Background(), Config{Dir: dir, CacheDir: t.TempDir(), Jobs: 1}); err == nil {
		t.Error("a test that panics passed the dry run")
	}
}

// TestGeneratedMainBesideItsName: a test file named as gomutator's
// generated TestMain stays, with the test in it that kills the mutant.
func TestGeneratedMainBesideItsName(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go":                   "package calc\n\nfunc Pos(x int) bool { return x > 0 }\n",
		"calc/x_test.go":                 "package calc\n\nimport \"testing\"\n\nfunc TestObserve(t *testing.T) { _ = Pos(1) }\n",
		"calc/zz_gomutator_main_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestOnlyKiller(t *testing.T) {\n\tif Pos(0) {\n\t\tt.Fatal(0)\n\t}\n}\n",
	})
	res := run(t, dir, func(c *Config) { c.NoCache = true })
	if m := find(t, res, "Pos", "EqualityOperator", "x >= 0"); m.Status != Killed {
		t.Errorf("x >= 0: %s, want Killed", m.Status)
	}
}

// TestKillerFromRecords: what TestMain prints after m.Run() (another test
// binary's results naming TestInner, which passed here) does not make the
// killer: the runtime notes which tests failed.
func TestKillerFromRecords(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go": "package calc\n\nfunc Pos(x int) bool { return x > 0 }\n",
		"calc/calc_test.go": `package calc

import (
	"fmt"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	code := m.Run()
	if code != 0 {
		fmt.Print("--- FAIL: TestInner (0.00s)\n    --- FAIL: TestInner/sub (0.00s)\nFAIL\n")
	}
	os.Exit(code)
}

func TestInner(t *testing.T) { _ = Pos(0) } // infected, unchecked

func TestOuter(t *testing.T) {
	if Pos(0) {
		t.Fatal(0)
	}
}
`,
	})
	res := run(t, dir, func(c *Config) { c.NoCache = true })
	if m := find(t, res, "Pos", "EqualityOperator", "x >= 0"); m.Status != Killed || len(m.KilledBy) != 1 || m.KilledBy[0] != "example.com/m/calc#TestOuter" {
		t.Errorf("x >= 0: %s, killed by %v", m.Status, m.KilledBy)
	}
}

// killerThenEdit runs the module of files: F's x != 0 is killed by killer
// (the package's test or example of the name; "" for none named); once the
// test file's first old is new, it survives, without the cache and with it
// (the verdict is not reused through a test that did not kill it). The
// expectations are the mutant applied by hand under go test.
func killerThenEdit(t *testing.T, files map[string]string, killer, old, new string) {
	t.Helper()
	files["calc/calc.go"] = "package calc\n\nfunc F(x int) bool { return x == 0 }\n"
	dir := module(t, files)
	m := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0")
	want := []string{"example.com/m/calc#" + killer}
	if killer == "" {
		want = nil
	}
	if m.Status != Killed || !slices.Equal(m.KilledBy, want) {
		t.Errorf("x != 0: %s, killed by %v, want Killed by %v", m.Status, m.KilledBy, want)
	}
	if old == "" {
		return
	}
	edit(t, filepath.Join(dir, "calc", "calc_test.go"), old, new)
	if m := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0"); m.Status != Survived {
		t.Errorf("x != 0 after the edit: %s (reused %v), want Survived", m.Status, m.Reused)
	}
	if m := find(t, run(t, dir, func(c *Config) { c.NoCache, c.CacheDir = true, t.TempDir() }), "F", "EqualityOperator", "x != 0"); m.Status != Survived {
		t.Errorf("x != 0 after the edit, without the cache: %s, want Survived", m.Status)
	}
}

// TestKillerNotTestMainsOwnTests: the tests TestMain's code runs itself
// after m.Run() (testing.RunTests), which the runtime notes as failing too,
// are not the run's: not a name the binary does not have (which stopped the
// run), nor one of its tests that passed.
func TestKillerNotTestMainsOwnTests(t *testing.T) {
	endToEnd(t)
	const main = `package calc

import (
	"flag"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	code := m.Run()
	if code != 0 {
		_ = flag.Set("test.failfast", "false")
		testing.RunTests(func(string, string) (bool, error) { return true, nil },
			[]testing.InternalTest{{Name: "NAME", F: func(t *testing.T) { t.Fatal("diagnostic suite") }}})
	}
	os.Exit(code)
}

func TestF(t *testing.T) {
	if F(1) {
		t.Fatal("F(1)")
	}
}

func TestWitness(t *testing.T) { _ = F(1) }
`
	for _, name := range []string{"ProbePrivate", "TestWitness"} {
		t.Run(name, func(t *testing.T) {
			src := strings.Replace(main, "NAME", name, 1)
			killerThenEdit(t, map[string]string{"calc/calc_test.go": src}, "TestF", "t.Fatal(\"F(1)\")", "_ = t")
		})
	}
}

// TestKillerOfANestedSuite: a panic of a test a test ran itself
// (testing.RunTests: ProbePrivate, which the binary does not have) ends go
// test, and kills the mutant, as by hand; which of the run's tests it
// ended in is not known, so the kill is named for none, and is not reused.
func TestKillerOfANestedSuite(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go": "package calc\n\nfunc F(x int) bool { return x == 0 }\n",
		"calc/calc_test.go": `package calc

import "testing"

var inner bool

func TestEntry(t *testing.T) {
	if inner && F(1) {
		panic("probe")
	}
}

func TestOuter(t *testing.T) {
	inner = true
	defer func() { inner = false }()
	testing.RunTests(func(string, string) (bool, error) { return true, nil },
		[]testing.InternalTest{{Name: "ProbePrivate", F: TestEntry}})
}
`,
	})
	for i, reused := range []bool{false, false} {
		m := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0")
		if m.Status != Killed || len(m.KilledBy) != 0 || m.Reused != reused {
			t.Errorf("run %d: x != 0: %s, killed by %v, reused %v", i+1, m.Status, m.KilledBy, m.Reused)
		}
	}
}

// TestKillerNotAnExampleItPrinted: an example's failure is noted by no
// record (testing decides it once the example returns, from what it
// printed), and the output can name an example that passed: a test that
// prints another binary's results, or a failing example's own output. The
// killer is the test that failed; where only examples did, the one the
// output names that fails on its own.
func TestKillerNotAnExampleItPrinted(t *testing.T) {
	endToEnd(t)
	const exampleF = "\nfunc ExampleF() {\n\t_ = F(1)\n\tfmt.Println(\"ok\")\n\t// Output: ok\n}\n"
	t.Run("a test prints it", func(t *testing.T) {
		killerThenEdit(t, map[string]string{
			"calc/calc_test.go": "package calc\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\n" +
				"func TestOuter(t *testing.T) {\n\tif F(1) {\n\t\tfmt.Print(\"--- FAIL: ExampleF (0.00s)\\ngot:\\nno\\nwant:\\nok\\n\")\n\t\tt.Fatal(\"F(1)\")\n\t}\n}\n" + exampleF,
		}, "TestOuter", "t.Fatal(\"F(1)\")", "_ = t")
	})
	t.Run("a test that panics prints it", func(t *testing.T) {
		killerThenEdit(t, map[string]string{
			"calc/calc_test.go": "package calc\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\n" +
				"func TestOuter(t *testing.T) {\n\tif F(1) {\n\t\tfmt.Print(\"--- FAIL: ExampleF (0.00s)\\ngot:\\nno\\nwant:\\nok\\n\")\n\t\tpanic(\"boom\")\n\t}\n}\n" + exampleF,
		}, "TestOuter", "panic(\"boom\")", "_ = t")
	})
	t.Run("a failing example prints it", func(t *testing.T) {
		killerThenEdit(t, map[string]string{
			"calc/calc_test.go": "package calc\n\nimport \"fmt\"\n" + exampleF +
				"\nfunc ExampleF_second() {\n\tif F(1) {\n\t\tfmt.Println(\"--- FAIL: ExampleF (0.00s)\")\n\t}\n\tfmt.Println(\"g\")\n\t// Output: g\n}\n",
		}, "ExampleF_second", "", "")
	})
}

// TestEnteredFileNamedAsAMark: a function entered under the mutant in a file
// at the module's root whose name begins as a mark does ("fail helper.go",
// which go builds) is in the verdict's records: edited, it is decided again.
func TestEnteredFileNamedAsAMark(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"x.go":           "package m\n\nfunc F(x int) bool { return x == 0 }\n",
		"fail helper.go": "package m\n\nfunc Hidden() bool { return true }\n",
		"x_test.go":      "package m\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tif F(1) && Hidden() {\n\t\tt.Fatal(\"F(1)\")\n\t}\n}\n",
	})
	if m := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0"); m.Status != Killed {
		t.Fatalf("x != 0: %s, want Killed", m.Status)
	}
	edit(t, filepath.Join(dir, "fail helper.go"), "return true", "return false")
	if m := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0"); m.Status != Survived {
		t.Errorf("x != 0 once Hidden is false: %s (reused %v), want Survived", m.Status, m.Reused)
	}
}

// TestSubtestsDecideWhole: a slow test's subtests that reach the mutant
// decide it only with the others, as go test runs the test, by hand: alone,
// one fails over what another one left out does (reset, after the test's
// own check, which a child's output naming "TestOuter/reset" accompanies)
// or prepares (ready, without which check panics, or fails).
func TestSubtestsDecideWhole(t *testing.T) {
	endToEnd(t)
	const reset = `package calc

import (
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"
)

var marked bool

func TestOuter(t *testing.T) {
	if os.Getenv("CHILD") != "" {
		t.Run("reset", func(t *testing.T) { t.Fatal("child") })
		return
	}
	t.Run("check", func(t *testing.T) { marked = F(1) })
	t.Run("reset", func(t *testing.T) {
		time.Sleep(400 * time.Millisecond)
		marked = false
	})
	if marked {
		cmd := exec.Command(os.Args[0], "-test.run=^TestOuter$/^reset$")
		cmd.Env = append(os.Environ(), "CHILD=1")
		out, _ := cmd.CombinedOutput()
		fmt.Print(string(out))
		t.Fatal("marked")
	}
}
`
	const prepare = "package calc\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\nvar ready bool\n\n" +
		"func TestF(t *testing.T) {\n\tt.Run(\"prepare\", func(t *testing.T) {\n\t\ttime.Sleep(400 * time.Millisecond)\n\t\tready = true\n\t})\n" +
		"\tt.Run(\"check\", func(t *testing.T) {\n\t\tif F(1) && !ready {\n\t\t\tFAIL\n\t\t}\n\t})\n}\n"
	for name, test := range map[string]string{
		"a child names a subtest left out":   reset,
		"a panic before what was prepared":   strings.Replace(prepare, "FAIL", "panic(\"not ready\")", 1),
		"a failure before what was prepared": strings.Replace(prepare, "FAIL", "t.Fatal(\"not ready\")", 1),
	} {
		t.Run(name, func(t *testing.T) {
			dir := module(t, map[string]string{
				"calc/calc.go":      "package calc\n\nfunc F(x int) bool { return x == 0 }\n",
				"calc/calc_test.go": test,
			})
			if m := find(t, run(t, dir, func(c *Config) { c.NoCache = true }), "F", "EqualityOperator", "x != 0"); m.Status != Survived {
				t.Errorf("x != 0: %s, killed by %v, want Survived", m.Status, m.KilledBy)
			}
		})
	}
}

// TestDryRunFailures: the dry run's failing tests are the binary's: a
// result that does not begin a line counts (a cleanup printed no line break
// before testing's), and one of a test the binary does not have is what a
// test printed, another binary's.
func TestDryRunFailures(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go": "package calc\n\nfunc F(x int) bool { return x == 0 }\n",
		"calc/calc_test.go": "package calc\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\n" +
			"func TestOuter(t *testing.T) {\n\t_ = F(1)\n\tfmt.Print(\"\\x16--- FAIL: TestChildOnly (0.00s)\\n\")\n\tt.Cleanup(func() { fmt.Print(\"tail without newline\") })\n\tt.Fail()\n}\n",
	})
	_, err := Run(context.Background(), Config{Dir: dir, CacheDir: t.TempDir(), Jobs: 1})
	if err == nil || !strings.Contains(err.Error(), "; failing tests: TestOuter\n") {
		t.Errorf("dry run: %v", err)
	}
}

// TestTestMainAndInitializers: a mutant that only TestMain's code after
// m.Run() checks is reached and killed; so is one in an initializer that
// hands its value to a call, which a test observes elsewhere.
func TestTestMainAndInitializers(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go": "package calc\n\nfunc Pos(x int) bool { return x > 0 }\n\nvar Seen int\n\n" +
			"func record(n int) int {\n\tSeen = n\n\treturn n\n}\n\nvar registered = record(42)\n",
		"calc/calc_test.go": "package calc\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\n" +
			"func TestMain(m *testing.M) {\n\tcode := m.Run()\n\tif Pos(0) {\n\t\tcode = 1\n\t}\n\tos.Exit(code)\n}\n\n" +
			"func TestPos(t *testing.T) {\n\tif !Pos(1) {\n\t\tt.Fatal(\"Pos(1)\")\n\t}\n}\n\n" +
			"func TestSeen(t *testing.T) {\n\tif Seen != 42 {\n\t\tt.Fatal(Seen)\n\t}\n}\n",
	})
	res := run(t, dir, nil)
	for _, c := range [][3]string{{"Pos", "EqualityOperator", "x >= 0"}, {"var:registered", "NumberLiteral", "43"}} {
		if m := find(t, res, c[0], c[1], c[2]); m.Status != Killed {
			t.Errorf("%s %s: %s/%s, want Killed", c[0], c[2], m.Status, m.Reason)
		}
	}
}

// TestTestMainEndings: the code after m.Run() is recorded however TestMain
// ends through the test files: an os.Exit in a helper of another test file,
// a deferred os.Exit (recorded when it runs, after what follows the defer).
// A TestMain that exits through a package (not a test file) keeps the
// records of m.Run(): the run ends, with a warning, and its verdicts are not
// reused. Nor are the kills the code after m.Run() decided (with no test
// failing): what it read is not in the test log.
func TestTestMainEndings(t *testing.T) {
	endToEnd(t)
	calc := "func Pos(x int) bool { return x > 0 }\n"
	test := "func TestPos(t *testing.T) {\n\tif !Pos(1) {\n\t\tt.Fatal(\"Pos(1)\")\n\t}\n}\n"
	dir := module(t, map[string]string{
		"helper/calc.go":        "package helper\n\n" + calc,
		"helper/calc_test.go":   "package helper\n\nimport \"testing\"\n\nfunc TestMain(m *testing.M) {\n\tcode := m.Run()\n\tif Pos(0) {\n\t\tcode = 1\n\t}\n\tfinish(code)\n}\n\n" + test,
		"helper/exit_test.go":   "package helper\n\nimport \"os\"\n\nfunc finish(code int) { os.Exit(code) }\n",
		"deferred/calc.go":      "package deferred\n\n" + calc,
		"deferred/calc_test.go": "package deferred\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\tdefer os.Exit(m.Run())\n\tif Pos(0) {\n\t\tos.Exit(1)\n\t}\n}\n\n" + test,
		"exiter/exiter.go":      "package exiter\n\nimport \"os\"\n\nfunc Exit(code int) { os.Exit(code) }\n",
		"outside/calc.go":       "package outside\n\n" + calc,
		"outside/calc_test.go":  "package outside\n\nimport (\n\t\"testing\"\n\n\t\"example.com/m/exiter\"\n)\n\nfunc TestMain(m *testing.M) {\n\tcode := m.Run()\n\tif Pos(0) {\n\t\tcode = 1\n\t}\n\texiter.Exit(code)\n}\n\n" + test,
	})
	res := run(t, dir, nil)
	for _, mr := range res.Mutants {
		if mr.Replacement == "x >= 0" && mr.File != "outside/calc.go" && mr.Status != Killed {
			t.Errorf("%s x >= 0: %s/%s, want Killed", mr.File, mr.Status, mr.Reason)
		}
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "/outside: TestMain ended neither") {
		t.Errorf("warnings %q", res.Warnings)
	}
	reused := 0
	for _, mr := range run(t, dir, nil).Mutants {
		afterRun := mr.Status == Killed && len(mr.KilledBy) == 0
		if strings.HasSuffix(mr.File, "/calc.go") && mr.Reused == (mr.File == "outside/calc.go" || afterRun) {
			t.Errorf("%s %s %s: reused %v", mr.File, mr.Mutator, mr.Replacement, mr.Reused)
		}
		if mr.Reused {
			reused++
		}
	}
	if reused == 0 {
		t.Error("nothing reused")
	}
}

// TestLineBreakInFileName: the runtime's records are lines that name files:
// a package with a file whose name holds a line break is left as it is,
// with a warning, as a cgo package is; the others are mutated.
func TestLineBreakInFileName(t *testing.T) {
	endToEnd(t)
	if runtime.GOOS == "windows" {
		t.Skip("Windows forbids newlines in file names")
	}
	test := "import \"testing\"\n\nfunc TestF(t *testing.T) {\n\tif F(2) != 4 {\n\t\tt.Fatal(F(2))\n\t}\n}\n"
	dir := module(t, map[string]string{
		"odd/a\nF.go":       "package odd\n\nfunc F(x int) int { return x + x }\n",
		"odd/odd_test.go":   "package odd\n\n" + test,
		"calc/calc.go":      "package calc\n\nfunc F(x int) int { return x + x }\n",
		"calc/calc_test.go": "package calc\n\n" + test,
	})
	res := run(t, dir, nil)
	for _, m := range res.Mutants {
		if strings.HasPrefix(m.File, "odd/") {
			t.Errorf("mutant of %q", m.File)
		}
	}
	if m := find(t, res, "F", "ArithmeticOperator", "x - x"); m.File != "calc/calc.go" || m.Status != Killed {
		t.Errorf("calc x - x: %s %s", m.File, m.Status)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "/odd: not mutated") {
		t.Errorf("warnings %q", res.Warnings)
	}
}

// TestEnteredOnlyUnderMutant: a kill that went through a function only the
// mutant runs is decided again once that function changes, as without the
// cache.
func TestEnteredOnlyUnderMutant(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go":      "package calc\n\nfunc F(x int) int {\n\tif x == 0 {\n\t\treturn hidden()\n\t}\n\treturn 1\n}\n\nfunc hidden() int { return 2 }\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tif F(1) != 1 {\n\t\tt.Fatal(F(1))\n\t}\n}\n",
	})
	if m := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0"); m.Status != Killed {
		t.Fatalf("x != 0: %s/%s, want Killed", m.Status, m.Reason)
	}
	edit(t, filepath.Join(dir, "calc", "calc.go"), "return 2", "return 1")
	if m := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0"); m.Status != Survived {
		t.Errorf("x != 0 once hidden returns 1: %s/%s, want Survived", m.Status, m.Reason)
	}
}

// TestWhatOnlyTheMutantRuns: a verdict that went through what only the
// mutant runs is decided again once that changes, as without the cache:
// a function the mutant run panics in, one in a file whose name holds a
// space, one a command the test runs enters, a file only the mutant run
// reads; and a function a covering test that is gone ran too.
func TestWhatOnlyTheMutantRuns(t *testing.T) {
	endToEnd(t)
	f := "package calc\n\nfunc F(x int) int {\n\tif x == 0 {\n\t\treturn hidden()\n\t}\n\treturn 1\n}\n"
	testF := "package calc\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tif F(1) != 1 {\n\t\tt.Fatal(F(1))\n\t}\n}\n"
	for _, c := range []struct {
		name        string
		files       map[string]string
		file        string // edited: old -> new
		old, new    string
		first, then string
	}{
		{"panic", map[string]string{"calc/calc.go": f, "calc/hidden.go": "package calc\n\nfunc hidden() int { panic(\"bad\") }\n", "calc/calc_test.go": testF},
			"calc/hidden.go", `panic("bad")`, "return 1", Killed, Survived},
		{"space", map[string]string{"calc/calc.go": f, "calc/hidden value.go": "package calc\n\nfunc hidden() int { return 2 }\n", "calc/calc_test.go": testF},
			"calc/hidden value.go", "return 2", "return 1", Killed, Survived},
		{"command", map[string]string{"calc/calc.go": f, "calc/hidden.go": "package calc\n\nfunc hidden() int { return 2 }\n",
			"cmd/probe/main.go":       "package main\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/m/calc\"\n)\n\nfunc main() { fmt.Print(calc.F(1)) }\n",
			"cmd/probe/probe_test.go": "package main\n\nimport (\n\t\"os/exec\"\n\t\"testing\"\n)\n\nfunc TestProbe(t *testing.T) {\n\tout, err := exec.Command(\"go\", \"run\", \".\").CombinedOutput()\n\tif err != nil || string(out) != \"1\" {\n\t\tt.Fatalf(\"%v: %s\", err, out)\n\t}\n}\n"},
			"calc/hidden.go", "return 2", "return 1", Killed, Survived},
		{"read", map[string]string{"calc/calc.go": f, "calc/mode.txt": "a",
			"calc/hidden.go":    "package calc\n\nimport \"os\"\n\nfunc hidden() int {\n\tif b, _ := os.ReadFile(\"mode.txt\"); string(b) == \"a\" {\n\t\treturn 2\n\t}\n\treturn 1\n}\n",
			"calc/calc_test.go": testF},
			"calc/mode.txt", "a", "b", Killed, Survived},
		{"gone", map[string]string{"calc/calc.go": f, "calc/hidden.go": "package calc\n\nfunc hidden() int { return 1 }\n",
			"calc/calc_test.go": testF + "\nfunc TestB(t *testing.T) {\n\thidden()\n\tF(1)\n}\n"},
			"calc/calc_test.go", "\nfunc TestB(t *testing.T) {\n\thidden()\n\tF(1)\n}\n", "", Survived, Killed},
		// The test log is written out as m.Run() returns, and holds nothing
		// of what the processes the tests start read.
		{"read, then panic", map[string]string{"calc/calc.go": f, "calc/mode.txt": "a",
			"calc/hidden.go":    "package calc\n\nimport \"os\"\n\nfunc hidden() int {\n\tif b, _ := os.ReadFile(\"mode.txt\"); string(b) == \"a\" {\n\t\tpanic(\"a\")\n\t}\n\treturn 1\n}\n",
			"calc/calc_test.go": testF},
			"calc/mode.txt", "a", "b", Killed, Survived},
		// Whatever the test prints: m.Run() did not return.
		{"read, print PASS, then panic", map[string]string{"calc/calc.go": f, "calc/mode.txt": "a",
			"calc/hidden.go":    "package calc\n\nimport (\n\t\"fmt\"\n\t\"os\"\n)\n\nfunc hidden() int {\n\tif b, _ := os.ReadFile(\"mode.txt\"); string(b) == \"a\" {\n\t\tfmt.Println(\"PASS\")\n\t\tpanic(\"a\")\n\t}\n\treturn 1\n}\n",
			"calc/calc_test.go": testF},
			"calc/mode.txt", "a", "b", Killed, Survived},
		// Read after m.Run() returned, past the test log, to decide the exit.
		{"read after m.Run()", map[string]string{"calc/calc.go": f, "calc/mode.txt": "a",
			"calc/hidden.go": "package calc\n\nfunc hidden() int { return 2 }\n",
			"calc/calc_test.go": "package calc\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestF(t *testing.T) { F(1) }\n\n" +
				"func TestMain(m *testing.M) {\n\tcode := m.Run()\n\tif b, _ := os.ReadFile(\"mode.txt\"); string(b) == \"a\" && F(1) != 1 {\n\t\tcode = 1\n\t}\n\tos.Exit(code)\n}\n"},
			"calc/mode.txt", "a", "b", Killed, Survived},
		{"read by a command", map[string]string{"calc/calc.go": f, "calc/mode.txt": "a",
			"calc/hidden.go":    "package calc\n\nimport (\n\t\"os/exec\"\n\t\"strconv\"\n)\n\nfunc hidden() int {\n\tout, _ := exec.Command(\"go\", \"run\", \"../cmd/probe\").Output()\n\tn, _ := strconv.Atoi(string(out))\n\treturn n\n}\n",
			"cmd/probe/main.go": "package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n)\n\nfunc main() {\n\tif b, _ := os.ReadFile(\"mode.txt\"); string(b) == \"a\" {\n\t\tfmt.Print(2)\n\t\treturn\n\t}\n\tfmt.Print(1)\n}\n",
			"calc/calc_test.go": testF},
			"calc/mode.txt", "a", "b", Killed, Survived},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := module(t, c.files)
			if m := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0"); m.Status != c.first {
				t.Fatalf("x != 0: %s/%s, want %s", m.Status, m.Reason, c.first)
			}
			edit(t, filepath.Join(dir, c.file), c.old, c.new)
			if c.name == "gone" {
				edit(t, filepath.Join(dir, "calc", "hidden.go"), "return 1", "return 2")
			}
			if m := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0"); m.Status != c.then {
				t.Errorf("x != 0 after the edit: %s/%s, want %s", m.Status, m.Reason, c.then)
			}
		})
	}
}

// TestSelectionThatFailsAlone: when the tests selected for a mutant fail
// without it (a test the selection left out prepared what they use, or one
// it kept leaves behind what another trips on), all the binary's tests
// decide, as go test with the mutant written in would; the verdict holds
// while they all are the same.
func TestSelectionThatFailsAlone(t *testing.T) {
	endToEnd(t)
	add := "package calc\n\nfunc Add(a, b int) int { return a + b }\n"
	dir := module(t, map[string]string{
		"calc/calc.go": add,
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\nvar ready, check bool\n\n" +
			"func TestPrepare(t *testing.T) { ready, check = true, false }\n\n" +
			"func TestUse(t *testing.T) {\n\tgot := Add(2, 3)\n\tif !ready || check && got != 5 {\n\t\tt.Fatal(got)\n\t}\n}\n",
		"flag/calc.go": strings.Replace(add, "package calc", "package flag", 1),
		"flag/calc_test.go": "package flag\n\nimport \"testing\"\n\nvar set bool\n\n" +
			"func TestA(t *testing.T) { Add(1, 1); set = true }\n\n" +
			"func TestBetween(t *testing.T) { set = false }\n\n" +
			"func TestUse(t *testing.T) {\n\tAdd(2, 3)\n\tif set {\n\t\tt.Fatal(\"set\")\n\t}\n}\n",
	})
	verdict := func(res *Result, file string) string {
		for _, m := range res.Mutants {
			if m.File == file && m.Replacement == "a - b" {
				return m.Status
			}
		}
		t.Fatalf("no a - b in %s", file)
		return ""
	}
	res := run(t, dir, nil)
	for _, file := range []string{"calc/calc.go", "flag/calc.go"} {
		if got := verdict(res, file); got != Survived {
			t.Errorf("%s a - b: %s, want Survived", file, got)
		}
	}
	edit(t, filepath.Join(dir, "calc", "calc_test.go"), "ready, check = true, false", "ready, check = true, true")
	if got := verdict(run(t, dir, nil), "calc/calc.go"); got != Killed {
		t.Errorf("a - b once TestPrepare checks: %s, want Killed", got)
	}
}

// TestPatternsAndOnly: a run given a package the last only probed mutates
// it; a test that runs a command reaches what the command does, though its
// binary links no package with mutants, and --since runs it; --only runs a
// mutant with the tests that reached it through a command too, and with only
// this run's tests.
func TestPatternsAndOnly(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"lib/lib.go":        "package lib\n\nfunc Value() int { return 42 }\n",
		"app/app.go":        "package app\n\nimport \"example.com/m/lib\"\n\nfunc Run() { _ = lib.Value() }\n",
		"app/app_test.go":   "package app\n\nimport \"testing\"\n\nfunc TestRun(t *testing.T) { Run() }\n",
		"cmd/probe/main.go": "package main\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/m/lib\"\n)\n\nfunc main() { fmt.Print(lib.Value()) }\n",
		"integration/integration_test.go": "package integration\n\nimport (\n\t\"os/exec\"\n\t\"testing\"\n)\n\n" +
			"func TestCommand(t *testing.T) {\n\tout, err := exec.Command(\"go\", \"run\", \"../cmd/probe\").CombinedOutput()\n\tif err != nil || string(out) != \"42\" {\n\t\tt.Fatalf(\"%v: %s\", err, out)\n\t}\n}\n",
	})
	run(t, dir, func(c *Config) { c.Patterns = []string{"./app"} })
	run(t, dir, func(c *Config) { c.Patterns = []string{"./app"} })
	find(t, run(t, dir, func(c *Config) { c.Patterns = []string{"./app", "./lib"} }), "Value", "NumberLiteral", "43")
	m := find(t, run(t, dir, nil), "Value", "NumberLiteral", "43")
	if m.Status != Killed {
		t.Fatalf("42 -> 43: %s/%s, want Killed", m.Status, m.Reason)
	}
	m = find(t, run(t, dir, func(c *Config) { c.Only = []string{m.Key} }), "Value", "NumberLiteral", "43")
	if m.Status != Killed {
		t.Errorf("--only 42 -> 43: %s/%s, want Killed by TestCommand", m.Status, m.Reason)
	}
	m = find(t, run(t, dir, func(c *Config) { c.Only, c.Patterns = []string{m.Key}, []string{"./lib"} }), "Value", "NumberLiteral", "43")
	if m.Status != NoCoverage {
		t.Errorf("--only 42 -> 43 in ./lib, which has no tests: %s/%s, want NoCoverage", m.Status, m.Reason)
	}
	edit(t, filepath.Join(dir, "lib", "lib.go"), "return 42", "return  42")
	m = find(t, run(t, dir, func(c *Config) { c.Since, c.NoCache = "HEAD", true }), "Value", "NumberLiteral", "43")
	if m.Status != Killed {
		t.Errorf("--since 42 -> 43: %s/%s, want Killed by TestCommand", m.Status, m.Reason)
	}
}

// TestCommandsWithoutSys: a command a test builds and starts that links
// only instrumented packages with no syscall among their dependencies (lib
// imports nothing) has no call of Sys from them. The module's command gets
// the call through the overlay, though it is not among the patterns, and
// records what it reaches. A command in testdata gets none, and says
// nothing: the tests that started a process run for the mutants of lib,
// and the one that runs the command kills what it alone reaches (it was
// NoCoverage, though go test fails: Codex review 23, the README's
// limitation). A verdict of a run whose test started a process is not
// reused, while one of a run that started none is.
func TestCommandsWithoutSys(t *testing.T) {
	endToEnd(t)
	prog := func(call string) string {
		return "package main\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/m/lib\"\n)\n\nfunc main() { fmt.Print(lib." + call + "()) }\n"
	}
	goRun := func(name, pkg, want string) string {
		return "func " + name + "(t *testing.T) {\n\tout, err := exec.Command(\"go\", \"run\", \"" + pkg + "\").CombinedOutput()\n\tif err != nil || string(out) != \"" + want + "\" {\n\t\tt.Fatalf(\"%v: %s\", err, out)\n\t}\n}\n\n"
	}
	dir := module(t, map[string]string{
		"lib/lib.go":                          "package lib\n\nfunc Value() int { return 42 }\n\nfunc Hidden() int { return 7 }\n\nfunc Both() int { return 5 }\n\nfunc Direct() int { return 3 }\n",
		"cmd/probe/main.go":                   prog("Value"),
		"integration/testdata/hidden/main.go": prog("Hidden"),
		"integration/testdata/both/main.go":   prog("Both"),
		"integration/integration_test.go": "package integration\n\nimport (\n\t\"os/exec\"\n\t\"testing\"\n\n\t\"example.com/m/lib\"\n)\n\n" +
			goRun("TestCommand", "../cmd/probe", "42") + goRun("TestHidden", "./testdata/hidden", "7") + goRun("TestBoth", "./testdata/both", "5") +
			"func TestBothDirect(t *testing.T) {\n\tTestBoth(t)\n\tif lib.Both() != 5 {\n\t\tt.Fatal(lib.Both())\n\t}\n}\n\n" +
			"func TestDirect(t *testing.T) {\n\tif lib.Direct() != 3 {\n\t\tt.Fatal(lib.Direct())\n\t}\n}\n",
	})
	patterns := func(c *Config) { c.Patterns = []string{"./lib", "./integration"} }
	res := run(t, dir, patterns)
	if m := find(t, res, "Value", "NumberLiteral", "43"); m.Status != Killed || fmt.Sprint(m.KilledBy) != "[example.com/m/integration#TestCommand]" {
		t.Errorf("42 -> 43, which the module's command reaches: %s/%s, killed by %v", m.Status, m.Reason, m.KilledBy)
	}
	if m := find(t, res, "Hidden", "NumberLiteral", "8"); m.Status != Killed || fmt.Sprint(m.KilledBy) != "[example.com/m/integration#TestHidden]" {
		t.Errorf("7 -> 8, which only a command in testdata reaches: %s/%s, killed by %v", m.Status, m.Reason, m.KilledBy)
	}
	for _, c := range []struct{ fn, repl string }{{"Both", "6"}, {"Direct", "4"}} {
		if m := find(t, res, c.fn, "NumberLiteral", c.repl); m.Status != Killed {
			t.Errorf("%s -> %s: %s/%s, want Killed", c.fn, c.repl, m.Status, m.Reason)
		}
	}
	res = run(t, dir, patterns)
	if m := find(t, res, "Both", "NumberLiteral", "6"); m.Reused {
		t.Error("5 -> 6: its test started a process that could not say it ran: reused")
	}
	if m := find(t, res, "Direct", "NumberLiteral", "4"); !m.Reused && runtime.GOOS != "windows" {
		t.Error("3 -> 4: its test started no process: not reused")
	}
	// Among the patterns, the command in testdata is instrumented: it
	// imports fmt, and has the call.
	res = run(t, dir, func(c *Config) { c.Patterns = []string{"./lib", "./integration", "./integration/testdata/hidden"} })
	if m := find(t, res, "Hidden", "NumberLiteral", "8"); m.Status != Killed {
		t.Errorf("7 -> 8 with the command in testdata among the patterns: %s/%s, want Killed", m.Status, m.Reason)
	}
}

// TestChildBuildsForAnotherSystem: a test that builds its package for
// another system, or with other tags, builds it under the overlay, with
// other files of the package: the instrumented files of that build have
// what they use, the files' variables, which are in a file every build has
// (declsName), and the call of Sys in one beside it. In the first file of
// the build here,
// they were missing from a build that leaves that file out, and the test
// failed before any mutant.
func TestChildBuildsForAnotherSystem(t *testing.T) {
	endToEnd(t)
	// Plan 9 among them: package syscall has other functions there, and
	// the build leaves out the file of the call of Sys (it compiled, as the
	// source does, until the call was added: Codex review 23).
	others := []string{"linux", "windows", "plan9"}
	if i := slices.Index(others, runtime.GOOS); i >= 0 {
		others[i] = "darwin"
	}
	files := map[string]string{
		// Before b.go in the build here, and in no other.
		"p/a_" + runtime.GOOS + ".go": "package p\n\nfunc Sep() string { return \"here\" }\n",
		"p/b.go":                      "package p\n\nimport \"os\"\n\nfunc Add(a, b int) int { return a + b }\n\nfunc Home() string { return os.Getenv(\"HOME\") + Sep() }\n",
		"p/p_test.go": "package p\n\nimport (\n\t\"os\"\n\t\"os/exec\"\n\t\"testing\"\n)\n\n" +
			"func TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal(Add(1, 2))\n\t}\n}\n\n" +
			"func TestBuilds(t *testing.T) {\n\tfor _, sys := range []string{\"" + strings.Join(others, "\", \"") + "\"} {\n" +
			"\t\tcmd := exec.Command(\"go\", \"build\", \".\")\n\t\tcmd.Env = append(os.Environ(), \"GOOS=\"+sys, \"GOARCH=amd64\", \"CGO_ENABLED=0\")\n" +
			"\t\tif out, err := cmd.CombinedOutput(); err != nil {\n\t\t\tt.Errorf(\"%s: %v\\n%s\", sys, err, out)\n\t\t}\n\t}\n}\n",
	}
	for _, sys := range others {
		files["p/a_"+sys+".go"] = "package p\n\nfunc Sep() string { return \"" + sys + "\" }\n"
	}
	// Other tags, and the program run: a.go, the first file here, is not in
	// the build with the tag (Codex review 23, 9).
	files["q/a.go"] = "//go:build !custom\n\npackage q\n\nfunc Kind() string { return \"plain\" }\n"
	files["q/m.go"] = "//go:build custom\n\npackage q\n\nfunc Kind() string { return \"custom\" }\n"
	files["q/z.go"] = "package q\n\nfunc Twice(n int) int { return n * 2 }\n"
	files["q/app/main.go"] = "package main\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/m/q\"\n)\n\nfunc main() { fmt.Print(q.Kind(), q.Twice(4)) }\n"
	files["q/q_test.go"] = "package q\n\nimport (\n\t\"os/exec\"\n\t\"testing\"\n)\n\n" +
		"func TestCustom(t *testing.T) {\n\tout, err := exec.Command(\"go\", \"run\", \"-tags\", \"custom\", \"./app\").CombinedOutput()\n" +
		"\tif err != nil || string(out) != \"custom8\" {\n\t\tt.Fatalf(\"%v: %s\", err, out)\n\t}\n}\n"
	dir := module(t, files)
	res := run(t, dir, func(c *Config) { c.Patterns = []string{"./p", "./q"} })
	if m := find(t, res, "Add", "ArithmeticOperator", "a - b"); m.Status != Killed {
		t.Errorf("a + b -> a - b: %s/%s, want Killed", m.Status, m.Reason)
	}
	if m := find(t, res, "Twice", "ArithmeticOperator", "n / 2"); m.Status != Killed || fmt.Sprint(m.KilledBy) != "[example.com/m/q#TestCustom]" {
		t.Errorf("n * 2 -> n / 2, which the program built with the tag reaches: %s/%s, killed by %v", m.Status, m.Reason, m.KilledBy)
	}
}

// TestChildTestsWithOtherTags: a test that runs go test on a package with
// other tags, or builds its tests for another system, builds them under
// the overlay with the test files of that build: one of them can have the
// TestMain, which the build here lacks. The TestMain gomutator adds for
// the build here is in no such build: with both, the child's build failed
// ("multiple definitions of TestMain"), and the test before any mutant. The
// go vet of such a go test cannot enter the directories of the overlay
// alone: the user turns it off, for go test and the runs alike
// (TestChildVet).
func TestChildTestsWithOtherTags(t *testing.T) {
	endToEnd(t)
	t.Setenv("GOFLAGS", "-vet=off")
	other := "linux"
	if runtime.GOOS == other {
		other = "darwin"
	}
	const fn = "func F(x int) bool { return x == 0 }\n"
	const mainFn = "import (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) { os.Exit(m.Run()) }\n"
	dir := module(t, map[string]string{
		"p/p.go":                       "package p\n\n" + fn,
		"p/p_test.go":                  "package p\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tif F(1) {\n\t\tt.Fatal(\"changed\")\n\t}\n}\n",
		"p/main_test.go":               "//go:build custom\n\npackage p\n\n" + mainFn,
		"p/main_" + other + "_test.go": "package p_test\n\n" + mainFn,
		"q/q.go":                       "package q\n\nfunc G(x int) bool { return x == 0 }\n",
		"q/q_test.go": "package q\n\nimport (\n\t\"os\"\n\t\"os/exec\"\n\t\"testing\"\n)\n\n" +
			"func TestChild(t *testing.T) {\n\tif G(1) {\n\t\tt.Fatal(\"changed\")\n\t}\n" +
			"\tif out, err := exec.Command(\"go\", \"test\", \"-count=1\", \"../p\").CombinedOutput(); err != nil {\n\t\tt.Fatalf(\"as it is: %v\\n%s\", err, out)\n\t}\n" +
			"\tif out, err := exec.Command(\"go\", \"test\", \"-count=1\", \"-tags\", \"custom\", \"../p\").CombinedOutput(); err != nil {\n\t\tt.Fatalf(\"with the tag: %v\\n%s\", err, out)\n\t}\n" +
			"\tcmd := exec.Command(\"go\", \"test\", \"-c\", \"-o\", os.DevNull, \"../p\")\n\tcmd.Env = append(os.Environ(), \"GOOS=" + other + "\", \"CGO_ENABLED=0\")\n" +
			"\tif out, err := cmd.CombinedOutput(); err != nil {\n\t\tt.Fatalf(\"for " + other + ": %v\\n%s\", err, out)\n\t}\n}\n",
	})
	res := run(t, dir, nil)
	for _, fn := range []string{"F", "G"} {
		if m := find(t, res, fn, "EqualityOperator", "x != 0"); m.Status != Killed {
			t.Errorf("%s, x == 0 -> x != 0: %s/%s, want Killed", fn, m.Status, m.Reason)
		}
	}
}

// TestChildVet: the go vet of a go test that a test starts decides as it
// does under go test. The runs add no -vet=off to the GOFLAGS of the tests:
// a package whose tests pass but whose vet fails would pass in the runs
// alone, and a test that looks at that would kill a mutant go test leaves
// alive (so it was while the flag came with the overlay). With the flag in
// the user's GOFLAGS, which go test has too, the child passes in both.
func TestChildVet(t *testing.T) {
	endToEnd(t)
	files := func() map[string]string {
		return map[string]string{
			"p/p.go": "package p\n\nfunc F(x int) bool { return x == 0 }\n",
			"p/p_test.go": "package p\n\nimport (\n\t\"os/exec\"\n\t\"testing\"\n)\n\n" +
				"func TestF(t *testing.T) {\n\tif !F(1) {\n\t\treturn\n\t}\n" +
				"\tif out, err := exec.Command(\"go\", \"test\", \"-count=1\", \"../testdata/app\").CombinedOutput(); err == nil {\n\t\tt.Fatalf(\"the child passed:\\n%s\", out)\n\t}\n}\n",
			"testdata/app/app.go":      "package app\n\nimport \"fmt\"\n\nfunc Show() { fmt.Printf(\"%d\\n\", \"text\") }\n",
			"testdata/app/app_test.go": "package app\n\nimport \"testing\"\n\nfunc TestShow(t *testing.T) { Show() }\n",
		}
	}
	res := run(t, module(t, files()), func(c *Config) { c.Patterns = []string{"./p"} })
	if m := find(t, res, "F", "EqualityOperator", "x != 0"); m.Status != Survived {
		t.Errorf("x == 0 -> x != 0, the child's vet fails: %s/%s, want Survived", m.Status, m.Reason)
	}
	t.Setenv("GOFLAGS", "-vet=off")
	res = run(t, module(t, files()), func(c *Config) { c.Patterns = []string{"./p"} })
	if m := find(t, res, "F", "EqualityOperator", "x != 0"); m.Status != Killed {
		t.Errorf("x == 0 -> x != 0 with GOFLAGS=-vet=off: %s/%s, want Killed", m.Status, m.Reason)
	}
}

// TestLogicalLeftOperandLeftOut: && and || with the right operand alone
// leave the left one out: its side effect, or its panic, which a test
// checks, kills the mutant, though the values agree.
func TestLogicalLeftOperandLeftOut(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"calc/calc.go": "package calc\n\nvar calls int\n\nfunc left(n int) bool {\n\tcalls++\n\treturn n > 0\n}\n\n" +
			"func Both(n int, b bool) bool { return left(n) && b }\n\nfunc Either(n int, b bool) bool { return !left(n) || b }\n\n" +
			"func Deref(p *int, b bool) bool { return *p > 0 && b }\n",
		"calc/calc_test.go": "package calc\n\nimport \"testing\"\n\n" +
			"func TestBoth(t *testing.T) {\n\tcalls = 0\n\tif !Both(1, true) || calls != 1 {\n\t\tt.Fatal(calls)\n\t}\n}\n\n" +
			"func TestEither(t *testing.T) {\n\tcalls = 0\n\tif !Either(1, true) || calls != 1 {\n\t\tt.Fatal(calls)\n\t}\n}\n\n" +
			"func TestDeref(t *testing.T) {\n\tdefer func() {\n\t\tif recover() == nil {\n\t\t\tt.Fatal(\"no panic\")\n\t\t}\n\t}()\n\tDeref(nil, false)\n}\n",
	})
	res := run(t, dir, nil)
	for _, fn := range []string{"Both", "Either", "Deref"} {
		if m := find(t, res, fn, "LogicalOperator", "b"); m.Status != Killed {
			t.Errorf("%s with b alone: %s/%s, want Killed", fn, m.Status, m.Reason)
		}
	}
}

// TestGenericsRun: the operators valid for every type of a type parameter's
// type set are mutated in generic code, which compiles and runs.
func TestGenericsRun(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"num/num.go": "package num\n\ntype Number interface{ ~int | ~float64 }\n\nfunc Add[T Number](a, b T) T { return a + b }\n\n" +
			"func Sum[T ~int](xs []T) T {\n\tvar s T\n\tfor _, x := range xs {\n\t\ts += x\n\t}\n\treturn s\n}\n",
		"num/num_test.go": "package num\n\nimport \"testing\"\n\nfunc TestNum(t *testing.T) {\n\tif Add(2, 3) != 5 || Add(0.5, 1.0) != 1.5 || Sum([]int{1, 2}) != 3 {\n\t\tt.Fatal(Add(2, 3), Sum([]int{1, 2}))\n\t}\n}\n",
	})
	res := run(t, dir, nil)
	for _, c := range [][3]string{{"Add", "ArithmeticOperator", "a - b"}, {"Sum", "AssignmentOperator", "s -= x"}, {"Add", "FnValue", "return 1"}} {
		if m := find(t, res, c[0], c[1], c[2]); m.Status != Killed {
			t.Errorf("%s %s: %s/%s, want Killed", c[0], c[2], m.Status, m.Reason)
		}
	}
}

// TestHandAppliedMutants: a verdict is what go test says of the source with
// the mutation written in by hand: killed when the module's tests fail,
// survived (not infected too) or not reached when they pass. One mutant of
// each mutator whose replacement is code, and of each verdict, run on copies
// of the fixture.
func TestHandAppliedMutants(t *testing.T) {
	endToEnd(t)
	res := run(t, shop(t), nil)
	textual := map[string]bool{"ArithmeticOperator": true, "EqualityOperator": true, "LogicalOperator": true, "BitwiseOperator": true,
		"UnaryOperator": true, "BooleanLiteral": true, "NumberLiteral": true, "StringLiteral": true, "NamedConstant": true,
		"MethodExpression": true, "ConditionalExpression": true, "CompositeLiteral": true, "AssignmentOperator": true, "UpdateOperator": true}
	picked := map[string][]*MutantResult{} // a few of each, for one that compiles by hand
	for _, m := range res.Mutants {
		k := m.Mutator + " " + m.Status + " " + m.Reason
		if textual[m.Mutator] && len(picked[k]) < 3 && (m.Status == Killed || m.Status == Survived || m.Status == NoCoverage) {
			picked[k] = append(picked[k], m)
		}
	}
	if len(picked) < 15 {
		t.Fatalf("only %d kinds of mutants to apply by hand", len(picked))
	}
	for k, ms := range picked {
		t.Run(k, func(t *testing.T) {
			t.Parallel()
			for _, m := range ms {
				if handApplied(t, m) {
					return
				}
			}
			t.Skipf("none of %d compiles by hand (an import or a variable left unused)", len(ms))
		})
	}
}

// handApplied writes mutant m into a copy of the shop fixture and runs its
// tests, which must fail exactly when m is killed. False when the mutated
// source does not compile.
func handApplied(t *testing.T, m *MutantResult) bool {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../testdata/shop")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, filepath.FromSlash(m.File))
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	at := func(line, col int) int {
		off := 0
		for range line - 1 {
			off += bytes.IndexByte(src[off:], '\n') + 1
		}
		return off + col - 1
	}
	a, b := at(m.Line, m.Col), at(m.EndLine, m.EndCol)
	mutated := append(append(append([]byte(nil), src[:a]...), m.Replacement...), src[b:]...)
	if err := os.WriteFile(path, mutated, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "test", "-vet=off", "-count=1", "./...")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if bytes.Contains(out, []byte("and not used")) {
		return false
	}
	if failed := err != nil; failed != (m.Status == Killed) {
		t.Errorf("%s %s %q -> %q: %s/%s, but go test failed %v:\n%s", m.File, m.Func, m.Original, m.Replacement, m.Status, m.Reason, failed, out)
	}
	return true
}
