package engine

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	mrand "math/rand"
	"math/rand/v2"
	"os"
	"slices"
	"sort"
	"strconv"
	"testing"
	"testing/quick"

	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
)

// TestPlanRunsEachTestOnce: the plan runs every covering test exactly once
// (spec/GomutatorSpec/Verdict.lean: plan_perm), the previous killer first,
// and the slow tests that run alone shortest first.
func TestPlanRunsEachTestOnce(t *testing.T) {
	f := func(seed uint64) bool {
		r := rand.New(rand.NewPCG(seed, 0))
		e := &engine{next: newSnapshot(), scopeKillers: map[string]map[string]bool{}}
		var all, cands []string
		for i := range 1 + r.IntN(12) {
			pkg := fmt.Sprintf("p%d", r.IntN(3))
			name := fmt.Sprintf("Test%d", i)
			id := testID(pkg, name)
			e.next.Tests[id] = &TestState{Pkg: pkg, Name: name, Duration: float64(r.IntN(30)) / 10}
			all = append(all, id)
			if r.IntN(3) > 0 {
				cands = append(cands, id)
			}
		}
		j := &job{m: instrument.Mutant{Scope: "f.go#F"}, cands: cands}
		if len(cands) > 0 && r.IntN(2) == 0 {
			j.killer = cands[r.IntN(len(cands))] // execute only keeps a killer that covers
		}
		siblings := map[string]bool{}
		for _, id := range all {
			if r.IntN(4) == 0 {
				siblings[id] = true
			}
		}
		e.scopeKillers[j.m.Scope] = siblings

		runs := e.plan(j)
		seen := map[string]int{}
		var slow []float64
		for i, run := range runs {
			for _, n := range run.names {
				id := testID(run.pkg, n)
				if e.next.Tests[id] == nil {
					t.Logf("seed %d: run %d names %s, not a test of %s", seed, i, n, run.pkg)
					return false
				}
				seen[id]++
			}
			if len(run.names) == 1 {
				id := testID(run.pkg, run.names[0])
				if d := e.next.Tests[id].Duration; d >= slowTest && id != j.killer && !siblings[id] {
					slow = append(slow, d)
				}
			}
		}
		if len(seen) != len(cands) {
			t.Logf("seed %d: ran %d tests, want %d", seed, len(seen), len(cands))
			return false
		}
		for _, id := range cands {
			if seen[id] != 1 {
				t.Logf("seed %d: %s ran %d times", seed, id, seen[id])
				return false
			}
		}
		if j.killer != "" && (len(runs[0].names) != 1 || testID(runs[0].pkg, runs[0].names[0]) != j.killer) {
			t.Logf("seed %d: first run %v, want the killer %s", seed, runs[0], j.killer)
			return false
		}
		for i := 1; i < len(slow); i++ {
			if slow[i] < slow[i-1] {
				t.Logf("seed %d: slow tests out of order %v", seed, slow)
				return false
			}
		}
		return true
	}
	if err := quick.Check(f, quickConfig(t, quick.Config{MaxCount: 500})); err != nil {
		t.Error(err)
	}
}

