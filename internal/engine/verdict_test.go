package engine

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
	"github.com/Koki-Taniguchi/gomutator/internal/rtsrc"
)

// script replays runs: each takes the next result, and is recorded as
// "mutant <limit>" or "without <limit>".
type script struct {
	results []*procResult
	calls   []string
}

func (s *script) run(mutant bool, timeout time.Duration) *procResult {
	how := "without"
	if mutant {
		how = "mutant"
	}
	s.calls = append(s.calls, fmt.Sprintf("%s %s", how, timeout))
	if len(s.results) == 0 {
		panic("one run more than scripted: " + strings.Join(s.calls, ", "))
	}
	r := s.results[0]
	s.results = s.results[1:]
	return r
}

var (
	pass     = &procResult{}
	failA    = &procResult{exit: 1, failed: []string{"TestA"}}
	failSub  = &procResult{exit: 1, failed: []string{"TestA"}, subFailed: []string{"TestA/x"}}
	failNone = &procResult{exit: 1}
	timedOut = &procResult{exit: -1, timedOut: true}
	hitLimit = &procResult{exit: rtsrc.HitLimitExit}
	noStart  = &procResult{exit: -1, err: errors.New("exec format error")}
)

// TestDecideRuns: what the runs of a mutant's tests decide, and which runs
// they take.
func TestDecideRuns(t *testing.T) {
	for _, c := range []struct {
		name     string
		results  []*procResult
		canceled bool
		want     string // status killer own unconfirmed flaky passed timeout, and a timeout's reason
		calls    string
		stop     string // part of the error that stops the run
	}{
		{"passes", []*procResult{pass}, false, "Survived  false false [] true 1s", "mutant 1s", ""},
		{"times out, then passes", []*procResult{timedOut, pass}, false, "Survived  false false [] true 3s", "mutant 1s, mutant 3s", ""},
		{"times out twice", []*procResult{timedOut, timedOut}, false, "Timeout  false false [] false 3s time limit", "mutant 1s, mutant 3s", ""},
		{"hit limit", []*procResult{hitLimit}, false, "Timeout  false false [] false 1s hit limit", "mutant 1s", ""},
		{"fails twice", []*procResult{failA, failA}, false, "Killed TestA true false [] false 1s", "mutant 1s, mutant 1s", ""},
		{"fails in a subtest", []*procResult{failSub, failSub}, false, "Killed TestA false false [] false 1s", "mutant 1s, mutant 1s", ""},
		{"fails, then times out", []*procResult{failA, timedOut}, false, "Killed TestA true false [] false 1s", "mutant 1s, mutant 1s", ""},
		{"fails once", []*procResult{failA, pass}, false, "Survived  false true [TestA] false 1s", "mutant 1s, mutant 1s", ""},
		{"times out, then fails twice", []*procResult{timedOut, failA, failA}, false, "Killed TestA true false [] false 3s", "mutant 1s, mutant 3s, mutant 3s", ""},
		{"the second run tells the test", []*procResult{failNone, failA}, false, "Killed TestA true false [] false 1s", "mutant 1s, mutant 1s", ""},
		{"fails outside the tests", []*procResult{failNone, failNone, pass}, false, "Killed  false false [] false 1s", "mutant 1s, mutant 1s, without 1s", ""},
		{"fails outside the tests, also without the mutant", []*procResult{failNone, failNone, failNone}, false, "Pending  false false [] false 1s", "mutant 1s, mutant 1s, without 1s", "tests fail without mutants now"},
		{"the environment times out", []*procResult{failNone, failNone, timedOut}, false, "Pending  false false [] false 1s", "mutant 1s, mutant 1s, without 1s", "outside any test"},
		{"does not start", []*procResult{noStart}, false, "Pending  false false [] false 1s", "mutant 1s", "running p.test: exec format error"},
		{"does not start the second time", []*procResult{failA, noStart}, false, "Pending  false false [] false 1s", "mutant 1s, mutant 1s", "running p.test"},
		{"interrupted", []*procResult{noStart}, true, "Pending  false false [] false 1s", "mutant 1s", ""},
		{"interrupted the second time", []*procResult{failA, noStart}, true, "Pending  false false [] false 1s", "mutant 1s, mutant 1s", ""},
		{"interrupted without the mutant", []*procResult{failNone, failNone, failNone}, true, "Pending  false false [] false 1s", "mutant 1s, mutant 1s, without 1s", ""},
	} {
		s := &script{results: c.results}
		v := decideRuns(s.run, time.Second, func() bool { return c.canceled }, "p.test", "p")
		got := fmt.Sprintf("%s %s %v %v %v %v %s", v.status, v.killer, v.own, v.unconfirmed, v.flaky, v.passed != nil, v.timeout)
		if v.reason != "" {
			got += " " + v.reason
		}
		if got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
		if calls := strings.Join(s.calls, ", "); calls != c.calls {
			t.Errorf("%s: runs %s, want %s", c.name, calls, c.calls)
		}
		if (v.stop != nil) != (c.stop != "") || v.stop != nil && !strings.Contains(v.stop.Error(), c.stop) {
			t.Errorf("%s: stops with %v, want %q", c.name, v.stop, c.stop)
		}
		if len(s.results) != 0 {
			t.Errorf("%s: %d runs scripted and not taken", c.name, len(s.results))
		}
	}
}

