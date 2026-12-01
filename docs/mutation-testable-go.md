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

The runs on itself since (6,600 to 6,900 mutants, 10 workers; the last
two, 9,107 and 9,152):

| run | time | worker time | survivors (time) |
|---|---|---|---|
| all tests | 4 h 20 min | | 2,910 |
| `--short`, the slowest end-to-end tests skipped | 73 min | 728 min | 1,940 (477 min) |
| decisions split out and unit-tested, cheap tests first | 39.5 min | 391 min | 1,171 (246 min) |
| the outside replaceable, end-to-end tests out of mutation testing | 13.2 min | 131 min | 1,188 (55 min) |
| more mutators (operands of `&&`/`\|\|`, compound assignments, composite and float literals, generics) | 20.0 min | 199 min | 1,347 (97 min) |
| a test for each gap, the checks that cannot fire removed (patterns 7, 8), the cache locked (pattern 13) | 17.2 min | | 775 |

The fourth step left as many survivors and took a fifth of the time: a
survivor no longer runs the end-to-end tests that could not kill it
(pattern 6). The fifth adds a third more mutants, most of them new kinds that
the tests had never been asked about. The last took the score from 78.0 %
to 90.5 % (strength 80.3 % to 91.4 %): about 1,200 gaps closed, two thirds by
tests, the rest by deleting branches that cannot run or code whose mutants
are the same program (pattern 8); it also found three bugs (a `--since`
diff misread, a race in telling the uninstrumented copies' failures from
the mutant's, and the cache overwritten by a run under a mutant).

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

A method that only reads and writes fields is a function of data too, even
on a large struct: build the struct with the fields it uses in the test.
`collectResults` (how each mutant is reported), `fingerprint` and
`staleCode` (what changed since the last run) are tested that way, with an
`engine` of a few fields and no module, no `go` command.

Where a method mixes the two, split along the I/O. `discover` ran `go env`
and `go list`, read go.mod, and decided from what they gave; it became the
I/O plus `parseGoMod`, `readPackages` (which packages to mutate, probe,
test), `envHash` and `cachedSnapshot`. Its survivors had cost 29 minutes of
the run; each is now a table test.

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
count shown only when not zero, a header with or without a scope).

For generated code, both:

- a golden file: one source with every construct, its output compared whole
  with a file in `testdata` (`go test -run TestGolden -update` rewrites it;
  the diff is reviewed like code). `TestGolden` pins the mutants and the
  instrumented code of `testdata/all.go` in a millisecond;
- a differential test that compiles the output and runs it against a
  reference: `TestSwitchingRuns` checks that mutant k active computes what
  the source with mutant k applied computes. It builds ten programs (18 s)
  and skips under `-short`.

In a `--short` run without the golden file, 67 of the renderer's mutants
survived, each running the 40 tests that reach it.

The same holds for hashes and keys: a test per input that must change the
value, a test per input that must not (`TestFingerprint`, `TestHashInputs`).
Where the value itself is a compatibility surface (the cache key: a new
value starts every cache over), also pin it to a fixed value.

### 5. Waits and thresholds as variables

A test that sleeps costs its sleep for every mutant that reaches it. Make
the waits and the time thresholds of the code variables (or parameters) and
lower them in the tests:

- the test of narrowing slow tests to subtests slept 2.6 s in its fixture
  against a 1-second threshold: with `slowTest` a variable set to 0.25 s in
  the test, and the sleeps divided by four, it went from 9.5 s to 2.9 s;
- the test of a pipe held open by another process waited the 2-second
  `WaitDelay`: with `waitDelay` a variable, 0.13 s.

### 6. Mutation-test with the unit tests; end-to-end tests guard the contract

Mutation testing asks whether the tests notice a small fault in the code;
the tests are the detectors. An end-to-end test is a poor one:

- it is expensive where it costs most: it reaches nearly everything, so
  every mutant runs it, and every survivor pays for it in full;
- it is coarse: it checks the end result, and most faults in the decisions
  on the way leave the end result of its scenario alone.

gomutator's engine survivors were almost all reached by its end-to-end
tests, and not killed by them.

What an end-to-end test protects is the contract with what is outside the
code: the output of the real `go` command, the compiler's errors, the
runtime inside a real test binary. That is for `go test` and CI. Skip the
end-to-end tests under `go test -short` and mutation-test with `--short`:
the unit tests decide. What only an end-to-end test reaches, the thin layer
that talks to the outside, shows as not reached, and stays thin.

