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
  Where what the site's operation does shows no line (`&&`, `||`, `+`, `-`,
  a comparison of basic values, `min`, `+=`, ...: not an integer division,
  a shift, a comparison of values that are not basic, a call into another
  package), an operand is declared on its own line: what it calls and where
  it panics are where they are in the source (`runtime.Caller`, the frames
  of a recovered panic), with a mutant active and without. An operand
  written inline there cannot panic. `v[0] &&` over `v[0]` on the next line
  gets the right operand alone, whose panic is on the second line.
- Every function with mutants also gets an uninstrumented copy after the
  file's last line, its body under a `/*line*/` directive so that it keeps its
  positions. The function's entry calls the copy unless the active mutant is
  one of its own (`Off(lo, hi)`, one comparison; never in the dry run), so a
  mutant run executes instrumented code only in the function that holds the
  mutant: the switches cost 2-30x in tight loops. Functions a test could tell
  from a copy get none: type parameters, a `//go:` directive, an unnamed or
  blank parameter, a call of the builtin `recover` (it only works in the
  deferred function itself; told by its type, however it is written:
  `recover ()`), and a call that reads the stack (`runtime.Caller`, `Callers`,
  `Stack`, `debug.Stack`, `PrintStack`: the copy has another name and adds a
  frame), directly or through calls within the package, or a call of a
  function value (a variable, a field, a parameter, a call's result, or a
  `range` over a function iterator), an
  interface method or reflect's `Call`: what it calls may read the stack,
  whatever the package's files show it holding (a function of another
  package that a test puts there sees the caller's name). So do the
  functions that call one of these (a reference counts as a call), whose
  frames a reader sees further up: 178 of the 330 copies of gomutator's own
  functions are left. A function of another package called by its name (a
  logger's source position) is not followed: the check below catches what
  that makes a test fail without the mutant. Whether a function has no copy
  for this reason is in its scope's hash: an edit of another function (a
  callee that starts calling a value) that gives or takes its copy decides
  again what ran it. The other reasons are in the function's own tokens (a
  directive, in its file's bytes), and a copy is otherwise one no test can
  tell apart, so that whether it has mutants (and so a copy) needs no place
  there.
- A copy is still a frame of its own with a name of its own, which a function
  of another package called by its name can see (the function of a `slog`
  record's source, a caller a fixed number of frames up). The dry run has no
  copies, so such a test passes there and would kill every mutant it runs
  for. A kill's failing test is therefore run once without a mutant: if it
  fails with the copies and passes without them (`GOMUTATOR_NOTWIN`), its
  binary runs without the copies from then on and the mutant is decided
  again; so is a mutant whose runs had the copies when another worker's
  check turned them off meanwhile. What such a reader sees only on the
  mutant's path (the test fails, or passes, because of a copy only with the
  mutant) is not caught.
- The `/*line*/` directive also maps compiler errors in a copy back to the
  original lines, where they would disable a site of the instrumented body.
  A copy is the original's text with the same free identifiers, so it does
  not fail to compile where the original compiles.
- A site that does not compile is found from the compiler's line and column,
  left out, and its mutants are reported as `CompileError`; the package is
  instrumented again and rebuilt. The builds pass `-gcflags=<module>/...=-e`
  (unless `GOFLAGS` has a `-gcflags`), so that the compiler reports every
  error rather than the first ten, and one rebuild is enough.

The output is composed from source text (post-order, children first), not by
printing an AST, so formatting and comments outside the sites stay.

## The runtime and the test hooks

The runtime is two packages written into the target module through the
`-overlay` file; the overlay can add directories, which the engine's own
builds need `-vet=off` for, since vet does not see them.

`gomutatorrt` (`internal/rtsrc/rt.go`) is what every instrumented file
imports, so all packages of one binary share one state. Nothing of it may
change the order in which Go initializes the packages and their variables,
which a test can observe (`spec/GomutatorSpec/InitOrder.lean`; the linker
takes, of the packages whose imports are done, the one whose path sorts
first, and the compiler, of the variables that wait for none, the one
declared first):

- It imports `sync/atomic` and `unsafe` only and has nothing to initialize
  (no `init`, no variable that needs code), so it has no init task and a
  package that imports it waits for nothing more. It reads the environment
  and the arguments from the Go runtime's copies (`syscall.runtime_envs`,
  `os.runtime_args`, by `//go:linkname`) at its first use.
