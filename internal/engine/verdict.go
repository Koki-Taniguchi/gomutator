package engine

import (
	"fmt"
	"time"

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
	own            bool          // a failure that no subtest reported
	stop           error         // the whole run stops: a binary that did not run, a broken environment
	passed         *procResult   // the passing run, whose time scales the time limits (observe)
	unconfirmed    bool          // a failure that did not happen again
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
			return runVerdict{status: Timeout, timeout: timeout}
		case r.timedOut:
			timeout *= 3
		case r.exit == rtsrc.HitLimitExit:
			return runVerdict{status: Timeout, timeout: timeout}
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
		return runVerdict{status: Survived, unconfirmed: true}
	}
	failed := r
	if len(failed.failed) == 0 {
		failed = again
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
	return runVerdict{status: Killed, killer: failed.failed[0], own: len(failed.subFailed) == 0}
}
