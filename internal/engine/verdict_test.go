package engine

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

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
		want     string // status killer own unconfirmed passed timeout
		calls    string
		stop     string // part of the error that stops the run
	}{
		{"passes", []*procResult{pass}, false, "Survived  false false true 1s", "mutant 1s", ""},
		{"times out, then passes", []*procResult{timedOut, pass}, false, "Survived  false false true 3s", "mutant 1s, mutant 3s", ""},
		{"times out twice", []*procResult{timedOut, timedOut}, false, "Timeout  false false false 3s", "mutant 1s, mutant 3s", ""},
		{"hit limit", []*procResult{hitLimit}, false, "Timeout  false false false 1s", "mutant 1s", ""},
		{"fails twice", []*procResult{failA, failA}, false, "Killed TestA true false false 1s", "mutant 1s, mutant 1s", ""},
		{"fails in a subtest", []*procResult{failSub, failSub}, false, "Killed TestA false false false 1s", "mutant 1s, mutant 1s", ""},
		{"fails, then times out", []*procResult{failA, timedOut}, false, "Killed TestA true false false 1s", "mutant 1s, mutant 1s", ""},
		{"fails once", []*procResult{failA, pass}, false, "Survived  false true false 1s", "mutant 1s, mutant 1s", ""},
		{"times out, then fails twice", []*procResult{timedOut, failA, failA}, false, "Killed TestA true false false 3s", "mutant 1s, mutant 3s, mutant 3s", ""},
		{"the second run tells the test", []*procResult{failNone, failA}, false, "Killed TestA true false false 1s", "mutant 1s, mutant 1s", ""},
		{"fails outside the tests", []*procResult{failNone, failNone, pass}, false, "Killed  false false false 1s", "mutant 1s, mutant 1s, without 1s", ""},
		{"fails outside the tests, also without the mutant", []*procResult{failNone, failNone, failNone}, false, "Pending  false false false 1s", "mutant 1s, mutant 1s, without 1s", "tests fail without mutants now"},
		{"the environment times out", []*procResult{failNone, failNone, timedOut}, false, "Pending  false false false 1s", "mutant 1s, mutant 1s, without 1s", "outside any test"},
		{"does not start", []*procResult{noStart}, false, "Pending  false false false 1s", "mutant 1s", "running p.test: exec format error"},
		{"does not start the second time", []*procResult{failA, noStart}, false, "Pending  false false false 1s", "mutant 1s, mutant 1s", "running p.test"},
		{"interrupted", []*procResult{noStart}, true, "Pending  false false false 1s", "mutant 1s", ""},
		{"interrupted the second time", []*procResult{failA, noStart}, true, "Pending  false false false 1s", "mutant 1s, mutant 1s", ""},
		{"interrupted without the mutant", []*procResult{failNone, failNone, failNone}, true, "Pending  false false false 1s", "mutant 1s, mutant 1s, without 1s", ""},
	} {
		s := &script{results: c.results}
		v := decideRuns(s.run, time.Second, func() bool { return c.canceled }, "p.test", "p")
		got := fmt.Sprintf("%s %s %v %v %v %s", v.status, v.killer, v.own, v.unconfirmed, v.passed != nil, v.timeout)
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
