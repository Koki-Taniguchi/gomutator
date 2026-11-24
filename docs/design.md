# Design notes

gomutator follows [mizchi/mutator](https://github.com/mizchi/mutator)'s
design (see its `docs/design.md`): instrument once, run each mutant only
against the tests that reach it, and reuse every verdict whose inputs did not
change. This note records how that maps onto Go.

## Where the time goes in Go, and what to avoid

Existing Go tools (go-mutesting, gremlins, ooze) write each mutant into the
source and run `go test`, which compiles and links a test binary per mutant.
Linking alone takes from a few hundred milliseconds to seconds for a binary
with a large dependency tree, so the build dominates. gomutator builds one
binary per package per run and starts it once per mutant.

## Mutation switching

Each site is rewritten in place:

```go
return a + b
// becomes (one line)
return func() int { k := f.V(12, 1); if rt.Dry { var o int = (a) + (b); if ((a) - (b)) != o { f.I(12) }; return o }; switch k { case 1: return (a) - (b) }; return (a) + (b) }()
```

- `f.V(base, n)` returns which of the site's `n` mutants is active (0 for
  none). The active mutant is read once from `GOMUTATOR_ACTIVE` (file and
  local index); per file it is an integer comparison.
- Function literals are the only expression-level switch Go has. Their result
  type must be written out, so the instrumenter writes types from `go/types`
  with the file's import names, adds alias imports where needed, and skips a
  site when a type cannot be named there (an unexported type of another
  package, a shadowed name). Operands that are evaluated more than once are
  hoisted into variables declared with `:=` (no type needed), or with an
  explicit type for untyped constants and untyped shifts.
- `&&`/`||` operands are wrapped in closures to keep short-circuiting.
- Statement mutants use `if`/`switch` statements; function-value mutants are a
  `switch` inserted after the function's opening brace, together with the
  scope probe.
- Constant expressions are not mutated (they would stop being constant), nor
  the call of a `defer`/`go` statement (it would move the evaluation of its
  arguments).
- Nothing added contains a newline, and line breaks a site's text loses are
  written back inside the function literal, so every line keeps its number.
- A site that does not compile is found from the compiler's line and column,
  left out, and its mutants are reported as `CompileError`; the package is
  instrumented again and rebuilt.

The output is composed from source text (post-order, children first), not by
printing an AST, so formatting and comments outside the sites stay.

## The runtime and the test hooks

The runtime (`internal/rtsrc/rt.go`) is written into the target module as a
new package through the `-overlay` file; the overlay can add directories, and
`-vet=off` is needed since vet does not see them. Every instrumented file
imports it, so all packages of one test binary share one state.

Test files are instrumented too (syntactically): `Enter(t)` at the start of
every function taking a `*testing.T` or `*testing.F`, `Pause(t)` before and
`Enter(t)` after `t.Parallel()`, `EnterName` in examples, and `m.Run()` in
`TestMain` replaced by `Run(m)`, which writes the records after the tests.
A package without `TestMain` gets one through the overlay.

Attribution: the runtime keeps the set of running top-level tests (entered,
not paused, cleanup not run) and the tests that left goroutines behind
(goroutine count above the count when they started). A hit is credited to all
of them; a hit while none runs (initialization, `TestMain`) is credited to all
tests of the binary. The dry run uses `-test.parallel=1` so that the set is
usually one test.

A mutant in the initializer of a package-level variable is reached once,
before any test, but a test only observes it by reading the variable. For an
unexported variable the instrumenter lists the package's functions that refer
to it, following variables initialized from it (`var b = f(a)`); an exported
variable anywhere on that chain makes the list unknown. The covering tests are
then the tests that entered one of those functions, unless one of them ran
during initialization (it could have copied the value) or a test file names
one of the variables. Large lookup tables and compiled regular expressions no
longer run every test of the binary.

## Dry run

One run per binary records, per top-level test: mutants reached (`V` called),
mutants infected (the mutated value differs, for side-effect free mutations;
weak mutation), scopes (functions) entered, and per-mutant evaluation counts.
A mutant that some test reaches but none infects is *not infected* and is
decided without running. Mutations that skip evaluation (a constant
condition, swapping `&&`/`||`, dropping a call) only use weak mutation when the
skipped code has no calls or receives; otherwise they always run.

## Identity and reuse

- Mutant key: hash of file, enclosing function, AST path inside the function,
  mutator and replacement text. No line or column.
- Scope hash: hash of the function's tokens (comments, formatting and
  semicolons ignored).