// TestClassify: what execute does with each mutant before running any.
func TestClassify(t *testing.T) {
	tests := map[string]*TestState{"p#TestA": {Duration: 0.5}, "p#TestB": {Duration: 2}}
	killed := &MutantState{Status: Killed, Killer: "p#TestB", ScopeHash: "old"}
	killedGone := &MutantState{Status: Killed, Killer: "p#TestGone"}
	survived := &MutantState{Status: Survived}
	noCov := &MutantState{Status: NoCoverage}
	notInf := &MutantState{Status: Survived, Reason: ReasonNotInfected}
	both := []string{"p#TestA", "p#TestB"}
	yes := func(*MutantState, []string) bool { return true }
	no := func(*MutantState, []string) bool { return false }
	onlyB := func(_ *MutantState, cands []string) bool { return len(cands) == 1 && cands[0] == "p#TestB" }
	for _, c := range []struct {
		name   string
		m      instrument.Mutant
		f      mutantFacts
		want   string // state, action
		killer string
		cands  string
		cost   float64
	}{
		{"compile error", instrument.Mutant{CompileError: true}, mutantFacts{inScope: true, reached: both}, "CompileError/ recorded", "", "", 0},
		{"accepted", instrument.Mutant{}, mutantFacts{inScope: true, accepted: true, old: survived, reached: both, reusable: no}, "Survived/ recorded", "", "", 0},
		{"accepted, was not reached", instrument.Mutant{}, mutantFacts{inScope: true, accepted: true, old: noCov, reusable: no}, "- recorded", "", "", 0},
		{"accepted, was not infected", instrument.Mutant{}, mutantFacts{inScope: true, accepted: true, old: notInf, reusable: no}, "- recorded", "", "", 0},
		{"accepted, given to --only", instrument.Mutant{}, mutantFacts{inScope: true, accepted: true, only: true, reached: both, linking: both, reusable: no}, "- run", "", "p#TestA,p#TestB", 2.5},
		{"not reached", instrument.Mutant{}, mutantFacts{inScope: true, old: killed, reusable: yes}, "NoCoverage/ decided", "", "", 0},
		{"not infected", instrument.Mutant{Weak: true}, mutantFacts{inScope: true, reached: both, hits: 7, reusable: yes}, "Survived/not infected hits 7 decided", "", "", 0},
		{"reused", instrument.Mutant{}, mutantFacts{inScope: true, old: killed, reached: both, hits: 3, reusable: yes}, "Killed/ hits 3 reused", "", "", 0},
		{"reused for the infecting tests", instrument.Mutant{Weak: true}, mutantFacts{inScope: true, old: survived, reached: both, infected: []string{"p#TestB"}, reusable: onlyB}, "Survived/ reused", "", "", 0},
		{"reusable, given to --only", instrument.Mutant{}, mutantFacts{inScope: true, only: true, old: killed, reached: both, linking: both, reusable: yes}, "- run", "p#TestB", "p#TestA,p#TestB", 2.5},
		// --only runs what the coverage decides, with every test of the binaries.
		{"not reached, given to --only", instrument.Mutant{}, mutantFacts{inScope: true, only: true, linking: both, reusable: no}, "- run", "", "p#TestA,p#TestB", 2.5},
		{"not infected, given to --only", instrument.Mutant{Weak: true}, mutantFacts{inScope: true, only: true, reached: []string{"p#TestA"}, linking: both, reusable: no}, "- run", "", "p#TestA,p#TestB", 2.5},
		{"given to --only, linked nowhere", instrument.Mutant{}, mutantFacts{inScope: true, only: true, reusable: no}, "NoCoverage/ decided", "", "", 0},
		{"out of scope", instrument.Mutant{}, mutantFacts{old: survived, reached: both, reusable: no}, "Survived/ recorded", "", "", 0},
		{"out of scope, was not reached", instrument.Mutant{}, mutantFacts{old: noCov, reached: both, reusable: no}, "- recorded", "", "", 0},
		{"out of scope, was not infected", instrument.Mutant{}, mutantFacts{old: notInf, reached: both, reusable: no}, "- recorded", "", "", 0},
		{"out of scope, no verdict", instrument.Mutant{}, mutantFacts{reached: both, reusable: no}, "- recorded", "", "", 0},
		{"out of scope, its tests' coverage not collected", instrument.Mutant{}, mutantFacts{old: survived, reusable: no}, "Survived/ recorded", "", "", 0},
		{"runs, its killer first", instrument.Mutant{}, mutantFacts{inScope: true, old: killed, reached: both, scopeHash: "new", reusable: no}, "- run", "p#TestB", "p#TestA,p#TestB", 2.5},
		{"runs, its killer gone", instrument.Mutant{}, mutantFacts{inScope: true, old: killedGone, reached: both, reusable: no}, "- run", "", "p#TestA,p#TestB", 2.5},
		{"runs, weak", instrument.Mutant{Weak: true}, mutantFacts{inScope: true, old: killed, reached: both, infected: []string{"p#TestA"}, reusable: no}, "- run", "", "p#TestA", 0.5},
		// A binary whose records stop at m.Run() (Partial): what its tests
		// reach and infect is not all known; they decide.
		{"not reached, a partial binary", instrument.Mutant{}, mutantFacts{inScope: true, partial: both, reusable: no}, "- run", "", "p#TestA,p#TestB", 2.5},
		{"not infected, a partial binary", instrument.Mutant{Weak: true}, mutantFacts{inScope: true, reached: []string{"p#TestA"}, partial: []string{"p#TestB"}, reusable: no}, "- run", "", "p#TestB", 2},
	} {
		st, act, j := classify(c.m, c.f, tests)
		got := "-"
		if st != nil {
			got = st.Status + "/" + st.Reason
			if st.Hits != 0 {
				got += fmt.Sprintf(" hits %d", st.Hits)
			}
		}
		got += " " + []string{"recorded", "decided", "reused", "run"}[act]
		if got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
		if (j != nil) != (act == toRun) {
			t.Fatalf("%s: job %v for action %d", c.name, j, act)
		}
		if j != nil && (j.killer != c.killer || strings.Join(j.cands, ",") != c.cands || j.cost != c.cost || j.scopeHash != c.f.scopeHash) {
			t.Errorf("%s: job killer %q cands %v cost %v scope %q", c.name, j.killer, j.cands, j.cost, j.scopeHash)
		}
		if act == reused && st == c.f.old {
			t.Errorf("%s: the earlier state itself, not a copy", c.name)
		}
	}
}
