package engine

import (
	"path/filepath"
	"testing"
)

// TestVerboseAgreesWithPlainRun (Review 22 #4): a test that returns when
// testing.Verbose() holds detects the mutant in a plain go test, which runs
// without -v: the mutant is killed there (A). The engine's own runs must
// say the same, with no cache (B), with one (C), and reusing it (C again).
//
// The dry run ran with -test.v=test2json, for the tests' durations: the
// test reached nothing there, and the mutant had no coverage (or survived
// the tests that reached it otherwise).
func TestVerboseAgreesWithPlainRun(t *testing.T) {
	endToEnd(t)
	const audit = `package p

import "testing"

// TestAudit checks F only in a run that is not verbose.
func TestAudit(t *testing.T) {
	if testing.Verbose() {
		return
	}
	if F(1) {
		t.Fatal("F(1) holds")
	}
}
`
	// TestTouch reaches the mutant and never fails: with it, the mutant is
	// covered whatever TestAudit does.
	const touch = `
func TestTouch(t *testing.T) { F(0) }
`
	for _, tc := range []struct{ name, tests string }{
		{"audit_alone", audit},
		{"audit_and_touch", audit + touch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := module(t, map[string]string{
				"p/p.go":      "package p\n\nfunc F(x int) bool { return x == 0 }\n",
				"p/p_test.go": tc.tests,
			})
			cacheDir := filepath.Join(t.TempDir(), "cache")
			a := plainGoTestVerdict(t, dir, "", "p/p.go", "x == 0", "x != 0", nil, nil)
			b := find(t, run(t, dir, func(c *Config) { c.NoCache, c.CacheDir = true, t.TempDir() }), "F", "EqualityOperator", "x != 0")
			c := find(t, run(t, dir, func(c *Config) { c.CacheDir = cacheDir }), "F", "EqualityOperator", "x != 0")
			again := find(t, run(t, dir, func(c *Config) { c.CacheDir = cacheDir }), "F", "EqualityOperator", "x != 0")
			if a != Killed || b.Status != Killed || c.Status != Killed || again.Status != Killed {
				t.Errorf("A=%s B=%s/%s C=%s/%s C again=%s/%s (reused=%v), want all %s",
					a, b.Status, b.Reason, c.Status, c.Reason, again.Status, again.Reason, again.Reused, Killed)
			}
			if want := []string{"example.com/m/p#TestAudit"}; len(b.KilledBy) != 1 || b.KilledBy[0] != want[0] {
				t.Errorf("B killed by %v, want %v", b.KilledBy, want)
			}
		})
	}
}
