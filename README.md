# gomutator

Fast mutation testing for Go that reruns only what a change touches, after
the design of [mizchi/mutator](https://github.com/mizchi/mutator) (Vitest).

- **Mutation switching** – the instrumented source holds all the mutants at
  once. Each test binary is built once per package with `go test -c -overlay`;
  running a mutant only starts that binary with an environment variable. Your
  files are never written.
- **Per-test coverage** – a dry run notes the tests that reach each mutant,
  and a mutant is then run against those tests alone, or against all the
  tests of their binary where they can share state (How it works, 5).
- **Result reuse** – a mutant is identified by
  `file + function + AST path + mutator + original tokens + replacement`, not
  by line or column. Its verdict is stored under the hash of its function and
  the fingerprints of the tests that ran it; while those hold, the mutant is
  not run again.
- **`--since <ref>`** – limits the run and its report to the mutants that the
  diff against `<ref>` touches.
- **Three kinds of gaps** – an undetected mutant is *not detected*, *not
  infected* or *not reached*, which tells what the tests lack: an assertion,
  an input or a test case.

Requires Go 1.27.5 or later, and the same Go version for building gomutator and
the module under test (it reads the compiler's export data).

## Install

Homebrew builds gomutator with its own Go package. At runtime, gomutator
uses the `go` command on your `PATH`. Both Go versions must match.

```sh
brew install Koki-Taniguchi/tap/gomutator
```

To build gomutator with your project's Go toolchain, run this command
with that version of Go.

```sh
go install github.com/Koki-Taniguchi/gomutator/cmd/gomutator@latest
```

## Usage

```sh
gomutator                       # all packages (./...); saves the verdicts in .gomutator/snapshot.json
gomutator                       # again: verdicts that still hold are not run
gomutator --since main          # on a branch: the mutants of the lines changed since main
gomutator ./pkg/parser/...      # some packages
gomutator --only 1a2b3c4d       # re-check one mutant after adding a test
gomutator --reporter json       # mutation.json (mutation-testing-elements schema v2)
gomutator --reporter agent      # a JSON report on stdout, for a coding agent
```

| flag | |
|---|---|
| `-C dir` | run in `dir` (inside the module) |
| `-j n` | parallel mutant runs (default `GOMAXPROCS`) |
| `--test-cpu n` | CPUs (`GOMAXPROCS`, `-test.cpu`) of each test process, the dry run's too (default all): with `-j`, at most `j × n` busy, so that the tests' own parallelism does not starve the other workers; part of the cache key |
| `--since ref` | limit the run and its report to the mutants `git diff ref` touches (untracked files included; a renamed Go file, one with a configured clean filter, and one that is a link whose target, a link on its way or the file it ends at changed, or that leads outside what git tracks, count as changed all over) |
| `--shard k/n` | run and report only part `k` of `n` of the mutants, split by their id: one of `n` CI jobs (give each its own cache) |
| `--only id` | run and report only this mutant (repeatable; a unique prefix is enough), with every test of the binaries that link it and the tests that reached it (through a command they run), even when the coverage would decide it, and past the cache and the accepted file |
| `--reporter text\|json\|agent` | repeatable; `text` is the default |
| `--report-dir dir` | where `mutation.json` goes (default `<cache-dir>/report`) |
| `--cache-dir dir` | default `<module root>/.gomutator`; one run at a time uses it (another on it stops at once; on darwin, dragonfly, freebsd, linux, netbsd and openbsd, elsewhere do not share it) |
| `--serial pattern` | never run one package's tests for two mutants at once (see below) |
| `--serial-on pattern` | the same, only for runs whose tests call into these packages (see below) |
| `--worker-env NAME=VALUE` | set a variable for test runs (`GOMUTATOR_*` names are rejected); `{worker}` in the value becomes the worker number (see below) |
| `--tags tags` | build tags |
| `--short` | run the tests with `-test.short`: slow tests that skip under `go test -short` kill no mutant, and the run is that much faster |
| `--arid-callee pattern` | treat calls as logging (see below) |
| `--exclude-mutator name` | skip a mutator |
| `--mutate-noise` | also mutate what is left out as noise: logging (but for `--arid-callee`), error and panic messages and usage texts, literals beside an error that is not nil |
| `--no-cache` | ignore cached results |
| `--cache-key s` | mixed into the cache key: name what tests depend on besides the files and environment variables they read (those are tracked), such as `--cache-key "schema=$(git rev-parse HEAD:db)"` for a database the tests use |
| `--fail-on-survived` | exit 2 when a mutant in scope is not detected (accepted mutants aside) |
| `--min-score pct` | exit 2 when the score of the mutants in scope is below `pct`, a decimal such as `64.4` (unrounded; no valid mutant in scope passes) |
| `-q` | no progress on stderr |

Exit codes: `0` ok, `1` error, `2` `--fail-on-survived`/`--min-score` gate, `4` the tests
fail with no mutant active.

### Reports

The text summary groups the undetected mutants by how far the tests got:

- **not detected** – tests are run on the mutant, and all of them still pass.
  It needs a stronger assertion; an equivalent mutant is accepted instead
  (see below).
- **not infected** – tests execute the code, but only with values for which
  the mutant gives the same result as the original (known from the dry run
  alone; the mutant is not run). It needs another input, typically a boundary.
- **not reached** – the code is not executed by any test. It needs a test
  case.

The score is split the same way: `score = reach × strength`, where reach is
the share of mutants some test runs and strength the share of those detected.
A low reach calls for more test cases, a low strength for better inputs and
assertions.

With `--reporter json`, the results go to `mutation.json` as a
[mutation-testing-elements](https://github.com/stryker-mutator/mutation-testing-elements)
report (schema v2), the report format of StrykerJS. Mutants outside
`--since` or `--only` appear as `Pending` unless they are already known to
be `Ignored` or `CompileError`. For a `CompileError`,
`statusReason` gives the first line of the Go compiler's diagnostic for the
site. All mutants at that site share the diagnostic. An older snapshot
with compile errors but no diagnostics is rebuilt automatically.

With `--reporter agent`, stdout gets JSON with a summary and the number of
test processes started. For every undetected mutant in scope it shows the
gap, the source of the enclosing function and the tests that reach it. After
writing a test, `--only <id>` checks that mutant again (one that no test
reaches stays not reached, though `--only` runs it).

## Mutators

| mutator | mutation |
|---|---|
| ArithmeticOperator | `+`↔`-`, `*`↔`/`, `%`→`*` (numbers) |
| BitwiseOperator | `&`↔`\|`, `^`→`\|`, `&^`→`&`, `<<`↔`>>` |
| EqualityOperator | `<`→`<=`,`>=`; `<=`→`<`,`>`; `>`→`>=`,`<=`; `>=`→`>`,`<`; `==`↔`!=` |
| LogicalOperator | `&&`↔`\|\|`, and each operand alone: `a && b`→`a`, `b` (that the tests show the other one matters); none for `a && a` |
| ConditionalExpression | `if` condition → `true` / `false`; `for` condition → `false` |
| UnaryOperator, BooleanLiteral | `-x`→`x`, `^x`→`x`, `!x`→`x`, `true`↔`false` |
| StringLiteral | `"s"`→`""`, `""`→`"gomutator"` (not for `errors.New`, `fmt.Errorf`, `panic` messages, nor a flag's usage text) |
| MethodExpression | One function for the other: `bytes`: `HasPrefix`↔`HasSuffix`, `Index`↔`LastIndex`, `ToLower`↔`ToUpper`, `TrimPrefix`↔`TrimSuffix`; `math`: `Ceil`↔`Floor`, `Max`↔`Min`; `slices`: `Max`↔`Min`; `strings`: `HasPrefix`↔`HasSuffix`, `IndexAny`↔`LastIndexAny`, `IndexByte`↔`LastIndexByte`, `Index`↔`LastIndex`, `ToLower`↔`ToUpper`, `TrimPrefix`↔`TrimSuffix`; and `min`↔`max`. The call left out for its first argument, `f(s, …)`→`s`: `bytes`: `TrimSpace`; `strings`: `TrimFunc`, `TrimLeft`, `TrimPrefix`, `TrimRight`, `TrimSpace`, `TrimSuffix`, `Trim`. None with an empty prefix, suffix, cutset or set of characters (the same call), nor with a multi-value argument, `f(g())` |
| AssignmentOperator | `+=`↔`-=`, `*=`↔`/=`, `%=`→`*=`, `&=`↔`\|=`, `^=`→`\|=`, `&^=`→`&=`, `<<=`↔`>>=`, and `x op= y`→`x = y` (not for shifts, nor where it is the same: `x &= 0`, `x *= 0`, `x += y` right after `var x int`) |
| UpdateOperator | `x++`↔`x--` (not in `for` post statements) |
| CallStatement | a call statement is removed (not `panic`, `os.Exit`, `Close`, `Unlock`, `Done`, `Flush`, `Sync`, `Grow`, context cancel functions) |
| FnValue | the function returns at once: zero values, `true`/`false`, `0`/`1`/`-1`, `""`/`"xyzzy"`, `nil`, or an error (cargo-mutants style); not what it returns already, nor what a literal mutant of a function that returns one constant returns (by value: `return 1.0` gets no `return 1`) |
| AssignmentStatement | an assignment with `=` is removed (`u.Status = Active`, `m[k] = v`, `xs = append(xs, x)`) |
| BlockStatement | the body of an `else`, of a `case` and of a `range` loop is removed (an `if`'s own body: its condition set to `false` does that) |
| LoopControl | `break`↔`continue` of the innermost loop (a `continue` in a `switch` or `select` inside it too: as `break` it leaves the `switch`) |
| ErrorReturn | `return …, err`→`return …, nil` |
| NumberLiteral | a number literal `n`→`n+1`, `n-1` by its type (`0.5`→`1.5`, `-0.5`; `1` of a float type →`2.0`, `0.0`; only those its type holds and tells apart from `n`, in `float32` too; not a `make` capacity, a file permission, a complex value however written, nor a value another `case` has) |
| CompositeLiteral | a composite literal with elements and its type written out is emptied: `[]int{a, b}`→`[]int{}`, `T{X: 1}`→`T{}`, `[...]string{"a"}`→`[1]string{}` (not under `&`, nor beside an error that is not nil, nor a struct or array of zero values: `T{X: 0}` is `T{}`, though `T{V: 0}` with `V any` is not) |
| NamedConstant | the use of a constant the module declares, as its value written as a literal: `limit`→`4`, `2` (`limit = 3`), `prefix`→`""`, `debug`→`true` (not constants of other modules such as `time.Second`) |

In generic code, an operator on a type parameter is mutated when the
replacement is valid for every type of its type set (`a + b`→`a - b` for
`T ~int | ~float64`, not for `T ~int | ~string`; for `interface{ A | ~int;
B | ~int }` with `type A string`, `type B string`, the set is `~int`), and
FnValue returns a value of every type of it.

Literals returned beside an error that is not nil are not mutated: a caller
that checks the error never looks at them. The error is known not to be nil
when it is new (`errors.New`, `fmt.Errorf`, a composite literal), a
package-level variable with a value (`io.EOF`, `var errX = errors.New(…)`),
or made of `err` inside `if err != nil` (`err`, `fmt.Errorf("…: %w", err)`;
the same variable, or the same field of the same variable: not `b.Err` inside
`if a.Err != nil`);
`return 0, err` after `err := f()` alone may return the 0, and is mutated.
So is the count of an io method (`Read`, `Write`, …), which holds with the
error (`return n, io.EOF`). Constant
expressions are not mutated (a constant context cannot hold a switch), nor
are the calls of `defer` and `go` statements themselves (their arguments are
evaluated where the statement runs). Bodies that must end a
function (the final `switch` of a function with results) are not removed,
nor is a `continue` of a final `for {}` swapped.

**Logging is skipped (arid code).** Statements that only log, and `if`s or
blocks that only log, are not mutated: calls into `log` (but for its
`Fatal*` and `Panic*`, which end the program or panic), `log/slog`,
`fmt.Fprint*(os.Stderr, …)`, `print`, `println`. What prints to stdout is a
program's output (and what an example checks), and is mutated.
Neither is what only feeds a log line: assignments of side-effect free
values to local variables that nothing but such code reads (counters, sums),
the `if`s and loops made only of those, and the condition of
`if err := f(); err != nil { log… }` (`f(…)` itself is mutated). Add your logger with
`--arid-callee github.com/you/app/logger.*` (`pkg.Func`, `pkg.Type.Method`
and `pkg.Type.*` work too); the functions it matches are not mutated either.

**Ignoring code.** A `// gomutator:ignore` comment at the end of a line skips
that line, on its own line it skips the next line, and in a function's doc
comment it skips the function. Mutator names after it skip only those
mutators (`// gomutator:ignore StringLiteral, FnValue`); other words are free
text.

**Accepting equivalent mutants.** A mutant that no test can tell apart from
the original (an equivalent mutant) is accepted in `gomutator.accepted.json`
at the module root, a JSON object from the mutant's id (the `[...]` of the
text report) to the reason:

```json
{"3b8e90fa25604366": "capacity hint: the result is the same"}
```

An accepted mutant normally gets `Ignored`. It is skipped and counts toward
neither the score nor the gates. Use `--only <id>` to run it again and see
its actual verdict.

The text report flags entries to review in `gomutator.accepted.json`.
The agent report lists their ids under `acceptance`. Neither edits the file.

- `compileError` lists accepted mutants in scope whose site no longer
  compiles. They keep the `CompileError` verdict and stay outside the score.
- `killed` lists accepted mutants that tests detected on a recheck with
  `--only`.
- `stale` lists ids missing from a full `./...` run for the current build.
  A code change or a gomutator upgrade can change an id. Check the new
  mutant before accepting it again. A run limited to particular packages,
  lines, ids, shards, build tags or mutators skips this check, as does a
  run with `--serial-on` or `--arid-callee`. The check also skips builds
  where cgo or type checking prevented full instrumentation. Use the same
  build settings and `--mutate-noise` setting as when accepting the mutant.

## How it works

1. `go list` finds the packages; each package is type-checked from source,
   importing its dependencies from the export data the go command builds.
2. Every mutation site becomes Go that asks the runtime which variant is
   active, e.g. `a + b` becomes a function literal that returns `a - b` when
   its mutant is on. The runtime is a package added to the module through the
   overlay, with a second one (`_gomutatorhost` in the directory of each
   tested package, or `_gomutatorhost_<name>` beside it) for the test
   binaries; test files get calls that tell it
   which test is running. The order in which Go initializes the packages and
   their variables is kept. Lines are
   kept, so line numbers in panics and `runtime.Caller` do not move; the
   function does, for what a site's literal calls (an operand of `&&`):
   `runtime.Caller` there sees `F.func1`, and one frame more, where go test
   shows `F` (see Limitations).
3. One test binary per package is built with `go test -c -overlay`. A site
   that does not compile is left out and reported as `CompileError`.
4. The dry run (`-test.parallel=1`) records, per top-level test, the mutants
   it reaches, the mutants it *infects* (the mutated value would differ, for
   side-effect free mutations), and the functions it runs.
5. Each mutant runs the tests that infect it (or reach it) with
   `-test.failfast`, cheapest chance of a kill first: the previous killer,
   the tests that killed other mutants of the same function, then the others
   from the cheapest up, in batches that double (a batch costs at most what
   the batches before it cost together), the tests of one binary in a batch
   in one process, the cheapest binary first. Where the package or its tests
   declare a package-level variable, or the binary does more than run its
   tests one by one (a `TestMain` that is not `os.Exit(m.Run())`, code that
   runs tests itself or reads `-test.failfast`, among others), every run
   takes all the tests of the binary instead, without `-test.run`: one test
   can pass or fail over what another left. A test
   runs whole, not only its subtests that reach the mutant: one can fail
   alone over what another prepares, and the whole test stops at its first
   failure anyway. The time limit comes
   from the dry run's durations, scaled by how much slower the tests have
   been running next to the other workers; a run that exceeds it is retried
   once with 3x the limit, and a failure right after such a kill is run
   again (the killed run can leave a database statement going). A mutant that runs 100x more often than in the dry run, and a
   million times at least, stops the binary at once (infinite loops).
6. A verdict is stored together with a hash of the function that holds the
   mutant and with the fingerprints of the tests that ran: a test's fingerprint hashes its own
   code, the test helpers and `testdata`, every function it ran, what its
   binary's tests read while they ran (other files, such as
   `../migrations/*.sql`, and environment variables, recorded with
   `-test.testlogfile` as `go test` does) and the versions of the modules its
   binary links. A changed function only re-runs the tests that ran it, and
   only the mutants those tests cover (a verdict of runs that took all the
   tests of a binary holds while every one of them does); an updated
   dependency only the tests whose binaries link it. Runs on different packages keep each other's
   verdicts: the module's packages a run is not given are probed, not
   mutated, and a survivor holds for any of the tests it survived. A
   snapshot made by a gomutator whose instrumentation or records differ is
   not used: the first run after such an upgrade runs every mutant.

Hits are credited to every test that is running at the time (between entering
the test and its cleanup, excluding the time a parallel test waits) and to
tests that left goroutines behind; hits outside any test (package
initialization, `TestMain` before and after `m.Run()`) are credited to all
tests of the binary. The exception is the initializer of an unexported
package-level variable: its mutants are credited to the tests that ran a
function reading the variable (or a variable initialized from it), as long as
no such function runs during initialization, no test file names the variable,
and the initializers only make their values (no call but a conversion, `len`
and `cap`, nothing that can panic, once mutated too: `2 * n` becomes
`2 / n`): a call can keep the value elsewhere, and a panic stops every test.

### Tests that share state

Mutants run in parallel. When the tests of a package use a fixed resource,
such as a database with a fixed name, two mutants must not run the same
package's tests at once. `--serial ./internal/db/...` (an import path pattern,
`path/...`, a glob, or `all`) runs those packages' mutants one at a time;
others still run in parallel.

`--serial-on ./internal/db/dbtest` is finer: the matching packages (say, the
helper that creates the database) are not mutated but probed, and only the
runs whose tests called into them in the dry run are serialized per package.
Mutants covered only by tests that never touch the database still run in
parallel. The faster fix is to name the resource per worker, so that nothing has to
wait. Every test run gets `GOMUTATOR_WORKER` (0..j-1), unique among the runs
at the same time, and `--worker-env` passes it under a name of your choice:

```sh
# the test helper appends $TEST_DB_SUFFIX to its database names
gomutator --worker-env 'TEST_DB_SUFFIX=_w{worker}' ./...
```

## In CI

Keep `.gomutator/snapshot.json` between runs; it is all a later run needs
(paths in it are relative to the module root, and the instrumentation is
made again when missing). A pull request restores the cache of its branch,
or else the one of the main branch:

```yaml
- uses: actions/checkout@v4
  with:
    fetch-depth: 0 # all commits: --since compares with an earlier one
- uses: actions/cache@v4
  with:
    path: .gomutator/snapshot.json
    key: gomutator-${{ github.head_ref || github.ref_name }}-${{ github.sha }}
    restore-keys: |
      gomutator-${{ github.head_ref || github.ref_name }}-
      gomutator-main-
- run: gomutator --since "$(git merge-base origin/main HEAD)" --fail-on-survived
```

A whole run splits over CI jobs with `--shard 1/4` … `--shard 4/4`: each
runs and reports a quarter of the mutants (the same quarter each time, by
their id) and keeps a snapshot of its own (put the shard in the cache key).
The gates apply to each shard's mutants.

A diff that touches no Go file of the packages given (documentation, tests
only) ends the run at once with no mutant in scope. Otherwise `--since`
instruments every package given, but builds and dry-runs only the test
binaries that link a changed package, or can run a command that does (code
in them outside the standard library imports `os/exec`, or the module's
names `os.StartProcess` or `syscall.ForkExec`), whose tests are the only ones that
can reach a mutant in scope; the other binaries' tests that changed collect their
coverage in a later run. Without a snapshot, giving it the packages the change
is in (and those whose tests reach them) saves instrumenting the rest, or let
the main branch's cache provide the coverage. Pass the merge base rather than
`origin/main` itself, so that changes made on main since the branch started
are not in scope.

## Dependencies

Only the standard library. Type information comes from `go/types` with the
export data `go list -export` produces (`go/importer` with a lookup), which is
what `golang.org/x/tools/go/packages` does internally.

## Limitations

- Supported platforms: **Linux (Ubuntu), macOS, and Windows**. Other Unix
  systems (such as FreeBSD/OpenBSD/NetBSD) are not supported targets.
- The tested binary and gomutator must use the same Go toolchain version.
- Packages with cgo files are not mutated, nor are packages with a Go file
  that is embedded (`//go:embed`): the overlay would change what is embedded.
  Their files, and the C, assembly and header files of every package, count
  for the tests that link them; a header outside the package's directory
  (`#include "../x.h"`) does not.
  Nor, with a warning, are packages with a Go file whose name holds a line
  break, which the records of the runs (lines) cannot name.
- A `//go:embed` pattern that takes in a file gomutator adds or replaces for
  the runs stops the run, with the package, the pattern and the file: the
  tests would find embedded what `go test` does not embed. That is `*.go` or
  `*` in a tested package (its test files are built from instrumented
  copies, beside `zz_gomutator_host_test.go` and
  `zz_gomutator_main_test.go`), `all:*` there (the `_gomutatorhost`
  directory too), a directory that holds a tested package, a pattern that
  matches `0!gomutator.go` in a mutated package or the `gomutatorrt`
  directory in the module's root. Name the files to embed in the pattern, or
  leave the package out of the run.
- A command the tests build from the module with `go build` or `go run`
  (either by package path such as `go run ./cmd/tool` or by single `main`
  file such as `go run ./cmd/tool/main.go`) contains the mutants (the
  overlay is in `GOFLAGS`), and what it reaches counts for the test that
  started it (a test binary that links no package with mutants runs when
  the module's code in it imports `os/exec` or names `os.StartProcess`). A
  binary built otherwise (a Makefile, a container image) does not see them. Tests that run `go list` on the
  module see the instrumented code too. A `go vet` they run on the packages
  of the run fails, and so does the vet of a `go test` they run on them: it
  cannot enter the directories of gomutator's packages, which only the
  overlay has, and would look at the instrumented code. The test then fails
  before any mutant and the run stops (a test that expects that `go test`
  to fail is satisfied by this failure instead). gomutator does not turn
  the vet off itself: a package whose vet fails would pass in the runs
  alone. Set `GOFLAGS=-vet=off` for `go test` and for gomutator alike when
  the tests run `go test` on the module.
- Such a command records what it reaches when it links a mutated package
  that depends unconditionally on `syscall` across build configurations (a
  chain of non-test, non-cgo files with no build constraint reaching
  `syscall` through `syscall`, standard-library packages, or same-module
  packages — external or vendored modules that a child `-modfile` could
  redirect are not relied on), or when it is one of the module's commands
  (`go list ./...`) without tests. A command in `testdata`, or one a test
  writes, that links only mutated packages without such a chain records
  nothing: every test of a binary that starts a process then runs for every
  mutant of those packages, and that binary collects its coverage again at
  every run.
- A command built from the instrumented sources must inherit the
  `GOMUTATOR_*` environment variables when it runs so the active mutant and
  coverage reach it (for example, keep `GOMUTATOR_*` when setting `cmd.Env`).
  When a command that links a `Sys` call runs without `GOMUTATOR_ENGINE`
  (and can write to the cache directory), gomutator stops with an error; a
  child that links no `Sys` call or runs in a read-only/isolated filesystem
  cannot report the missing environment. Likewise, a child process whose
  file-descriptor limit leaves no free descriptor (for example, `ulimit -n 3`)
  cannot open its dry-run record file; keep at least one free descriptor if
  dry-run child coverage is needed.
- A `go build`, `go run` or `go test` the tests start with other build tags
  or for another system (`-tags`, `GOOS`) compiles the files as they are
  instrumented for the build gomutator runs. The files only that build has
  are left as they are, without mutants. Where a name has another type or
  meaning there (a constant or a type a file of that build declares), the
  instrumented code may not compile: the test fails without mutants, and
  the run stops. Single-file `go run cmd/tool/main.go` is supported
  (declarations in files declaring `func main()` whose standalone meaning
  differs from the whole package are excluded); multi-file subset lists such
  as `go run main.go helper.go` that omit a sibling file changing name
  resolution or types are outside single-file support—invoke the package path
  (`go run ./cmd/tool`) instead. Tag-gated `//go:embed` patterns in files
  excluded from the parent build are also scanned when tests can start child
  commands so a child build cannot silently embed gomutator's overlay files.
- What a process the tests start reads is not known (a script, a command):
  the verdict of a mutant whose runs started one is not reused, and a test
  binary that starts a process collects its coverage again at every run (its
  tests are marked binary-wide because the test that reaps a child need not
  be the test that observed its output). On Linux and macOS the host checks
  both `RUSAGE_CHILDREN` and `waitid(P_ALL, ..., WNOHANG|WNOWAIT)` so
  un-waited (`Process.Release`) or still-running children are detected as
  well (children auto-reaped while `SIGCHLD` is ignored on Linux leave no
  rusage or zombie and remain outside the model); on other Unix systems and
  Windows, un-waited processes fall back to the test log. When running as
  PID 1 or under Linux `PR_SET_CHILD_SUBREAPER`, the outer wrapper re-execs
  the engine as a child and reaps adopted orphans via `Wait4(-1)`. If a test
  or a package `init` replaces its own process image with `syscall.Exec`, the
  new image detects the `.live` marker (created as early as the first `Sys`
  call), marks the dry run partial/replaced with a warning, and marks mutant
  runs blind.
- Where the test files of a package (or files left out of the current build
  for another tag/OS) declare, for the package, a predeclared name that its
  code uses (a helper `min` or `len`), or where an internal test file
  changes how a package declaration type-checks — either in the package's
  own test binary or in another package compiled for that test binary
  (`q [p.test]`) — those declarations are not mutated, with a warning. Where
  a predeclared name used by gomutator's own code (a type, `true`, `false`,
  `nil`, `new`) or a package type declaration itself changes, the package is
  not mutated.
- Direct and deferred calls to `t.Parallel()` / `(*testing.T).Parallel(t)`
  pause the test's duration timer while waiting on parallel siblings; bare
  method values (`f := t.Parallel`) and method expressions
  (`f := (*testing.T).Parallel`) are left unwrapped so `reflect` /
  `runtime.FuncForPC` observe the original function pointer.
- What gomutator adds to a package's tests may not change the order in which
  the packages are initialized: where it cannot tell that the order is kept,
  the run stops before any mutant is scored. A package with no external test
  package (`package p_test`) gets a new one, which changes nothing. One that
  exists must depend already, directly or not, on every package the
  runtime's part for the tests imports (`errors`, `io`, `os`, `reflect`,
  `runtime`, `slices`, `strconv`, `sync`, `sync/atomic`, `syscall`, `time`,
  `unsafe`: `fmt` or `testing` bring them all), or else the package's own tests (`package p` in
  its `_test.go` files) must; the same holds, with the package's own tests
  alone, where a package the tests link has the import path `p_test` already
  (a directory `p_test` beside `p`). Where the tests have no `TestMain`,
  gomutator adds one, to a test package that depends already on `os` and
  `testing`: a package whose only test files are examples in `package
  p_test`, which import `fmt` but not `testing`, stops the run (add `import
  _ "testing"` to them, or a test file to the package). The linker orders
  the packages by the names of their init tasks, in which the dot of a
  path's last element is `%2e`: for a package such as `q.v2`, or where the
  package's own tests import the runtime, the run stops if a package the
  tests link sorts between the importer and both places of the runtime's
  directory.