// TestReuseIsSound: a verdict that reusable accepts is the verdict a run
// would give now, when a test's outcome depends only on the mutant's function
// and the test's fingerprint (spec/GomutatorSpec/Cache.lean: reuse_sound).
func TestReuseIsSound(t *testing.T) {
	ids := []string{"p#TestA", "p#TestB", "p#TestC", "p#TestD"}
	// Outcomes are a function of the hashes: the Adequate assumption.
	fails := func(scope, fp string) bool {
		h := sha256.Sum256([]byte(scope + "/" + fp))
		return h[0]&1 == 1
	}
	subset := func(r *rand.Rand) []string {
		var out []string
		for _, id := range ids {
			if r.IntN(3) > 0 {
				out = append(out, id)
			}
		}
		return out
	}
	f := func(seed uint64) bool {
		r := rand.New(rand.NewPCG(seed, 1))
		// The run that recorded the verdict, as runJob stores it.
		sh0 := fmt.Sprint(r.IntN(2))
		fp0 := map[string]string{}
		for _, id := range ids {
			fp0[id] = fmt.Sprint(r.IntN(3))
		}
		cands0 := subset(r)
		old := &MutantState{ScopeHash: sh0, Covering: map[string]string{}}
		for _, id := range cands0 {
			old.Covering[id] = fp0[id]
		}
		old.Status = Survived
		for _, i := range r.Perm(len(cands0)) {
			if id := cands0[i]; fails(sh0, fp0[id]) {
				old.Status, old.Killer = Killed, id
				break
			}
		}
		// Now: some hashes and the coverage may have changed.
		sh := sh0
		if r.IntN(4) == 0 {
			sh = fmt.Sprint(r.IntN(2))
		}
		e := &engine{next: newSnapshot()}
		fp := map[string]string{}
		for _, id := range ids {
			fp[id] = fp0[id]
			if r.IntN(4) == 0 {
				fp[id] = fmt.Sprint(r.IntN(3))
			}
			e.next.Tests[id] = &TestState{Fingerprint: fp[id]}
		}
		cands := cands0
		if r.IntN(3) == 0 {
			cands = subset(r)
		}
		if !e.reusable(old, sh, cands) {
			return true
		}
		killed := false
		for _, id := range cands {
			killed = killed || fails(sh, fp[id])
		}
		if (old.Status == Killed) != killed {
			t.Logf("seed %d: reused %s, a run now gives killed=%v", seed, old.Status, killed)
			return false
		}
		return true
	}
	if err := quick.Check(f, quickConfig(t, quick.Config{MaxCount: 2000})); err != nil {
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

// TestDoublingBatches: the batches take the tests cheapest first, each test
// once; a batch takes as many as fit within what the batches before it cost
// (their tests and their processes' startup) or a process's startup, and at
// least one.
func TestDoublingBatches(t *testing.T) {
	f := func(seed uint64) bool {
		r := rand.New(rand.NewPCG(seed, 0))
		tests := map[string]*TestState{}
		bins := map[string]*BinaryState{}
		var ids []string
		for i := range r.IntN(20) {
			pkg := fmt.Sprintf("p%d", r.IntN(3))
			id := testID(pkg, fmt.Sprintf("Test%d", i))
			tests[id] = &TestState{Pkg: pkg, Duration: float64(r.IntN(50)) / 10}
			ids = append(ids, id)
			if r.IntN(2) == 0 {
				bins[pkg] = &BinaryState{Startup: float64(r.IntN(30)) / 10}
			}
		}
		startup := func(id string) float64 {
			if b := bins[tests[id].Pkg]; b != nil {
				return max(b.Startup, processStart)
			}
			return processStart
		}
		var flat []string
		spent := 0.0
		batches := doubling(ids, tests, bins)
		for k, b := range batches {
			limit := max(spent, startup(b[0]))
			secs := 0.0
			started := map[string]bool{}
			for _, id := range b {
				secs += tests[id].Duration
				if !started[tests[id].Pkg] {
					started[tests[id].Pkg] = true
					spent += startup(id)
				}
			}
			if len(b) == 0 || len(b) > 1 && secs > limit {
				t.Logf("seed %d: batch %d %v takes %.1fs, limit %.1fs", seed, k, b, secs, limit)
				return false
			}
			if k+1 < len(batches) && secs+tests[batches[k+1][0]].Duration <= limit {
				t.Logf("seed %d: batch %d %v left out %s, which fits", seed, k, b, batches[k+1][0])
				return false
			}
			spent += secs
			flat = append(flat, b...)
		}
		want := slices.Clone(ids)
		sort.SliceStable(want, func(a, b int) bool { return tests[want[a]].Duration < tests[want[b]].Duration })
		if !slices.Equal(flat, want) {
			t.Logf("seed %d: batches %v, want the tests in order %v", seed, batches, want)
			return false
		}
		return true
	}
	if err := quick.Check(f, quickConfig(t, quick.Config{MaxCount: 500})); err != nil {
		t.Error(err)
	}
}
