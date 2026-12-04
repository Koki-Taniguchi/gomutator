package engine

import (
	"fmt"
	"slices"
	"time"

	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
	"github.com/Koki-Taniguchi/gomutator/internal/rtsrc"
)

// Deciding a mutant from runs of its tests, apart from how a run is made:
// runMutant passes runs of the test binary, the tests pass scripted ones.

// runs runs a mutant's tests, with the mutant active or without it, within
// a time limit.
type runs func(mutant bool, timeout time.Duration) *procResult

// runVerdict is what the runs of a mutant's tests decided.
type runVerdict struct {
	status, killer string
	failed         []string      // the tests the failing run reported, the killer last
	reason         string        // of a timeout
	stop           error         // the whole run stops: a binary that did not run, a broken environment
	passed         *procResult   // the passing run, whose time scales the time limits (observe)
	unconfirmed    bool          // a failure that did not happen again
	flaky          []string      // the tests that failed the first time, if unconfirmed
	timeout        time.Duration // the time limit the runs ended with
}

// decideRuns runs the tests with the mutant and decides it. A run that times
// out is tried once more with three times the time limit; one that reaches
// the hit limit is a timeout; one that passes, a survivor; one that fails,
// what confirmKill makes of it. A binary that does not run stops the whole
// run (canceled tells an interruption apart, which decides nothing).
func decideRuns(run runs, timeout time.Duration, canceled func() bool, bin, pkg string) runVerdict {
	for attempt := 1; ; attempt++ {
		r := run(true, timeout)
		switch {
		case r.err != nil && canceled():
			return runVerdict{status: Pending, timeout: timeout}
		case r.err != nil:
			// The binary did not start or could not be waited for: that says
			// nothing about the mutant, and the run stops with the error.
			return runVerdict{status: Pending, stop: fmt.Errorf("running %s: %w", bin, r.err), timeout: timeout}
		case r.timedOut && attempt == 2:
			return runVerdict{status: Timeout, reason: ReasonTimeLimit, timeout: timeout}
		case r.timedOut:
			timeout *= 3
		case r.exit == rtsrc.HitLimitExit:
			return runVerdict{status: Timeout, reason: ReasonHitLimit, timeout: timeout}
		case r.exit == 0:
			return runVerdict{status: Survived, passed: r, timeout: timeout}
		default:
			v := confirmKill(run, r, timeout, canceled, bin, pkg)
			v.timeout = timeout
			return v
		}
	}
}

// confirmKill decides a run r of a mutant that failed. A failure can come
// from outside the mutant: a flaky test, a port or a database connection
// another worker holds, a TestMain that could not set up. So the run is
// repeated, and only a failure that happens again kills the mutant. When no
// test failed either time, the binary failed on its own; the tests then run
// without the mutant, and if they fail too, the environment broke: the run
// stops instead of killing every mutant.
func confirmKill(run runs, r *procResult, timeout time.Duration, canceled func() bool, bin, pkg string) runVerdict {
	again := run(true, timeout)
	switch {
	case again.err != nil && canceled():
		return runVerdict{status: Pending}
	case again.err != nil:
		return runVerdict{status: Pending, stop: fmt.Errorf("running %s: %w", bin, again.err)}
	case !again.timedOut && again.exit == 0:
		return runVerdict{status: Survived, unconfirmed: true, flaky: r.failed}
	case again.exit == rtsrc.HitLimitExit:
		return runVerdict{status: Timeout, reason: ReasonHitLimit}
	}
	failed := again
	if len(failed.failed) == 0 {
		failed = r
	}
	if len(failed.failed) == 0 {
		base := run(false, timeout)
		if canceled() {
			return runVerdict{status: Pending}
		}
		if base.err != nil || base.timedOut || base.exit != 0 {
			return runVerdict{status: Pending, stop: fmt.Errorf("%s: %w now, outside any test (exit %d)\n%s", pkg, ErrBaseline, base.exit, base.tail())}
		}
		return runVerdict{status: Killed}
	}
	// The last test that failed: a test's own result comes after what it
	// printed, which can hold the results of a test binary it ran.
	return runVerdict{status: Killed, killer: failed.failed[len(failed.failed)-1], failed: failed.failed}
}

