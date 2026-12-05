# Design notes

gomutator follows [mizchi/mutator](https://github.com/mizchi/mutator)'s
design (see its `docs/design.md`): instrument once, run each mutant only
against the tests that reach it, and reuse every verdict whose inputs did not
change. This note records how that maps onto Go.

## Where the time goes in Go, and what to avoid

Existing Go tools (go-mutesting, gremlins, ooze) write each mutant into the
source and run `go test`, which compiles and links a test binary per mutant.
Linking alone takes from a few hundred milliseconds to seconds for a binary
with a large dependency tree, so the build dominates.

## Mutation switching

- Function literals are the only expression-level switch Go has.
- At a site where what its operation does shows no line, an operand written
  inline cannot panic.
- The switches cost 2-30x in tight loops. 178 of the 330 uninstrumented
  copies of gomutator's own functions are left. Whether a function has no
  copy because of a call that may read the stack is in its scope's hash: an
  edit of another function (a callee that starts calling a value) that gives
  or takes its copy decides again what ran it. The other reasons are in the
  function's own tokens (a directive, in its file's bytes), and a copy is
  otherwise one no test can tell apart, so that whether it has mutants (and
  so a copy) needs no place there.
- A copy is still a frame of its own with a name of its own, which a function
  of another package called by its name can see (the function of a `slog`
  record's source, a caller a fixed number of frames up). A mutant whose runs
  had the copies when another worker's check turned them off meanwhile is
  decided again. What such a reader sees only on the mutant's path (the test
  fails, or passes, because of a copy only with the mutant) is not caught.
- One rebuild is enough to leave out the sites that do not compile.

## The runtime and the test hooks

For the order in which Go initializes the packages and their variables, the
linker takes, of the packages whose imports are done, the one whose path
sorts first, and the compiler, of the variables that wait for none, the one
declared first (`spec/GomutatorSpec/InitOrder.lean`).

- With the instrumented files' records in the first file of the build
  gomutator runs, as it was at first, a build that left that file out did
  not compile.
- A function literal in the call of the runtime's `Sys`, as the call had at
  first, used `len`, `bool` and `nil`, which are the package's own where one
  of its files declares them, a test file too.
- A test file that declares, for the package, a name of the universe changes
  what the name means in the package's files. What the instrumentation knows
  of the name (that `len` has no effect, that `panic` ends the function) is
  known of Go's, one declaration at a time.

`defer os.Exit(m.Run())` runs `m.Run()` at the defer and `os.Exit` at the
return; `defer m.Run()` runs it at the return. What a call of `m.Run()` that
a test file does not show read is not known to be in the test log: another
`*testing.M` (a copy) starts the log anew, and testing writes its header
only once.

