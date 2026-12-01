# Writing Go that mutation testing can afford

What makes a Go code base cheap to mutation-test, and its mutants easy to
kill: patterns, each with what it cost gomutator before and what it does
now. The numbers come from runs of gomutator on itself (7,300 mutants).

## The cost model

A mutant runs the tests that reach it, cheapest first, until one fails. So:

- a **killed** mutant costs its tests up to the first one that fails: cheap
  when a fast test fails first;
- a **surviving** mutant costs every test that reaches it: there is no
  shortcut to "nothing fails".

The run is the sum over the mutants. Two levers follow: make the test that
fails a fast one, and leave few survivors, each reached by few tests.

The first run of gomutator on itself took 4 h 20 min. Its engine tests were
almost all end to end (each runs `go list`, builds, runs a mutation run on a
fixture module): each reached almost every line of the engine, so every
mutant there ran all 54 of them, 57 CPU seconds, and a survivor paid all of
it. Survivors took 65 % of the time, with 14 s for the median one.

## Patterns

### 1. Decisions as functions of data, effects at the edges

Write what the code *decides* as functions of plain values, and keep what
it *does* (processes, files, the network, the clock) in a thin layer
around them ("functional core, imperative shell").

Before: `runMutant` started the test binary, read its exit code, retried on
a timeout, ran the tests again to confirm a failure, ran them without the
mutant when no test failed, and set fields of the engine, all in one method.
Only an end-to-end run could test it, and only some of its branches.

After: `decideRuns` takes the outcomes and returns a verdict; `runMutant`
starts processes and applies the verdict to the engine.

```go
// runs runs a mutant's tests, with the mutant active or without it, within
// a time limit.
type runs func(mutant bool, timeout time.Duration) *procResult

func decideRuns(run runs, timeout time.Duration, canceled func() bool, bin, pkg string) runVerdict
```

A decision that is a function of data has small, exact tests: every branch
gets a case, and a mutant of it fails a test that takes microseconds.

### 2. Inject the effect as a function, test with a script

When a decision needs effects in between (run again, then decide), pass the
effect in, a function type when it is one operation, and test with a script
that replays outcomes and records what was asked:

```go
type script struct {
	results []*procResult
	calls   []string // "mutant 1s", "without 1s", ...
}

func (s *script) run(mutant bool, timeout time.Duration) *procResult { ... }
```

`TestDecideRuns` checks 18 cases (time-outs, a failure that does not happen
again, a failure outside any test, a binary that does not start, an
interruption) and, for each, the exact runs taken. No process starts.
Checking the calls matters: a mutant that drops the confirmation run, or
triples the time limit twice, changes the calls before it changes a verdict.

### 3. One test row per table entry

Lookup tables (name lists, swap maps, keep lists, defaults) are data, and
every entry is a mutant: its key replaced by `""`, its value flipped. A test
that checks two entries leaves the others alive. Give each entry a row, or
check the table against what it describes:

- `Mutators` (the names `--exclude-mutator` accepts) is compared with the
  set of mutators a source using every construct produces: a misspelled or
  missing name fails it.
- Every pair of the method swaps (`strings.HasPrefix` and `HasSuffix`, ...)
  is checked both ways; every call kept from removal (`Close`, `Unlock`,
  `cancel()`, `os.Exit`, ...) is in the source of one test.

### 4. Compare whole outputs

Text a program prints (a summary, a JSON report, generated code) is made of
string literals, separators, conditions on what to show. `strings.Contains`
on a part leaves the rest unchecked. Compare the whole output with the
expected one, including the cases that add or drop a part (a warning, a
count shown only when not zero, a header with or without a scope). For
generated code, compile it and run it against a reference (the differential
property test of the instrumentation).

### 5. Waits and thresholds as variables

A test that sleeps costs its sleep for every mutant that reaches it. Make
the waits and the time thresholds of the code variables (or parameters) and
lower them in the tests:

