package engine

import (
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
)

// TestDurationsAsGoTest: the time the dry run stores for a test is the one
// go test -v prints for it and for the subtests it waits for, run as the
// dry run runs them (-parallel=1), within a tolerance (Codex review 23). A
// test whose subtest runs in parallel waits for it once its function has
// returned, and testing runs another test first: that one's time was in the
// parent's too, the times added up to more than the run took, and the
// binary's startup, the rest, came out as nothing.
func TestDurationsAsGoTest(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"p/p.go": "package p\n\nfunc F(x int) bool { return x == 0 }\n",
		"p/p_test.go": `package p

import (
	"testing"
	"time"
)

// TestParent returns at once; its subtest runs after TestOther.
func TestParent(t *testing.T) {
	t.Parallel()
	t.Run("q", func(t *testing.T) {
		t.Parallel()
		time.Sleep(150 * time.Millisecond)
		if F(1) {
			t.Fatal("F(1) holds")
		}
	})
}

func TestOther(t *testing.T) {
	t.Parallel()
	time.Sleep(400 * time.Millisecond)
}

// TestSeq has a subtest and a cleanup in its own time.
func TestSeq(t *testing.T) {
	t.Cleanup(func() { time.Sleep(50 * time.Millisecond) })
	t.Run("s", func(t *testing.T) { time.Sleep(100 * time.Millisecond) })
}
`,
	})
	cmd := exec.Command("go", "test", "-count=1", "-v", "-parallel=1", "./p")
	cmd.Dir = dir
	cmd.Env = withPWD(os.Environ(), dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go test: %v\n%s", err, out)
	}
	printed := map[string]float64{}
	for _, m := range regexp.MustCompile(`--- PASS: (\S+) \(([0-9.]+)s\)`).FindAllStringSubmatch(string(out), -1) {
		printed[m[1]], _ = strconv.ParseFloat(m[2], 64)
	}
	if len(printed) != 5 || printed["TestParent"] > 0.05 || printed["TestParent/q"] < 0.15 {
		t.Fatalf("go test -v printed %v\n%s", printed, out)
	}

	cache := filepath.Join(t.TempDir(), "cache")
	if m := find(t, run(t, dir, func(c *Config) { c.CacheDir = cache }), "F", "EqualityOperator", "x != 0"); m.Status != Killed {
		t.Errorf("%s/%s, want Killed", m.Status, m.Reason)
	}
	snap := loadSnapshot(filepath.Join(cache, "snapshot.json"))
	// A test's time, with the subtests that run in parallel after its
	// function (go test prints the sequential ones' in the test's own).
	const tolerance = 0.1
	for name, parts := range map[string][]string{"TestParent": {"TestParent", "TestParent/q"}, "TestOther": {"TestOther"}, "TestSeq": {"TestSeq"}} {
		want := 0.0
		for _, p := range parts {
			want += printed[p]
		}
		ts := snap.Tests[testID("example.com/m/p", name)]
		if ts == nil || math.Abs(ts.Duration-want) > tolerance {
			t.Errorf("%s: stored %+v, go test printed %.2fs (%v)", name, ts, want, printed)
		}
	}
	if bin := snap.Binaries["example.com/m/p"]; bin == nil || bin.Startup <= 0 || bin.Startup > 5 {
		t.Errorf("startup of the binary: %+v, want what the run took besides its tests", bin)
	}
}

// TestDurationsParallelForms: the time a test waits in t.Parallel is not
// its own however the test file calls it (Codex review 24): through a
// method value, deferred, through the method expression. Such a test, which
// does nothing else, was stored with the time of the test that ran while it
// waited. The instrumented file builds with a Parallel that is not a
// test's beside them (a package's function, a field).
func TestDurationsParallelForms(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"p/p.go":     "package p\n\nfunc F(x int) bool { return x == 0 }\n",
		"par/par.go": "package par\n\nfunc Parallel() {}\n",
		"p/p_test.go": `package p

import (
	"testing"
	"time"

	"example.com/m/par"
)

type cfg struct{ Parallel bool }

func TestValue(t *testing.T) { pause := t.Parallel; pause() }

func TestArgument(t *testing.T) { call(t.Parallel) }

func TestDeferred(t *testing.T) { defer t.Parallel() }

func TestExpression(t *testing.T) { (*testing.T).Parallel(t) }

func TestExpressionValue(t *testing.T) { f := (*testing.T).Parallel; f(t) }

func TestOthers(t *testing.T) {
	par.Parallel()
	c := cfg{}
	c.Parallel = true
	func(t cfg) { t.Parallel = !t.Parallel }(c)
}

// TestOther runs while the tests above wait.
func TestOther(t *testing.T) {
	time.Sleep(400 * time.Millisecond)
	if F(1) {
		t.Fatal("F(1) holds")
	}
}

func call(f func()) { f() }
`,
	})
	cmd := exec.Command("go", "test", "-count=1", "-v", "-parallel=1", "./p")
	cmd.Dir = dir
	cmd.Env = withPWD(os.Environ(), dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go test: %v\n%s", err, out)
	}
	printed := map[string]float64{}
	for _, m := range regexp.MustCompile(`--- PASS: (\S+) \(([0-9.]+)s\)`).FindAllStringSubmatch(string(out), -1) {
		printed[m[1]], _ = strconv.ParseFloat(m[2], 64)
	}
	if len(printed) != 7 || printed["TestOther"] < 0.4 || printed["TestValue"] > 0.05 {
		t.Fatalf("go test -v printed %v\n%s", printed, out)
	}
	cache := filepath.Join(t.TempDir(), "cache")
	if m := find(t, run(t, dir, func(c *Config) { c.CacheDir = cache; c.Patterns = []string{"./p"} }), "F", "EqualityOperator", "x != 0"); m.Status != Killed {
		t.Errorf("%s/%s, want Killed", m.Status, m.Reason)
	}
	snap := loadSnapshot(filepath.Join(cache, "snapshot.json"))
	const tolerance = 0.1
	for name, want := range printed {
		ts := snap.Tests[testID("example.com/m/p", name)]
		if ts == nil || math.Abs(ts.Duration-want) > tolerance {
			t.Errorf("%s: stored %+v, go test printed %.2fs", name, ts, want)
		}
	}
}