- Test hash: the test function's tokens plus the package's test support code
  (helpers, `TestMain`, `testdata`, embedded test files).
- Test fingerprint: the test hash plus the hashes of every function the test
  ran or the binary's initialization ran, and the declaration hashes (types,
  constants, variables, embedded files) of the packages in its binary. A
  change in a function initialization runs collects every test of the binary
  again.

A verdict is reused when the function's hash is unchanged and the
fingerprints of the tests it depends on are unchanged: the killer for a kill,
all covering tests for a survivor or a timeout. Tests whose fingerprints
changed get their coverage collected again; the others keep theirs. Because
reuse is checked against the stored fingerprints, a `--since` run can leave
out-of-scope verdicts in the snapshot without them being trusted later.

A run whose inputs (every source, test, embedded and testdata file, go.mod,
go.sum, the Go version and the options) hash the same as the last run, and
whose in-scope verdicts all hold, reports from the snapshot without building
anything.

Instrumentation is cached per package, keyed by its files and the API (the
declarations without function bodies) of the module packages it depends on.

## Execution

Mutants run cheapest first on `-j` workers. Each run selects its tests with
`-test.run` (all tests of the binary when the mutant is reached outside tests)
and `-test.failfast`. Since `-test.run` keeps the declaration order, the tests
are split into processes by the chance of an early kill: the previous killer
alone, then the tests that killed other mutants of the same function (known
from the snapshot or found earlier in this run), then the tests under a second
together, then each slower test alone, shortest first. One 40-second test in
a package no longer runs for a mutant that a 0.1-second test kills.

A slow test with subtests is first narrowed down, for a quick kill. The dry run also credits
hits to the running first-level subtests (and to those that left goroutines
behind), and to `Test/` while the test runs its own code. A mutant that only
subtests reach runs with `-test.run '^Test$/^(a|b)$'`: the subtests that reach
it, or that infect it for a weak mutant. Subtests often use what an earlier one
did, so a selection is used only if it passes without the mutant (one run per
selection); otherwise the first subtest is added, which is usually the one
that prepares, and failing that the whole test runs. A mutant that the test's
own code reaches, or the package initialization, is never narrowed. When the
narrowed test fails but none of its subtests does, the failure came from the
test's own code, perhaps an assertion over all subtests, so the whole test
decides. A subtest that ran without the runtime seeing it (its function is
not in a test file) disables narrowing for its test. A narrowed run that does
not kill the mutant is not a verdict: a subtest that never reaches the mutant
can still see what it did through what an earlier subtest left behind (a
variable, a database row), so the whole test runs next and decides. A
selection over half the test's time is not tried, since a surviving mutant
would pay for it on top of the whole test.

Each package's test binary is moved to a directory of its own
(`bin/<hash of the import path>/`), so that another package with the same
binary name, built later in the run, cannot replace it.

The time limit is
twice the selected tests' dry-run time plus the binary's startup, times the
slowdown, plus 5 s, retried once with three times the limit. The dry run runs
one binary at a time and the mutants `-j` at a time, so tests that wait on a
database or a busy CPU take several times longer than in the dry run; the
slowdown is the 90th percentile of that factor over the passing runs of a
second or more so far (a mutant that slows its tests down does not move it).
A process killed on timeout can leave work going on outside it, such as a
database statement that runs on after its client is gone, and the worker's
next process trips over it (creating a database that is still being
created); so a failure right after a kill is run once more. The runtime also exits with code 97
once the active mutant ran 100 times more often than in the whole dry run
(at least a million times), which stops infinite loops at once. On timeout
the whole process group is killed.

`--serial` packages never run two mutants at once (tests that share a fixed
database name); `GOMUTATOR_WORKER` names the worker for tests that can use
per-worker resources instead.

## Differences from mizchi/mutator

- One process per mutant run instead of warm in-process sessions: a Go test
  binary starts in milliseconds, so the cost is the tests themselves.
- Static mutants (reached at initialization) run all tests of the binary, or
  the tests that read the variable they initialize, rather than re-importing
  modules.
- Killed verdicts are reused only while the killer's fingerprint holds (sound
  mode), not merely while the test's own code is unchanged.
- No type-checking pass for mutants: the instrumenter only generates
  well-typed variants, and the rare site that does not compile is left out.

## Open issues

- A compile error drops every mutant of its site, and the drop is remembered
  by key until the function changes.
- Tests that need two parallel tests to run at once can hang the dry run.
- `//line` directives are not followed; `Example` output comments are not part
  of the test hash.