- the test of narrowing slow tests to subtests slept 2.6 s in its fixture
  against a 1-second threshold: with `slowTest` a variable set to 0.25 s in
  the test, and the sleeps divided by four, it went from 9.5 s to 2.9 s;
- the test of a pipe held open by another process waited the 2-second
  `WaitDelay`: with `waitDelay` a variable, 0.13 s.

### 6. Few end-to-end tests, skippable

An end-to-end test reaches everything, so it runs for every mutant, and a
survivor runs all of them. Keep the ones that check the wiring, move what
they check about decisions into unit tests (patterns 1 and 2), and skip the
slow ones under `go test -short`. Mutation-test with `--short` routinely
(it passes `-test.short`), without it now and then.

gomutator's own tests that run gomutator several times and compare the cache
with a cold run skip under `-short`: 39.8 s for all tests became 12.7 s, and
the run on itself 4 h 20 min became 73 min.

### 7. Both sides of every boundary

`x > 0` has the mutants `x >= 0`, `x <= 0`, `true`, `false`. A test with
`x = 5` and `x = -1` kills the last three and not `x >= 0`, which gomutator
reports as "not infected": no test runs the condition with a value the
mutant changes. Test the boundary itself (`x = 0`), and for integers the
values one off (`n+1`, `n-1` are mutants of every literal and constant).

### 8. No code that cannot run

A branch that valid input never takes cannot be told apart from its mutants:
they are equivalent, and survive forever. Examples gomutator had:

- `typeExpr` returned early for an untyped nil, which the check right after
  also rejected;
- the call statements kept from removal listed `print` and `println`, which
  are logging and left out before that check.

Delete such branches. What must stay (a defensive check, a performance
shortcut whose only effect is speed) goes into `gomutator.accepted.json`
with the reason, so it is not run again and the reason is reviewed when the
code changes.

### 9. No state shared between tests

gomutator credits a test with what it ran, and runs only the tests that
reach a mutant, alone or with a few others. A fixture computed once for the
whole package (`sync.Once`) is credited to whichever test ran first; the
others reach nothing, and a mutant only they would kill survives. State a
test leaves behind for the next one makes its verdict depend on which tests
ran before it. Set each test up on its own.

### 10. Deterministic tests

Mutation testing, and reusing its verdicts between runs, take a test to give
the same result every time. Seed random inputs (`quick.Config.Rand`, with an
environment variable to explore other seeds), and keep time and the
environment out of assertions. gomutator's property tests drew new inputs at
every run, and 19 mutants changed verdict between two runs of the same code.

### 11. Zero values beside an error

`return "", err`: a caller that checks the error never looks at the string,
so a mutant of it is equivalent. Return the zero values beside an error
(gomutator then leaves those literals alone) rather than meaningful-looking
ones that nothing reads.

### 12. Explicit environments

Code that starts processes should give them the environment they need,
not inherit it. gomutator gave its `go` commands an explicit `Env` without
`PWD`; started from a subdirectory under a symbolic link (`/var` on macOS),
the `go` command saw a `PWD` that named another directory, resolved the
link, and reported paths outside the module root found before. It surfaced
as a test for the default working directory was written for a surviving
mutant.

## Reading the gaps

| gap | the tests... | do |
|---|---|---|
| not reached | never run the code | add a test that runs it, or delete it (pattern 8) |
| not infected | run it, never with a value the mutant changes | add the boundary input (pattern 7) |
| not detected | run it with such a value and still pass | check the output that changes (patterns 3, 4), or accept it as equivalent |

A survivor in code that only decides is a missing unit test. A survivor in
code that only does I/O is a sign the decision is still inside it
(pattern 1).

## A workflow

- In CI, `--since` the merge base: only the changed lines' mutants run.
- Day to day, `--short` with the cache: the fast tests decide.
- Now and then, a full run, and the accepted file reviewed.
