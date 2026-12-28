package engine

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"testing"

	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
	"github.com/Koki-Taniguchi/leanstep"
)

// runSeen is Run of spec/_leanstep/Main.lean.
type runSeen struct {
	ScopeHash int   `json:"scopeHash"`
	Fps       []int `json:"fps"`
	Weak      bool  `json:"weak"`
	Reach     []int `json:"reach"`
	Infect    []int `json:"infect"`
	InScope   bool  `json:"inScope"`
}

type verdictSeen struct {
	Status string `json:"status"`
	Killer *int   `json:"killer"`
	Reused bool   `json:"reused"`
}

// TestCacheSteps replays runs of gomutator over one mutant, each with the
// verdict the run before it stored (spec/GomutatorSpec/Cache.lean: stepFixed).
func TestCacheSteps(t *testing.T) {
	leanstep.Random(t, leanstep.Start(t, "cache"), 1, 2000, someRuns, replayRuns)
}

func someRuns(r *rand.Rand) (out []runSeen) {
	weak := r.IntN(2) == 0
	for range 6 {
		s := runSeen{ScopeHash: r.IntN(2), Weak: weak, InScope: r.IntN(3) > 0, Reach: []int{}, Infect: []int{}}
		for i := range 3 {
			s.Fps = append(s.Fps, r.IntN(3))
			if r.IntN(2) == 0 {
				s.Reach = append(s.Reach, i)
				if r.IntN(2) == 0 {
					s.Infect = append(s.Infect, i)
				}
			}
		}
		out = append(out, s)
	}
	return out
}

func replayRuns(runs []runSeen) (out []*verdictSeen, err error) {
	var old *MutantState
	for _, r := range runs {
		e := &engine{next: newSnapshot()}
		for i, fp := range r.Fps {
			e.next.Tests[strconv.Itoa(i)] = &TestState{Fingerprint: strconv.Itoa(fp)}
		}
		hash := strconv.Itoa(r.ScopeHash)
		state, action, job := classify(instrument.Mutant{Weak: r.Weak}, mutantFacts{
			inScope: r.InScope, old: old, reached: ids(r.Reach), infected: ids(r.Infect), scopeHash: hash,
			reusable: func(old *MutantState, cands []string) bool { return e.reusable(old, hash, cands) },
		}, e.next.Tests)
		if action == toRun {
			state = ranState(r, job)
		}
		old = state
		seen, err := verdictOf(state)
		if err != nil {
			return nil, err
		}
		if seen != nil {
			seen.Reused = action == reused
		}
		out = append(out, seen)
	}
	return out, nil
}

// ranState is what running the job's tests stores.
func ranState(r runSeen, j *job) *MutantState {
	s := &MutantState{Status: Survived, ScopeHash: j.scopeHash, Covering: map[string]string{}}
	for _, id := range j.cands {
		i, _ := strconv.Atoi(id)
		s.Covering[id] = strconv.Itoa(r.Fps[i])
		if s.Status == Survived && (r.ScopeHash+r.Fps[i])%2 == 1 {
			s.Status, s.Killer = Killed, id
		}
	}
	return s
}

func ids(tests []int) (out []string) {
	for _, i := range tests {
		out = append(out, strconv.Itoa(i))
	}
	return slices.Clip(out)
}

func verdictOf(s *MutantState) (*verdictSeen, error) {
	switch {
	case s == nil:
		return nil, nil
	case s.Status == NoCoverage:
		return &verdictSeen{Status: "noCoverage"}, nil
	case s.Status == Survived && s.Reason == ReasonNotInfected:
		return &verdictSeen{Status: "notInfected"}, nil
	case s.Status == Survived:
		return &verdictSeen{Status: "survived"}, nil
	case s.Status == Killed:
		killer, err := strconv.Atoi(s.Killer)
		return &verdictSeen{Status: "killed", Killer: &killer}, err
	}
	return nil, fmt.Errorf("status %s is not in the model", s.Status)
}