- A file or directory where the runtime's directory for a tested package
  goes (`_gomutatorhost` in the package's directory, or
  `_gomutatorhost_<name>` beside the package `<name>`) stops the run, at
  every run; so does a package or a module of the workspace that has its
  import path.
- Tests that rely on two parallel tests running at the same time can hang in
  the dry run, which uses `-test.parallel=1`. Where a test file of the
  binary, or a package it links outside the standard library, imports `flag`
  or names `os.Args`, the dry run keeps the parallelism of the other runs
  instead (a test may read `-test.parallel` and go on only with that
  value); what the tests reach then counts for every test running at the
  time, and more tests run per mutant. A test that learns the value another
  way (a package of the standard library that reads the flags for it) can
  still see 1 in the dry run only.
- Of the flags of `go test` in `GOFLAGS` (the one the tests have: `go env`'s,
  or `--worker-env GOFLAGS=...`), `-v`, `-short` and `-parallel` go to every
  run of the test binaries, as `go test` gives them (integers as the go
  command reads them: `-parallel=010` is 8; the dry run keeps its
  `-test.parallel=1`, see above), and `-count=1` and `-vet` change nothing.
  Any other
  that is set (`-run`, `-skip`, `-count=2`, `-cpu`, `-timeout`, `-failfast`,
  `-json`, `-shuffle`, ...) stops the run: gomutator starts the test binaries
  itself, with its own flags, and would not run the tests as `go test` does
  there. So does a coverage flag (`-cover`, `-covermode`, `-coverpkg`,
  `-coverprofile`): with coverage the go command builds the packages from
  the files in their directories, not from the overlay, and no mutant would
  be in the binaries. And so does `-overlay`: gomutator's own overlay would
  take its place, and the mutants would be judged on other sources than
  `go test` builds.