- A file's record (`File{Key, Mutants, Scopes}`) is a variable that needs no
  code, and joins the runtime's list when the file's code first runs. The
  records of all the files are declared in a file of their own, which the
  overlay adds to the package under a name that sorts before every Go file
  of its directory (`0!gomutator.go`; `declsName`): the go command gives the
  compiler a package's files sorted by name, so they are declared before
  every variable of the package and, waiting for none, leave the others in
  their order (`front_kept`). The file is in every build of the package: one
  for another system or other tags, which a test may start under the
  overlay, has other files of the package, and each instrumented file among
  them still has its record (in the first file of the build gomutator runs,
  as it was at first, a build that left that file out did not compile).
  Since the runtime only
  knows the files whose code ran, the engine takes the files a binary links
  from its build (`linkedFiles`).
- The system calls (to write the records, to exit at the hit limit) are given
  by `Sys`, called from a variable declared before the package's own, in a
  second file beside the first (`0!gomutator_sys.go`; `sysName`), in every
  instrumented package that has `syscall` among its dependencies: the import
  it gets is of a package it waits for already (`edge_kept`). A command
  without tests gets the call too: `package main` is the last initialized of
  its binary, and the packages `syscall` brings wait for none of the others
  (`added_kept`). The call is `rt.Sys(sys.Getpid, sys.Getppid, sys.Exit,
  sys.Unlink, sys.Open, sys.Write, flags, sys.O_TRUNC, sys.EINTR)`: it names
  nothing but what the runtime and package `syscall` export, the same on
  every system but Plan 9, whose builds leave the file out (`//go:build
  !plan9`; package `syscall` has other functions there, and a program a test
  builds for it compiles as the source does). A function literal there, as
  the call had at first, used `len`, `bool` and `nil`, which are the
  package's own where one of its files declares them, a test file too.