For the unit tests to reach the rest, make the outside replaceable. The
engine takes the go command, the test binary runner, `git diff` and the
importer of the type checker as functions (`goRun`, `runBin`, `diff`,
`importer`); its unit tests pass a fake module (`fake_test.go`) that
answers `go list`, writes empty binaries for `go test -c`, and in place of
a test binary writes the dry run's records as the runtime would, or fails
the tests a table says a mutant fails. A whole run, cold or cached, with an
edit, `--only`, `--since`, a compile error, a timeout, an interruption, is
a unit test of a few milliseconds. The runtime, which runs inside test
binaries, is tested in the same process (`configure`, an `exit` variable).

Unit-test coverage went from 75 % to 95.6 %; 22 end-to-end tests that
checked decisions went, 13 that check the contract stay, skipped under
`-short`. The engine's tests take 1 s under `-short` and 14 s in full
(95 s before). The fake also found a bug: dry-run records with a negative
index made the engine panic.

A test skipped under `-short` leaves what only it checks unchecked in a
`--short` run. Give it a fast counterpart: the differential test of the
instrumentation builds programs and skips, so the instrumentation got a
golden file (pattern 4).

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

- scope keys were checked for a `#`, which every key has;
- the go line of go.mod was read only once, and a go.mod has one.

Delete such branches. What must stay (a defensive check, a performance
shortcut whose only effect is speed) goes into `gomutator.accepted.json`
with the reason, so it is not run again and the reason is reviewed when the
code changes; or, when the choice is worth pinning, make it a function and
test it. The generated `TestMain` goes into the external test package when
a package has only external tests, which only saves compiling the package
again for its test binary; `testMainPackage` decides it, and a two-row
test kills its mutants.

### 9. No state shared between tests

gomutator credits a test with what it ran, and runs only the tests that
reach a mutant, alone or with a few others. A fixture computed once for the
whole package (`sync.Once`) is credited to whichever test ran first; the
others reach nothing, and a mutant only they would kill survives. State a
test leaves behind for the next one makes its verdict depend on which tests
ran before it: when a selected test fails on its own for want of it,
gomutator falls back to all the binary's tests, which a surviving mutant
pays for. Set each test up on its own.

### 10. Deterministic tests

Mutation testing, and reusing its verdicts between runs, take a test to give
the same result every time. Seed random inputs (`quick.Config.Rand`, with an
environment variable to explore other seeds), and keep time and the
environment out of assertions. gomutator's property tests drew new inputs at
every run, and 19 mutants changed verdict between two runs of the same code.

A time bound in a test needs room for a loaded machine: a mutation run is
the busiest the machine gets. The test that a process left holding the
output does not hold the run up allowed 2 s against the 3 s the process
held it; at load 35 (a mutation run beside it) it took 2.7 s. It now holds
it 5 s and allows 4 s.

### 11. Zero values beside an error

`return "", err` inside `if err != nil`: a caller that checks the error
never looks at the string, so a mutant of it is equivalent. Return the zero
values beside an error (gomutator then leaves those literals alone) rather
than meaningful-looking ones that nothing reads, and return them where the
error is known not to be nil: after `err := f()` alone, `return "", err` may
return the `""` with a nil error, and its mutants count.

### 12. Explicit environments

Code that starts processes should give them the environment they need,
not inherit it. gomutator gave its `go` commands an explicit `Env` without
`PWD`; started from a subdirectory under a symbolic link (`/var` on macOS),
the `go` command saw a `PWD` that named another directory, resolved the
link, and reported paths outside the module root found before. It surfaced
as a test for the default working directory was written for a surviving
mutant.

### 13. Tests never write into the source tree

Test binaries run in their package's directory. A mutant can change a path
(a default directory `""` becomes `"gomutator"`), and the file lands in the
repository: a run of gomutator on itself left
`cmd/gomutator/gomutator/mutation.json`, which got committed. Pass explicit
temporary directories in the tests, and ignore what a mutant can still
write.

A mutant can also send the code under test to the module itself. In
gomutator's engine, a mutant that ignored the configured directory made an
engine test run gomutator on gomutator, with the default cache: the one the
mutation run was using. It rebuilt the test binaries under the run, with
other mutant numbers, and from then on most mutants ran with another one
active and survived: the self-run fell from 78 % to 57 % and took 53 min
instead of 20. A run now holds a lock on its cache, and the run a test
starts on it stops, so the test fails and kills the mutant. What a tool
keeps while it runs belongs behind a lock, or in a place of its own.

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
- Day to day, `--short` with the cache: the unit tests decide.
- `go test` and CI run the end-to-end tests too; mutation testing does not.
- Now and then, the accepted file reviewed.
- Keep working while a long run goes on in a copy (`git worktree add`): the
  test binaries are built at the start, but they read `testdata` as it is
  when they run. A golden file rewritten mid-run fails a test without any
  mutant, and gomutator stops (exit 4) rather than kill every mutant after.