- What the tests read under the temporary directory (`TMPDIR`, `GOTMPDIR`,
  `t.TempDir()`; a relative one under the package's directory) is not
  tracked, nor the values of the variables that pick it (`TMPDIR` but on
  Windows, `GOTMPDIR`; `TMP` and `TEMP` count: only the system reads them,
  on Windows), nor what `TestMain` reads before
  `m.Run()` (Go's test log starts in `m.Run()`; reads after `m.Run()` are
  captured before `os.Exit`), nor the times of files
  and directories (`ModTime`), nor where a link points (`os.Readlink`, which
  the test log does not name), nor the names of files read that hold a line
  break: a test whose result depends on them needs `--cache-key`. Nor are
  the variables `--worker-env` sets read as the tests' inputs: they are in
  the cache key as the flag gives them (`{worker}` as written), but
  `GOFLAGS`, which is tracked with each worker's value.
- The environment is in the cache key as far as Go reads it outside the test
  log: `go env`'s build settings (from its configuration file too), the
  go.work it uses, `GOROOT`, and the variables the standard library reads
  itself (`GOGC`, `GOMEMLIMIT`, `GOMAXPROCS`, `GOTRACEBACK`, `GORACE`, `TZ`,
  `ZONEINFO`). What else is read outside the test log is not: the zone
  files the time package opens itself (`/etc/localtime`, the zone
  database), what a Windows API reads (the temporary directory of
  `TMP`/`TEMP`), what C code or a sanitizer reads. A test whose result
  depends on them needs `--cache-key`.
- A `TestMain` that calls `m.Run()` more than once, or whose test files may
  call it where they do not show the call (`Run` taken as a value, a
  `*testing.M` put in an interface or a struct, copied, or given to a helper
  of another file or package, as `goleak.VerifyTestMain(m)` is): its binary
  collects coverage at every run and its verdicts are not reused, and its
  mutant runs run all binary tests without `-test.failfast`, matching `go test`.
- A package whose files take the name `TestMain` otherwise than as
  `func TestMain(m *testing.M)` in both the package and its external test
  package (a test `TestMain(t *testing.T)`, a variable, an import named so)
  stops the run: gomutator's own `TestMain` has nowhere to go. An import
  that takes the name without naming it (a dot import of a package that
  exports `TestMain`, a package named so imported by its path) is not
  looked at, and the build fails.
- What a function called from inside a mutation site (an operand of `&&`
  or `||`, which the instrumentation wraps in a function literal) sees of
  the stack: its caller is the literal (`F.func1`), one frame further from
  `F`, in every run, the dry run too, so a test that checks it fails without
  mutants; what only a mutant's path makes of it (a log's source function,
  a frame counted up) is decided with the literal's frames, not go test's.