- The instrumentation reads a package without its test files, which the test
  binary compiles it with. A test file that declares, for the package, a
  name of the universe changes what the name means in the package's files.
  Where the instrumentation may add the name (a type, `true`, `false`,
  `nil`, `new`: `instrument.MayEmit`), the package is left as it is, with a
  warning. Where the package's code uses it as Go declares it (a test
  file's `len` or `min`), the functions and variables whose code does are
  not mutated (`Package.Hidden`): what the instrumentation knows of the
  name (that `len` has no effect, that `panic` ends the function) is known
  of Go's, one declaration at a time. No mutant has a name its declaration
  lacks but `max` for `min` and `min` for `max`, left out where the test
  files have the other (the per-declaration check of `instrumentSrc`). Any
  other (a test file's own `len` in a package that calls none) changes
  nothing, and the files gomutator adds use no name of the universe at all
  (`TestGeneratedNamesNoUniverse`). The names are among the inputs of the
  package's instrumentation, the test files are not: an edit of a test file
  that declares the same ones leaves the instrumentation, and the sites
  found not to compile, as they are; the names, and the order of the
  variables with the test files (below), are read again alone
  (`PkgState.TestHash`).

The host (`internal/rtsrc/host/host.go`) is what follows the tests (the
running tests, the records' end, the test log), and imports `os`, `reflect`
and more. It is added as a directory of the overlay and imported by a file
added to one of the tested package's test packages (`placeHost`). The
external test package, which only the test binary's main imports: a new one
changes nothing (`added_kept`); gomutator makes it unless the package has one
or a package the binary links has its import path (a directory `p_test`
beside `p`). One that exists must depend already on all the host imports (it
does when it imports `fmt` or `testing`); failing that, the package's own
tests must, and import the host; else the run stops.

The linker takes, of the packages whose imports are initialized, the one
whose init task has the least name, and the names are not the import paths:
the dot of a path's last element is `%2e` (`linkPrefix`, checked against the
toolchain's symbols by `TestLinkPrefix`), so that `q%2ev2_test` is before
`q-thing`, which is before `q.v2/_gomutatorhost`. An importer that exists
waits for the host: the order of the others is kept if no package left is
between the two (`host_between`), which is so if the host is before its
importer (`host_kept`); a package between them would go first
(`between_changes`). The host goes to `_gomutatorhost` in the package's
directory or to `_gomutatorhost_<name>` beside it (not for the root of a
module), the first that is before the importer, else the first with no
package of the binary between (`pickHost`); the run stops if neither is.
Both places are checked at every run, before a verdict is reused: a
directory there, or a module of the workspace with that import path, stops
it (`placeHosts`).

Test files are instrumented too (syntactically): `Enter(t)` at the start of
every function taking a `*testing.T` or `*testing.F` (spelled `*x.T` with x
the testing import, `*T` under a dot import or for an alias the file
declares, but where a declaration in a function hides the name, as the
parser's resolution of the file shows: `type T = Other` in a test; a test
or fuzz target, which go test finds by `*T` or `*x.T` alone, always),
`Pause(t)` before and
`Enter(t)` after `t.Parallel()` (a statement of its own, on a name the file
declares; `t.Parallel` used as a value, and `(*testing.T).Parallel`, are
wrapped in the runtime's `ParFunc` and `ParMethod`, which do the same around
the call: `pause := t.Parallel`, `defer t.Parallel()`), `EnterName` in
examples. The records are
written when `TestMain` ends, so that they hold what its code after `m.Run()`
reaches (a teardown that checks a result): `defer Flush(Driver())` at the
start of `TestMain`, for one that returns to the binary's `main.main`
(`Driver`: the tests' code can call `TestMain` as a function,
`TestMain(nil)`, and that return writes nothing; the package's `TestMain`,
which takes `*M` or `*x.M` as go test finds it: `TestMain(t *testing.T)` is
a test, and gets `Enter`), and the code of every `os.Exit` the test files
call (the `os` import's, under any name it is imported by, not a local name
that hides it; `Exit` under a dot import of `os`, a call of it, never the
package clause or a label) wrapped in the runtime's `Exiting`, which writes
them. Every `m.Run()` the files call is wrapped in `Ran`, which writes the
records so far marked provisional. Called at once, the code is wrapped
(`os.Exit(Exiting(c))`, `Ran(m.Run())`); the call of a defer or go
statement, which runs later than the statement, gets the function wrapped
through the runtime's `ExitFunc`, `RunFunc` and `RunMethod`, which name no
type in the file (it can declare its own `int`), a value no code sees
(`defer os.Exit(m.Run())` runs `m.Run()` at the defer and `os.Exit` at the
return; `defer m.Run()` runs it at the return). Anywhere else (a function
value, `r := m.Run`, `e := os.Exit`) the function is left as it is: code can
look at it (its name through `runtime.FuncForPC`, a comparison), and go test
gives it the real one. An `os.Exit` through such a value skips `Exiting`:
the records stay provisional, as for a helper of another package calling
`os.Exit`. A `*testing.M` is what the file shows to be one, without type
information: a parameter of that type (of a function or a literal), a
variable declared with the type or with such a value (`m2 := m`), and
`(*testing.M).Run`; the type of the package's `TestMain` parameter is one,
whatever alias of another file it spells (`*M`): go test calls it with a
`*testing.M`. A file that may call `m.Run()` where it does not show the
call (`hidesRun`: it takes `Run` as a value, makes a `*testing.M` with
`testing.MainStart`, or uses one other than to call `Run` at once, compare
it, name it again in a function, or give it to a function of the file at a
`*testing.M` parameter: an interface or a struct holding it, a copy `*m`, a
helper of another file or package such as `goleak.VerifyTestMain(m)`) gets
an `init` that calls the runtime's `Unseen`: the binary's records never
pass for whole, a mutant run's end with a `RanMark` of code -1, the dry
run's say `m.Run()` ran again (`R`). What such a call read is not known to
be in the test log: another `*testing.M` (a copy) starts the log anew, and
testing writes its header only once. The count is the file's, not
`testing.M`'s (its `numRun`), which a call running in another goroutine
writes as the binary ends (the race detector fails such a read), and which
counts one `*testing.M` only. A `TestMain` that ends another way (a helper
of another package calling `os.Exit`), or that leaves the last example
running for `Exiting` and `Flush` (an `m.Run()` the file does not show),
leaves the records provisional: its binary collects coverage
again on every run, the verdicts
of mutants its tests cover are not reused, with a warning, and its mutants
are run with its tests rather than decided "not reached" or "not infected"
from a coverage that may stop short (nor does an unchanged run skip it). An
`os.Exit(0)` inside a test or an example (which `-test.paniconexit0` turns
into a panic it can recover) writes the records provisional too. What runs outside
any test, before or after them, is credited to every test of the binary (the
last example, which nothing else ends, ends as `m.Run()` returns). A
package without `TestMain` gets one through the overlay, in a file of a
name no file of the directory has: in its external test package, if that is
new or depends on `os` and `testing` already and has no other declaration
named `TestMain` (a test `TestMain(t *testing.T)`, a variable, an import
named so in any of its files); else in the package's tests, on the same
conditions (`testMainPackage`); else the run stops. The file is in no build
that has a file of the directory, left out of this one, that names
`TestMain` (`otherTestMains`: `//go:build !custom` for a `TestMain` behind
the tag `custom`, `!windows` for one in `main_windows_test.go`): a `go test`
the tests start with other tags, or for another system, builds the tests
under the overlay with that file, and a test binary has one `TestMain`.

Processes the tests start: a binary whose code can start one (its package,
or a dependency outside the standard library, imports `os/exec`, or a file
of the module in it names `StartProcess`, `ForkExec` or `CreateProcess`:
`commands`) is in scope of every `--since`, and runs even when it links no
package with mutants. Every test run gets the overlay in `GOFLAGS`, after
the `GOFLAGS` of `go env` (the variable would hide one of go's configuration
file), so a command a test builds with `go build` or `go run` contains the
mutants, is built as the test binaries are, and inherits `GOMUTATOR_ACTIVE`.
Nothing else is added: with `-vet=off` there, which only `go test` reads, a
`go test` that a test starts would pass where its vet fails it under
`go test`, and a test that looks at that would decide a mutant otherwise
(`TestChildVet`). Without it, the vet of such a `go test` on the packages of
the run fails: it looks at the instrumented code and cannot enter the
directories that the overlay alone has (the runtime's, the host's). The
test fails before any mutant, and the user sets `GOFLAGS=-vet=off` for
`go test` and the runs alike.
The engine gives its own process id in `GOMUTATOR_ENGINE`: a process whose
parent is another was started by the tests (the binary run again, a command,
whatever started it and when: a variable set by the test binary as it
starts would miss a process one of its packages starts while they are
initialized). Such a process ignores the hit limit and the test log's path,
which are the test binary's. In the dry run the test binary keeps
`GOMUTATOR_CREDIT` at the tests running now; a process the tests started has
no end to flush at, so it writes its records as they happen to
`GOMUTATOR_OUT.child.<pid>`, credited to those tests (to all of them without
the variable), and the engine merges them. In a mutant's run it notes
`child`.

What a process the tests start reads is in no test log, whether it links
instrumented code or not (a script). So the tests that started one are
recorded (`TestState.Kids`), and a binary that has such a test runs its dry
run again at every run (`BinaryState.Kids`), as one whose records stop at
`m.Run()` (`Partial`) or whose process left records (`Children`) does; so
does one whose `TestMain` called `m.Run()` twice, or whose test files may
call it unseen (the records say `R`): the test log may not hold what every
call read. The verdict of a mutant whose runs started a process is not
reused either (`Blind`), nor one that notes `ran` twice, or `ran -1`. The
processes are known two ways:

- Where the system tells what the processes a process started and waited
  for have used (`getrusage(RUSAGE_CHILDREN)`: Unix), the host looks at it
  each time the set of running tests changes: a change is a process that
  ended, credited to the tests that ran since the last look, or to all of
  them when none did (`K` in the records; `kids` in a mutant's run).
- A process not waited for, and every process elsewhere (Windows), is
  looked for in the test log, where the binary's code can start one
  (`commands`): `os.StartProcess` logs the open of the program, so the log
  names a file that can be executed, or one gone from outside the temporary
  directories (`startedProcess`; the name is relative to the directory of
  the process, which the log has in the next line). Without a mode to tell
  (Windows), every file counts.

A process writes only once a package it links has called `Sys`. A command a
test builds that links only instrumented packages without the call (none has
`syscall` among its dependencies, and its `package main` is not
instrumented) would write nothing, so where there is such a package
(`quiet`) and a binary's code can start a process, the module's commands
outside the patterns get a file with the call through the overlay
(`sysCommands`: those `go list ./...` names, without tests; the file is the
command's first, so that the call comes before the command's own variables,
whose initialization can end the process). A command it does not name (in
`testdata`, written by a test), or one with tests and no `syscall`, stays
silent. What only it reaches is not recorded, so the tests that started a
process (`Kids`) run for every mutant of the packages that cannot give the
call (`partialTests`): the mutant is decided by the tests go test would fail
with, at the price of runs that reach nothing.

Attribution: the runtime keeps the set of running top-level tests (entered,
not paused, cleanup not run) and the tests that left goroutines behind
(goroutine count above the count when they started). A hit is credited to all
of them; a hit while none runs (initialization, `TestMain`) is credited to all
tests of the binary. The dry run uses `-test.parallel=1` so that the set is
usually one test; not for a binary whose test files, or a package it links
outside the standard library, import `flag` or name `os.Args`
(`ObservesTestFlags`, `readsFlags`): a test that goes on only with the
parallelism of the other runs would reach nothing in the dry run, so there
the tests run as many at a time as in the mutant runs, and a hit counts for
all that run. It runs without `-test.v`, as the mutant runs and a plain
`go test` do (`testing.Verbose()` must not hold in the dry run only: a test
that returns when it does would reach nothing there), so how long each test
ran, which the timeouts and the order of the tests need, is what the host
measured (`D` lines of the records), not what `-test.v` prints: the time
during which the test or a subtest of it ran, without the time it was paused
in `t.Parallel`, and without the time it waited, its function returned, for
subtests that run in parallel after it (testing runs other tests meanwhile).
The host knows that a function returned from the `Recover` deferred in the
tests and in the literals given to `t.Run`; a subtest whose function is
declared elsewhere counts as waiting from the resumption of its first
subtest; so does the wait of a `t.Parallel` called outside the test files (a
helper in another package), which nothing pauses. The tests that fail
without mutants are named from the records too (`X` lines: the top-level
tests testing had as failed when they ended), where the records are whole;
a test, or `TestMain`, can print a line that looks like testing's
`--- FAIL`, so of the output's names only the examples' are added then
(testing decides an example after it returned, where the host does not
see), and the output's names stand alone only without whole records (a
binary that ended at a panic).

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
decided without running. Infection is decided with `!=`, so weak mutation is
only used where `==` tells apart what a test can: integer, string and boolean
results (not floats: `-0.0 == 0.0`, while `1/x` and `fmt` tell them apart).
Strings are compared by content: a test that looks at where one is stored
(`unsafe.StringData`) can tell `strings.TrimPrefix("aaa", "a")` from
`TrimSuffix`, and is outside what "not infected" covers.
A site the dry run leaves by a panic (an integer division by zero, a nil
dereference in an operand) counts as infecting its weak mutants, since a
variant need not panic; a deferred probe, registered only in the dry run
and only at sites that can panic (a closure with a defer is not inlined),
records it. `spec/` proves in Lean that these rules make "not infected" and
"not reached" sound, that the probes of `&&`/`||` mark every variant whose
value differs, that the variants left out as the same program are, and that
the checks the code leaves out cannot fire (`spec/README.md`). Mutations that
skip evaluation (a constant condition, swapping `&&`/`||`, dropping a call, the
right operand alone, which skips the left one) only use weak mutation when
the skipped code has no calls or receives and cannot panic; otherwise they
always run.

## Identity and reuse

- Mutant key: hash of file, enclosing function, AST path inside the function,
  mutator, the tokens of the code it replaces, and replacement text. No line
  or column. With the original's tokens, a mutant accepted as equivalent is
  another mutant once the code it replaces changes, and is looked at again.
  The replacement text collapses white space, in literals too: mutants of a
  site that show alike (the left and the right operand alone of
  `(s == "a  b") && (s == "a b")`, or of `f() && f()`, two calls) get their
  role in the key under a part no earlier key had (`alike`, `left` or
  `right`), so that neither the key they would share nor a numbered one of
  an earlier version names either (an accepted one is told gone, not moved
  to the other operand), and a role (`Mutant.Role`, "left operand"): the
  text report shows it first (`left operand: f()`), so that a report that
  cuts it still shows them apart, `mutation.json` as the description
  ("left operand alone"), and the agent report as `role`.
- The replacement the reports give (`Mutant.Replacement`, `mutation.json`'s
  and the agent report's) is code where the mutator's is (not
  `(removed)`, a block or a function's values): written over the source
  from the mutant's start to its end, it is the mutant. It keeps the
  original's tokens (the spaces in a literal), puts an operator that binds
  less in parentheses where the context needs them (`a && b && c`: `(a ||
  b) && c`), keeps the line breaks, so that what runs stays on its line and
  so does the code after it (the right operand alone of `at() &&` over two
  lines is `true &&` and the line break before `at()`), and is not cut.
  The text report shows the key's text instead (`Mutant.Display` where it
  differs: white space collapsed, cut at 120 bytes).
- Scope hash: hash of the function's tokens (comments and formatting
  ignored). A semicolon written and a line break that inserts one are the
  same token, and one before `)` or `}` is left out; others count
  (`switch f(); {` is not `switch f() {`).
- Test hash: the test function's tokens (and for an example, what go test
  checks it prints, read as `go/doc` reads it: the output, in order or not,
  or none) with the file it is in (whose imports and build line say what
  the code means), of each test of its name (one in the package and one in
  the external package run as one), plus the package's test support code
  (helpers, `TestMain`, the tests and benchmarks a test file uses by name,
  as a helper or given to `t.Run`, each with its file: all of them if a test
  file has a `//go:linkname`, or any linked package in the module has one in
  its normal files, which can bind a name to one without naming it in code;
  a name a function declares, which hides the package's, is no use), `testdata`, embedded test files, and the whole file if it has a
  compiler directive that binds to code or moves positions, else its
  `//go:build` lines).
- Test fingerprint: the test hash plus the hashes of every function the test
  ran or the binary's initialization ran, the declaration hashes (types,
  constants, variables, the name, receiver and signature of every function
  (what code that enters none of them can tell: a method set, a function
  value's type, one more `init`), the order the package's variables are
  initialized in (which follows the bodies of the functions the initializers
  name, called or not), alone and with its test files as its own test
  binary builds it (a method or a name a test file declares changes what the
  other files refer to: `T{}.Load()`, `len`; where the files do not
  type-check together, the package's files whole), embedded files, and the
  whole file if it has a
  compiler directive no token shows: `//go:embed`, `//line`, ...; what one
  applies to rests on the comments and blank lines around it, so any edit of
  such a file, a comment's too, runs again the tests of every binary that
  links its package; of another file, its `//go:build` lines, which set the
  language version it is compiled with) of the packages in its binary, what
  the binary's tests read while they ran (files outside the temporary
  directories, GOROOT and the module cache, and environment variables, from
  `-test.testlogfile`; per binary, since the log is per process: a file
  opened by its content, a directory by its entries' names and kinds and
  whether it could be read, a special file by its
  kind; one stat'ed by its kind and permissions, and a regular file's
  content, not a directory's times or names, and so a directory changed to;
  a path with `..` as the test named it, which after a link is not what
  Clean names; a log with a line testing does not write is not whole, as
  for go test's cache), the files of the module's
  packages left uninstrumented that the binary links and the files besides
  Go (C, assembly, headers) of every package it links, and the
  versions of the modules the binary links (the files of a package, for a
  module replaced by a directory: it has no version that changes with them;
  a file that is a symbolic link by what it points to). A change in a function
  initialization runs, in what the tests read or in a linked module collects
  every test of the binary again.

The module's packages that a run is only given as dependencies are probed
(entry probes, no mutants), so that a fingerprint hashes the same functions
whichever packages a run is given; packages that cannot be instrumented
(cgo) count by their files, in the binaries that link them. The cache key of
the whole snapshot is only what changes what a mutant does in a test: the Go
version, the platform, the go command's settings that change what a binary
is built into (as `go env` gives them, from its configuration file too:
`GOFLAGS`, `GOARCH` and its level, `GOEXPERIMENT`, `GODEBUG`, cgo's compiler
and flags, and `GOROOT`, which `runtime.GOROOT` gives the tests), the
variables the standard library reads itself, which the test log does not
record (the runtime's `GOGC`, `GOMEMLIMIT`, `GOMAXPROCS`, `GOTRACEBACK`, the
race detector's `GORACE`, the time package's `TZ` and `ZONEINFO`; set
apart from unset), the build tags, `--cache-key`, the
variables of `--worker-env` (left out of what the tests read, since their
values differ by worker; a temporary directory one sets is left out like the
others), `--test-cpu`, `--short`, and the
`module`/`go`/`toolchain`/`godebug` lines
of go.mod, and the go.work go uses (`go env GOWORK` path and content: one above
the module too, none with `GOWORK=off`). The packages given and the instrumentation options
(`--exclude-mutator`, `--arid-callee`, `--mutate-noise`, `--serial-on`) change which mutants there
are, and key the instrumentation of each package. What
the snapshot knows of packages a run was not given is kept for a run on them.

A verdict is reused when the function's hash is unchanged and the
fingerprints of the tests it depends on are unchanged: the killer for a kill
(a test the runtime noted failing before `m.Run()` returned, among those
the run selected; an example, which no record names, only if it fails on
its own with the mutant, else the same covering tests, as for a kill no
test is named for), the covering tests for a survivor (any subset of the tests it survived: fewer
tests kill no more) and the same covering tests for a timeout; the
binary's tests, and no other, when they all decided it (below). A mutant can take its tests
into code the original never runs (a branch it turns), which no fingerprint
hashes: the runtime notes the functions a mutant run enters
(`GOMUTATOR_ENTERED`, written as each is first entered, so that a run that
panics or is killed and the commands the tests run note theirs too; the
entry probe runs before the uninstrumented copy is chosen), and the verdict
keeps the hashes of those beyond what its tests' fingerprints hash (for a
survivor, beyond what every one of its covering tests hashes, as any of them
may be all that is left), to be reused only while they are the same. A run
whose process did not get to create the file is not reused, nor one whose
process could not open or write it (it removes the file), nor one whose
record does not end with the line the process writes as it ends (`end n`
and its line break, n the lines it wrote before: a write that failed, and a
removal that failed after it, leave fewer, or cut the last line). The same
goes for what a mutant run reads (`-test.testlogfile`) beyond what the dry
run saw its binary read; a run with no log to read (`TestMain` removed it)
is not reused, and its binary's dry run runs every time. Tests whose fingerprints
changed get their coverage collected again; the others keep theirs. Because
reuse is checked against the stored fingerprints, a `--since` run can leave
out-of-scope verdicts in the snapshot without them being trusted later.

A run whose inputs (every source, test, embedded and testdata file, what the
tests read, the linked modules, the Go version and the options) hash the
same as the last run, and
whose in-scope verdicts all hold, reports from the snapshot without building
anything. A file's content hash is kept with its size, modification time and
change time, and taken again when one of them differs: setting the
modification time back after an edit changes the change time (not on
Windows, where `syscall` gives none).

Instrumentation is cached per package, keyed by its files, the API (the
declarations without function bodies) of the module packages it depends on,
the versions of the other modules it imports, whether it is only probed, and
the instrumentation options; and, for a package whose tests are run, by its
test files and what they import besides, which the order of its variables
in its own test binary follows.

A newer gomutator keeps a snapshot only if `cacheRev` is the same (it is in
the environment key): any change to the instrumentation, the runtime, the dry
run's records, what a mutant's run records, or the fingerprints starts every
cache over. A second revision once kept the verdicts of mutant runs across
changes to the instrumentation and the dry run; but which changes leave an
old verdict valid is hard to tell (a change to what a run reads or records
leaves the old verdict without what the new one would have seen), and it
kept some that the new version would not have made.

## Execution

Mutants run cheapest first on `-j` workers. Each run selects its tests with
`-test.run` (all tests of the binary when the mutant is reached outside tests)
and `-test.failfast`, which go test does not use: where a run exits 0 though
m.Run() failed (a `TestMain` that exits 0 whatever m.Run() returned), or it
is not known that m.Run() returned 0 (`Unseen`), a test after the failure
could still end go test (a panic, an exit), and the mutant's runs from then
on go without it. Since `-test.run` keeps the declaration order, the tests
are split into processes by the chance of an early kill: the previous killer
alone, then the tests that killed other mutants of the same function (known
from the snapshot or found earlier in this run), then the others cheapest
first in batches that double: a batch takes the next tests while their
dry-run time stays within what the batches before it cost (their tests and
their processes' startup), or within a process's startup, whichever is more
(gomagi runs its tests in batches that double too). A kill by a cheap test
comes after little work, a survivor starts a process per doubling rather than
per test, and tests that cost less than a process's startup (unit tests, or
any behind a `TestMain` that sets a database up) run together. Within a
batch, each binary's tests run in one process, the cheapest binary first (not
in the order of the package names). The text report gives how many processes a run
started. One 40-second
test in a package no longer runs for a mutant that a 0.1-second test kills,
nor do a binary's half-second end-to-end tests, declared first, for a mutant
that a millisecond unit test of another file or binary kills.