// mutantFacts is what execute knows of a mutant before running it.
type mutantFacts struct {
	inScope  bool // in the git diff or --only, if given
	only     bool // given to --only: run even if accepted or reusable
	accepted bool // in the accepted file
	old      *MutantState
	// reached and infected are the tests that reach and infect it now;
	// linking, for --only, all the tests of the binaries that link it;
	// partial, the tests of the binaries that link it whose records stop
	// at m.Run() (Partial: what the code after it reached is not known).
	reached, infected, linking, partial []string
	scopeHash                           string
	hits                                int64
	// reusable reports whether old holds for the tests cands (reusable).
	reusable func(old *MutantState, cands []string) bool
}

// action is what execute does with a mutant besides recording its state.
type action int

const (
	recorded action = iota // its state, if any, is all there is
	decided                // decided from the coverage, without running
	reused                 // the earlier verdict holds
	toRun                  // runs as the job returned
)

// classify decides what to do with mutant m: a compile error, an accepted
// mutant (kept as it was), one out of scope (its earlier verdict kept unless
// it was decided from a coverage that may have changed since), one that no
// test reaches, a weak one that none infects (both decided from the
// coverage), one whose earlier verdict holds, or else a job that runs it,
// with its earlier killer first. A mutant given to --only runs with all the
// tests of the binaries that link it, which audits what the coverage
// decides too. tests gives the tests' dry-run durations, the job's cost.
func classify(m instrument.Mutant, f mutantFacts, tests map[string]*TestState) (*MutantState, action, *job) {
	ranVerdict := f.old != nil && f.old.Status != NoCoverage && f.old.Reason != ReasonNotInfected
	cands := f.reached
	if m.Weak {
		cands = f.infected
	}
	if f.only {
		cands = f.linking
	}
	// The coverage of a partial binary decides nothing: its tests run.
	if len(f.partial) > 0 {
		cands = slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(cands), f.partial...))))
	}
	decides := !f.only && len(f.partial) == 0
	switch {
	case m.CompileError:
		return &MutantState{Status: CompileError, ScopeHash: f.scopeHash}, recorded, nil
	case f.accepted && !f.only:
		// Accepted as equivalent: not run, like a mutant out of scope.
		if ranVerdict {
			return f.old, recorded, nil
		}
		return nil, recorded, nil
	case !f.inScope:
		// Kept as it was, but a verdict decided from coverage only holds for
		// the coverage it was decided on, which may have changed since (or
		// not have been collected: --since leaves out the binaries that
		// cannot reach a mutant in scope).
		if ranVerdict {
			return f.old, recorded, nil
		}
		return nil, recorded, nil
	case len(f.reached) == 0 && len(cands) == 0, decides && len(f.reached) == 0:
		return &MutantState{Status: NoCoverage, ScopeHash: f.scopeHash}, decided, nil
	case decides && m.Weak && len(f.infected) == 0:
		return &MutantState{Status: Survived, Reason: ReasonNotInfected, ScopeHash: f.scopeHash, Hits: f.hits}, decided, nil
	case !f.only && f.reusable(f.old, cands):
		c := *f.old
		c.Hits = f.hits
		return &c, reused, nil
	}
	j := &job{m: m, cands: cands, scopeHash: f.scopeHash, unobserved: len(f.reached) == 0 && len(f.partial) > 0}
	if f.old != nil && f.old.Status == Killed && slices.Contains(cands, f.old.Killer) {
		j.killer = f.old.Killer
	}
	for _, id := range cands {
		if t := tests[id]; t != nil {
			j.cost += t.Duration
		}
	}
	return nil, toRun, j
}
