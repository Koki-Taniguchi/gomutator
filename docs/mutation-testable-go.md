# Writing Go that mutation testing can afford

What makes a Go code base cheap to mutation-test, and its mutants easy to
kill: patterns, with what each cost gomutator on itself. The numbers come
from runs of gomutator on itself.

## The cost model

The run is the sum over the mutants: a killed one costs its tests up to the
first that fails, a survivor all the tests it is run against. Two levers
follow: make the test that fails a fast one, and leave few survivors, each
run against few tests.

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
| more mutators | 20.0 min | 199 min | 1,347 (97 min) |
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

gomutator's `runMutant` started the test binary, read its exit code, retried
on a timeout, ran the tests again to confirm a failure, ran them without the
mutant when no test failed, and set fields of the engine, all in one method.
Only an end-to-end run could test it, and only some of its branches.

A decision that is a function of data has small, exact tests: every branch
gets a case, and a mutant of it fails a test that takes microseconds.

A method that only reads and writes fields is a function of data too, even
on a large struct: build the struct with the fields it uses in the test.

Where a method mixes the two, split along the I/O. The survivors of
gomutator's `discover` had cost 29 minutes of the run; each is now a table
test.

### 2. Inject the effect as a function, test with a script

When a decision needs effects in between (run again, then decide), pass the
effect in, a function type when it is one operation, and test with a script
that replays outcomes and records what was asked.

Checking the calls matters: a mutant that drops the confirmation run, or
triples the time limit twice, changes the calls before it changes a verdict.

### 3. One test row per table entry

Lookup tables (name lists, swap maps, keep lists, defaults) are data, and
every entry is a mutant. A test that checks two entries leaves the others
alive: give each entry a row, or check the table against what it describes.

### 4. Compare whole outputs

`strings.Contains` on a part of what a program prints leaves the rest
unchecked. Compare the whole output with the expected one, including the
cases that add or drop a part (a warning, a count shown only when not zero).
In a `--short` run without the golden file of the instrumentation, 67 of
the renderer's mutants survived.

### 5. Waits and thresholds as variables

A test that sleeps costs its sleep for every mutant that runs it. Make the
waits and the time thresholds of the code variables (or parameters) and
lower them in the tests.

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
the unit tests decide. For them to reach the rest, make the outside
replaceable.

Unit-test coverage went from 75 % to 95.6 %. The engine's tests take 1 s
under `-short` and 14 s in full (95 s before).

A test skipped under `-short` leaves what only it checks unchecked in a
`--short` run. Give it a fast counterpart: the differential test of the
instrumentation builds programs and skips, so the instrumentation got a
golden file (pattern 4).

### 7. Both sides of every boundary

Test the boundary itself (`x = 0` for `x > 0`), and for integers the values
one off (`n+1`, `n-1` are mutants of every literal and constant).

### 8. No code that cannot run

A branch that valid input never takes cannot be told apart from its mutants:
they are equivalent, and survive forever. Examples gomutator had:

- `typeExpr` returned early for an untyped nil, which the check right after
  also rejected;
- the call statements kept from removal listed `print` and `println`, which
  are logging and left out before that check;
- scope keys were checked for a `#`, which every key has;
- the go line of go.mod was read only once, and a go.mod has one.

Delete such branches. What must stay (a defensive check, a performance
shortcut whose only effect is speed): when the choice is worth pinning, make
it a function and test it.

### 9. No package-level state

A package-level variable, in a package or in its tests, is state one test
can leave behind for the next. gomutator then runs each mutant against all
the tests of that package's binary, and a survivor pays for all of them
(README, How it works, 5). Keep state in values each test builds.

### 10. Deterministic tests

Mutation testing, and reusing its verdicts between runs, take a test to give
the same result every time. Seed random inputs (`quick.Config.Rand`, with an
environment variable to explore other seeds), and keep time and the
environment out of assertions. gomutator's property tests drew new inputs at
every run, and 19 mutants changed verdict between two runs of the same code.

A time bound in a test needs room for a loaded machine: a mutation run is
the busiest the machine gets.

### 11. Zero values beside an error

`return "", err` inside `if err != nil`: a caller that checks the error
never looks at the string, so a mutant of it is equivalent. Return the zero
values beside an error rather than meaningful-looking ones that nothing
reads.

### 12. Explicit environments

Code that starts processes should give them the environment they need,
not inherit it.

### 13. Tests never write into the source tree

Test binaries run in their package's directory, and a mutant can change a
path: pass explicit temporary directories in the tests.

A mutant can also send the code under test to the module itself. In
gomutator's engine, a mutant that ignored the configured directory made an
engine test run gomutator on gomutator, with the default cache: the one the
mutation run was using. It rebuilt the test binaries under the run, with
other mutant numbers, and from then on most mutants ran with another one
active and survived: the self-run fell from 78 % to 57 % and took 53 min
instead of 20. What a tool keeps while it runs belongs behind a lock, or in
a place of its own.

## Reading the gaps

A survivor in code that only decides is a missing unit test. A survivor in
code that only does I/O is a sign the decision is still inside it
(pattern 1).