A slow test with subtests runs whole, not narrowed down to the subtests that
reach the mutant (`-test.run '^Test$/^(a|b)$'`), which it once was, for a
quick kill: such a run decides nothing. A subtest can fail alone over what
one left out prepares (a `ready` an earlier subtest sets, which a check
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

Each package's test binary is moved to a directory of its own
(`bin/<hash of the import path>/`), so that another package with the same
binary name, built later in the run, cannot replace it.

A run holds an exclusive lock on its cache dir (`lock`, `flock`) from the
start, so a second run on the same cache stops at once instead of
replacing the binaries and the overlay under the first. That includes a run
that a test of the target starts on the module itself under a mutant: on
gomutator itself, a mutant in `discover` that ignores the configured
directory sent an engine test's run to the real module and its default cache,
which rebuilt the binaries mid-run with other mutant numbers, and from then
on most mutants ran with another one active and survived (the self-run fell
from 78 % to 57 %). The run on the cache in use now fails, and so does its test.
The lock is held until the reports are written (`Config.Report`), so that a
run does not replace another's `mutation.json` either; it is taken where
`flock` exists (darwin, dragonfly, freebsd, linux, netbsd, openbsd).

The records of a mutant run that may miss what it read keep the verdict
from being reused (`Blind`): the test log (`-test.testlogfile`) is written
out as `m.Run()` returns, so a run where it did not return (a panic outside
a test's own goroutine, a kill, an `os.Exit` in a test, a fatal error) has
none of it, and the processes the
tests start read outside it (an instrumented one writes a mark into
`GOMUTATOR_ENTERED`). That `m.Run()` returned is not read from the output,
where a test can print `PASS`: `Ran`, which wraps it (the generated
`TestMain`'s too), writes its code into `GOMUTATOR_ENTERED`. A run that
exits with another code was decided by `TestMain`'s code after `m.Run()` (a
leak check, a file it reads): `Blind` too. Such a verdict is decided again at
every run. Reads after `m.Run()` are also logged before `os.Exit` (via
`StartTestLog`/`StopTestLog` on `m`, appended to the startup `GOMUTATOR_TESTLOG`
path without calling `flag.Lookup`); if stopping or appending fails (e.g. a
read-only or removed testlog), the runtime records `NoLogMark` (and `R` in the
dry run) so the earlier prefix is never trusted as whole. A `TestMain` whose
body is not simply setup followed by `os.Exit(m.Run())` runs the whole binary
once per mutant (without `-test.run` or `-test.failfast`, and whole in
incremental dry runs), unconditionally marking `Whole` so every test in the
binary is in the cache key. For non-opaque packages, kill confirmation runs
without `-test.failfast` so tests that fail only when `-test.failfast` is set
are detected dynamically and re-decided without it.

A panic in a test, or in a function literal given to `t.Run`, that nothing
in the test recovered ends go test, and the mutant is decided by those
runs, as go test has it: a cleanup of the test can skip it, which ends the
panic (the test passes, and the binary goes on); `TestMain`'s code after
`m.Run()` does not run; a panic(nil) under `GODEBUG=panicnil=1` fails; a
test binary the tests start exits with code 2. Nothing recovers it, and no
other run is made for it. A deferred `Recover` (only where testing's
runner called the function: a helper's caller can recover its panic) tells
the runtime that a panic left the function, as the runtime calls it
(`PanicMark`; `AbortMark` when a cleanup then skipped the test; `ForeignMark`
when the panicking test belongs to a foreign `testing.RunTests` rather than
`m.Run()`, so it is never attributed to an outer selected test of the same
name; incomplete/blind runs also never adopt stdout test names for non-Example
failures). Such a run
would have no test log, which testing writes out as `m.Run()` returns: the
cleanup the runtime registered first on the top-level test, the last of
the tests' code go test runs before it ends at the panic (the cleanups of
the test that panicked, then its parents', run first), writes it out
(testing's own `StopTestLog`, through the `*testing.M` `TestMain` gets,
`Main`), and lets it go on, appended to its file (`DyingMark`). `DyingMark`
is written only when `singlePanic()` confirms a single active panic (not a
panic chain), the panic value has no user-defined `Error` or `String` method,
no cleanup panic is in flight (`inCleanupPanic`), no unseen `m.Run()` occurred
(`UnseenMark`), no other watched test is active (`watchingCount == 0`), and
no background goroutine exists anywhere in the process (`mainG == 1` and
`runtime.NumGoroutine() <= 2 + depth`). Even then, because Go cannot prove
that no pending `time.AfterFunc` timer, finalizer/cleanup, or other callback
will execute and read files between `DyingMark` and OS process termination,
the engine marks panic-terminated runs `Blind = true` (reporting the current
run's `Killed` verdict and `KilledBy` accurately without reusing it across
runs). A panic outside
these functions (a goroutine's, a helper's that nothing recovered, a
cleanup's), one a parent's cleanup ends otherwise (it skips, it exits),
and one in a binary whose `TestMain` the runtime cannot take the test log
from keep `Blind`. Neither the dry run nor the processes the tests start
note anything of it.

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
(at least a million times), which stops infinite loops at once; not in the
processes the tests start, whose hits the dry run does not count. On timeout
the whole process group is killed.

A run that fails is run once more, and only a failure that happens again
kills the mutant: a flaky test, a port or a database connection another
worker holds, or a TestMain that could not set up would otherwise count as a
kill, and the verdict would be cached. A failure that passes the second time
is reported as a warning naming the tests that failed. When no test failed either time (the binary failed
on its own), the same tests run without the mutant; if they fail too, the
environment broke after the dry run, and the run stops instead of killing
every mutant. A test that failed is also run alone without the mutant, once
per test and run (the same run tells whether the uninstrumented copies broke
it); if it fails there too, leaving out the tests that do not reach the
mutant broke it (an earlier test prepares what it uses), and all the
binary's tests, which passed the dry run, decide the mutant. When it passes
alone but more tests ran, the selected tests up to it run without the
mutant too (once per selection and run): one of them can leave behind what
it trips on, which a test between them that the selection left out undoes.

`--serial` packages never run two mutants at once (tests that share a fixed
database name); `GOMUTATOR_WORKER` names the worker for tests that can use
per-worker resources instead. A worker takes, among the next few mutants,
the cheapest whose serial binaries are free, so that it does not wait on a
lock while other mutants could run.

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