Without `-vet=off` in `GOFLAGS`, the vet of a `go test` that a test starts
on the packages of the run fails: it looks at the instrumented code and
cannot enter the directories that the overlay alone has (the runtime's, the
host's). The test fails before any mutant, and the user sets
`GOFLAGS=-vet=off` for `go test` and the runs alike. A variable set by the
test binary as it starts, to tell the processes the tests start, would miss
a process one of its packages starts while they are initialized.

What a process the tests start reads is in no test log, whether it links
instrumented code or not (a script).

A mutant for which the tests that started a process run is decided by the
tests go test would fail with, at the price of runs that reach nothing.

A test that goes on only with the parallelism of the other runs would reach
nothing in the dry run, so for a binary whose test files, or a package it
links outside the standard library, import `flag` or name `os.Args`, the
tests run as many at a time as in the mutant runs, and a hit counts for all
that run.

A mutant in the initializer of a package-level variable is reached once,
before any test, but a test only observes it by reading the variable.

## Dry run

Strings are compared by content: a test that looks at where one is stored
(`unsafe.StringData`) can tell `strings.TrimPrefix("aaa", "a")` from
`TrimSuffix`, and is outside what "not infected" covers.
`spec/` proves in Lean that the dry run's rules make "not infected" and
"not reached" sound, that the probes of `&&`/`||` mark every variant whose
value differs, that the variants left out as the same program are, and that
the checks the code leaves out cannot fire (`spec/README.md`).

## Identity and reuse

The cache key of the whole snapshot has the go command's settings that
change what a binary is built into (as `go env` gives them, from its
configuration file too: `GOFLAGS`, `GOARCH` and its level, `GOEXPERIMENT`,
`GODEBUG`, cgo's compiler and flags, and `GOROOT`, which `runtime.GOROOT`
gives the tests), the build tags, `--cache-key`, `--test-cpu` and `--short`.

A mutant can take its tests into code the original never runs (a branch it
turns), which no fingerprint hashes.

Any change to the instrumentation, the runtime, the dry run's records, what
a mutant's run records, or the fingerprints starts every cache over
(`cacheRev`). A second revision once kept the verdicts of mutant runs across
changes to the instrumentation and the dry run; but which changes leave an
old verdict valid is hard to tell (a change to what a run reads or records
leaves the old verdict without what the new one would have seen), and it
kept some that the new version would not have made.

## Execution

A mutant's tests run in batches that double (gomagi's do too): a kill by a
cheap test comes after little work, a survivor starts a process per doubling
rather than per test, and tests that cost less than a process's startup (unit
tests, or any behind a `TestMain` that sets a database up) run together.

A run of a slow test with subtests, narrowed down to the subtests that reach
the mutant, decides nothing. A subtest can fail alone over what one left out
prepares (a `ready` an earlier subtest sets, which a check
needs, panicking without it), the test's own code over what one left out
does (a `reset` after the check), so its kill is not the whole test's,
whatever subtest failed in it, and checking that the selection passes
without the mutant does not tell; a narrowed run that does not kill the
mutant was never a verdict either (a subtest that never reaches it can see
what it did through what an earlier one left behind). Confirming each with
the whole test costs more than the whole test, which, under
`-test.failfast`, stops at its first failure anyway. The dry run still
credits hits to the running first-level subtests and to `Test/` (the
test's own code), and keeps them with slow tests (`Subs`, `Body`), which
nothing reads now.

A second run on the same cache includes a run that a test of the target
starts on the module itself under a mutant: on
gomutator itself, a mutant in `discover` that ignores the configured
directory sent an engine test's run to the real module and its default cache,
which rebuilt the binaries mid-run with other mutant numbers, and from then
on most mutants ran with another one active and survived (the self-run fell
from 78 % to 57 %). The run on the cache in use now fails, and so does its test.

A flaky test, a port or a database connection another worker holds, or a
TestMain that could not set up would count as a kill if a run that fails
were not run once more, and the verdict would be cached.

## Differences from mizchi/mutator

- One process per mutant run instead of warm in-process sessions: a Go test
  binary starts in milliseconds, so the cost is the tests themselves.

## Open issues

- A compile error drops every mutant of its site, and the drop is remembered
  by key until the package's code or the types it uses change.
- Tests that need two parallel tests to run at once can hang the dry run.
- A binary without tests is not run (`affectedTests` has nothing to run),
  so what only its `TestMain` checks reaches no mutant.
- `//line` directives are not followed: positions are the file's own lines,
  as Git counts them (`--since`), and a file with one has no uninstrumented
  copies of its functions. A compile error in such a file is reported at the
  directive's position, which `disableFailingSites` cannot map to a site: the
  build fails. Generated files have no mutants, so only hand-written files
  with directives meet it.
- Where code is, which a program can see (`runtime.Caller`, a panic's
  stack), is in no hash: the hashes take tokens, so a verdict that depends
  on a line number holds across a change of layout, but in a file with a
  directive, whose bytes are hashed. Nor is it kept everywhere: in a site
  whose operation shows its line (an integer division panics on the line
  of its operator, a call into another package is a frame), an operand on a
  later line is evaluated on an earlier one, as is the operation after an
  operand with a line break in it.