- An `os.Exit` the test files take as a value (`e := os.Exit; e(m.Run())`)
  is left as it is (a test can look at which function it is), so ending
  `TestMain` through it leaves the records provisional, as a helper of
  another package that exits does: its binary collects coverage at every
  run and its verdicts are not reused.
- A test binary with no test, example or fuzz target (only a `TestMain`
  that checks something after `m.Run()`) is never run: the mutants only it
  would reach are not reached.
- `//line` directives are not followed: positions are the file's own lines,
  as `git diff` counts them for `--since`. A directive is what the compiler
  takes for one (a `//line` comment where its line starts, a `/*line*/` one
  anywhere, ending in `:line`); a `//line` comment after code or indented is
  a comment. A file with one has no
  uninstrumented copies of its functions, an expression or statement that
  holds one (`a || /*line x.go:80*/ b`) has no mutants (its code, written
  anew, would lose the directive), and a site after one that does
  not compile stops the run, since the compiler names the position the
  directive gives. Generated files (`// Code generated ... DO NOT EDIT.`), where these
  directives usually are, have no mutants.

## Development

```sh
go test ./...
go test ./internal/instrument -run TestGolden -update  # rewrite the golden files after a change to the instrumentation
make conform                    # the Go code against the Lean spec (needs Lean)
make mutate                     # gomutator on itself, with the fast tests (--short)
make mutate ARGS=--since=main   # only the mutants of the changed lines
make mutate-clean               # empty the build cache those runs fill
```

`make mutate` treats the engine's progress logging (`engine.logf`) as arid.

`testdata/shop` is a small fictional module the engine tests run on.

## License

[BSD 3-Clause](LICENSE). [NOTICE](NOTICE) lists what is adapted from Go,
with its license.
