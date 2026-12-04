# gomutator in Lean

A Lean 4 model of what gomutator relies on to give a verdict without running
everything: mutation switching, deciding from the dry run, choosing and
ordering tests, reusing verdicts, `--since`, and the score. Core Lean only (no
Mathlib); every theorem is proved, with no `sorry`.

```sh
cd spec
lake build                                         # with elan (lean-toolchain)
mise x github:leanprover/lean4@4.36.0 -- lake build # with mise
```

## What is proved, and where it lives in the Go code

| file | theorem | Go |
|---|---|---|
| `Switching` | `instr_none`, `instr_some`, `instr_outside`: with no mutant active the instrumented code is the source; with local index `b + j` active it is mutant `j` | `instrument.Instrument`, `File.V` |
| `Switching` | `stale_local_index`: a local index only names a mutant in the instrumentation it came from | `disableFailingSites`, `runJobs` |
| `Weak` | `exec_of_not_infects`: a mutant the run does not infect leaves the run as it is (final store and timeout) | dry run `I`, "not infected" |
| `Weak` | `exec_of_not_reaches`: the same for a mutant the run does not reach | `NoCoverage` |
| `Weak` | `verdict_on_infecting_tests`: running only the tests that infect (reach) a mutant gives the verdict of running all tests | `cands` in `execute` |
| `Weak` | `negative_zero`: the premise `same x y → x = y` is needed; IEEE `==` breaks it | dry-run `!=` on floats; `observable` (integers, strings, booleans only, through a type parameter's type set, constraints in a union included; a union with one that restricts nothing, `any`, is any type; the intersection by terms, `A \| ~int; B \| ~int` is `~int`, with `comparable` only the strictly comparable terms, `comparable; ~int \| ~[]byte` is `~int` (`~[1]E` is one when `E`'s type set is), and an alias `type U = T` is `T`; `TestTypeSetsAsGoTypes` checks it against go/types, `comparable`, terms not (strictly) comparable and terms of another type parameter included) |
| `Panic` | `PExpr.eval_of_not_infects`: the same with operators that panic, when a panic on one side only counts as infection | `panicGuard` in `render.go` |
| `Panic` | `div_by_zero`: comparing only when the original succeeds misses `a / b -> a * b` at `b = 0` | (fixed) |
| `Verdict` | `runPlan_survived`, `verdict_independent_of_plan`: a mutant survives exactly when all its tests pass, however the runs are split and ordered | `runJob`, `-test.failfast` |
| `Verdict` | `narrowed_survivor_passed_whole`, `narrowed_detects`: narrowing to subtests never makes a survivor; the other way, a narrowed run's kill is not one of the whole test (a subtest fails alone over what one left out prepares), which the model does not exclude: `runTests` does not narrow | (none: every test runs whole) |
| `Verdict` | `plan_perm`: the plan runs each covering test exactly once | `plan` |
| `Selection` | `selection_preserves_verdict`, `optimized_plan_preserves_verdict`: under order independence, infecting-candidate inclusion, and `ProcOk`, an optimized plan survives iff the whole suite survives | `classify`, `execute`, `plan` |
| `Selection` | `order_dependent_no_procOk`, `order_dependent_split_mismatch`: shared mutable state across test execution order breaks `ProcOk` and causes split runs to disagree with whole-suite execution | `hasPkgVar`, `sharedState` |
| `Cache` | `reuse_sound`: a reused verdict is the verdict a run would give now, if the hashes are `Adequate` | `reusable` |
| `Cache` | `step_inconsistent`: `execute` keeps an out-of-scope `NoCoverage` that coverage no longer supports, which the shortcut then reports | `execute`, `cachedVerdicts` |
| `Cache` | `stepFixed_consistent`: keeping only run verdicts out of scope keeps the snapshot consistent | (fix) |
| `Entered` | `survivor_reuse_sound`: a survivor reused by any of its covering tests that are left is right, when what its runs entered or read beyond the fingerprints is kept against what every covering test hashes | `beyond`, `reusable` |
| `Entered` | `union_unsound`: against what any covering test hashes, it is not (a test that hashed it is gone) | (fixed) |
| `Entered` | `adequate_of_superset`, `survivor_reuse_sound_of_superset`: keeping more than the runs entered or read keeps that so (a job keeps what all its runs entered and read: the run, its confirmation, a retry) | `runMutant` (`j.entered`, `j.reads`) |
| `CacheInputs` | `modulesKey_perm`, `collector_sound`, `drop_forTest_unsound`, `drop_mainMod_forTest_unsound`: Go's two-table collector (`ownPkgHashes` + `buildModOf` + `modulesKey`) captures every linked mutable dependency across external/vendor, plain own-module, and own-module / `testdata` / `go.work` `ForTest` variants | `readPackages`, `hashLocalDeps`, `modulesHash` |
| `CacheInputs` | `prune`, `ownPkgHashes_prune`, `buildModOf_prune`, `dotTest_not_unique`: an import path names one row of `go list -deps -test` only among the rows without the test mains go generates (a package in a directory named `a.test` has the path of the main of `m/a`'s tests), which is what `collector_sound` now takes (`huniq2`); leaving the generated mains out changes neither table. `isTestBin` is the generated main itself, not a path that ends in `.test`: telling them apart is Go's | `readPackages`, `listPkg.main` |
| `CacheInputs` | `matching_row`, `links_not_in_the_tables`: the row of the other side that `collector_sound` compares with is found from the binary's links and its rows' shapes (import path, base, main module, `ForTest`, mutable), given as premises; the two tables alone do not hold the links (the same rows and sources with `m/a` linked, then `m/b`) | `readPackages`, `binModules`, the tests' fingerprints |
| `CacheInputs` | `worker_uniform_of_not_depends`, `goflags_reuse_sound`, `later_fixed_override_reusable`, `jobs1_to_jobs2_unsound_without_target_check`, `skip_worker_goflags_unsound`: effective quoted worker `GOFLAGS` across `Fin jobs` is preserved on reuse, respecting final `--worker-env` overrides and rejecting `-j 1` to `-j 2` `{worker}` reuse. `name_comparison_decides_override`: which `--worker-env` entry is `GOFLAGS` is by the system's comparison of names (`GoFlagsEnv.isGoFlags`: as written, or with the case folded on Windows, where a later `goflags={worker}` overrides `GOFLAGS`) | `testLogReads`, `readHash`, `lastWorkerGoFlags`, `envNameEqual`, `effectiveGoFlags` |
| `InitOrder` | `front_kept`, `late_changes`: variables that wait for nothing and are declared before all the others leave the others' order of initialization as it is (declared after them, a later variable goes first): the instrumented files' variables, which need no code, in a file of their own that is the package's first in every build, and the call of `Sys` in the file that follows it (for `package main`, no package-level file variables are emitted at all—each file obtains its state lazily via `rt.FileFor`—trivially preserving `InitOrder` even under single-file `go run main.go`). `free` asks that the expressions added name nothing the package declares: the call names only what the runtime and package `syscall` export (`TestGeneratedNamesNoUniverse`; a test file that declares a name the instrumentation may add leaves the package as it is, and one the package's code uses leaves the declarations that use it, `hiddenNames`) | `instrument.Instrument`, `declsName` (`TestDeclsName`), `sysName`, `TestInitOrderKept` (the type checker's order), `TestChildBuildsForAnotherSystem`, `TestSysOnEverySystem` |
| `InitOrder` | `edge_kept`, `sys_kept`, `conditional_changes`, `sure_fixed_reach`, `sys_kept_fixed`, `external_modfile_changes`, `added_kept`, `host_between`, `host_kept`, `between_changes`: the linker's order of the packages (the least name of an init task among those whose imports are done) is kept by an import of a package the importer waits for already (`syscall` for `Sys` via an unconditional file chain restricted to `syscall`, stdlib, and same-module packages `sys_kept_fixed` across every build configuration — a conditional-only chain breaks order in another tag, `conditional_changes`, and an external module redirected by `-modfile` breaks unrestricted `Sure`, `external_modfile_changes`; `os` and `testing` for the added `TestMain`, the packages of the types named), by packages none of the program's waits for (a new external test package and the host), and by the host imported by a test package that exists (the external one, or the package as its tests build it), which imports all the host does, where no package left is between the importer and the host (`host_kept`: the host is before its importer); a package between them goes before the importer, which it followed (`between_changes`). The numbers of the model are the names of the init tasks, not the import paths (the dot of a last element is `%2e`). The runtime's package has nothing to initialize, nor do its imports: it is no package of that order (`TestNoInitTask`, `TestImports`) | `alwaysSys` (`syschain.go`), `placeHost`, `pickHost`, `linkPrefix` (`TestLinkPrefix`: the toolchain's symbols), `instrumentTests` (`testMainPackage`), `rtsrc.HostImports`, `TestPickHost` (a simulation of the linker over random programs), `TestHostPlaces`, `TestHostNotAdded`, `TestHostKeepsOrder`, `TestInitOrderOfBinaries` (the runtime's trace of real binaries) |
| `Score` | `score_eq_reach_mul_strength`, `detected_le_reached`, `reached_le_valid` | `report.Count` |
| `Score` | `passes_iff`, `passes_exact`: `--min-score` compares the exact ratio with the decimal written (`64.4` with 161 of 250) | `gate`, `percent` (the decimal as written, a `big.Rat`) |
| `Diff` | `touches_iff`, `added_line_touches`: a mutant is in scope exactly when one of its lines changed; the hunks have no context (`-U0 --inter-hunk-context=0`) and count the file's own lines (`--no-textconv`, `--text`; a changed file whose clean filter driver is configured, which can change the lines git compares, a renamed or copied one, which can change the build with no hunk, and a link, whose hunk is the name it holds, when it, a link on its way (a directory link too) or the file it ends at, as the system resolves them (a `..` after a link goes up from where it leads), changed or one is not tracked, are changed all over; the names git is asked about are spelled as on disk, which on macOS a link can spell otherwise by case or by how an accented letter is composed); git runs without the variables that change what its pathspecs match or the lines of context (`GIT_LITERAL_PATHSPECS`, `GIT_GLOB_PATHSPECS`, `GIT_NOGLOB_PATHSPECS`, `GIT_ICASE_PATHSPECS`, `GIT_DIFF_OPTS`) | `gitdiff.Parse`, `Changes.Touches` |
| `Logical` | `probes_complete`: the `inner` and `outer` probes of `&&`/`\|\|` mark every variant (swap, left alone, right alone) whose value differs | `render.go`, `skLogical` |
| `Logical` | `right_drops_left`: the right operand alone also leaves the left one's side effect out: weak only when it has none | `collect.go`, logical site |
| `Equivalent` | `logical_same`, `and_zero_assign`, `mul_zero_assign`, `zero_then_assign`, `empty_then_concat`, `lit_zero_elements`, `trim_empty_affix`, `trim_empty_cutset`: the variants not made compute what the original does (`a && a`; `x &= 0`, `x *= 0`; `x += y` after `var x int`; `S{X: 0}`; `TrimPrefix(s, "")`), under the premises the Go code checks: the same tokens (semicolons too, but one before `)` or `}`: `switch f(); {}` is not `switch f() {}`) and no call or receive (two calls written alike are apart, which a callee sees: `runtime.Caller`), and for the whole site no panic either (for the right operand alone, none on another line: where a panic is, a recover can read); a right side without side effects, nor later initializers of the declaration that have any; an element the zero value of its field's type, not an interface's (a type parameter, or an alias of one, that takes the constant or `nil` written there has no interface in its type set: `T any` and `T comparable`, which can be an interface, take neither) | `collect.go` (`same`, `zeroBefore`, `zeroElements`), `callSite` |
| `Equivalent` | `float_zero_then_add`, `slice_zero_elements`, `iface_zero_element`, `zero_then_assign_effect`, `logical_same_cond`: why not for floats (`+0 + -0`), slices (a length), a field of an interface type (a boxed 0 is not `nil`), a right side that writes the variable (`zero_then_assign_needs_no_effect`), and not the condition `a && a` set to a constant | |
| `Impossible` | `window_take`: taking a job by moving the window before it is the queue without it | `take` in `runJobs` |
| `Impossible` | `apply_no_overlap`: insertions in order, none inside a replaced range, need no check for one; the premise `Ordered` starts at the end of the package clause, and every insertion is in a declaration after it (`os.Exit` is wrapped at its calls only: a package named `Exit` is no value) | `InstrumentTestFile` |
| `Impossible` | `nameableSeen_eq`: a set of the types seen changes nothing in walking a type | `nameable` |
| `Impossible` | `seen_lt_three`, `errLoop_lt_three`: FnValue's `add` is never called with three variants already (three candidates at most; with an error last, the loop stops at two) | `fnValue` |

## Assumptions

The model makes these assumptions explicit. The Go code has to make them true.

- **The dry run's comparison is observational** (`hsame` in `Weak`). The dry
  run calls a mutant infected when the variant's value is `!=` the
  original's. If `!=` calls two values equal that a test can tell apart, a
  mutant reported "not infected" can be killed. Go floats are such a case:
  `-0.0 == 0.0`. So is a string to a test that looks at where it is stored
  (`unsafe.StringData`): `TrimPrefix("aaa", "a")` and `TrimSuffix` are equal
  strings from different places; the model takes tests to look at a string's
  content only.
- **A panic on one side is a difference** (`Panic`). When the original
  panics at a site and a variant does not (an integer division by zero), or
  the other way round, the mutant is infected.
- **The hashes are adequate** (`Adequate` in `Cache`). A test's outcome
  against a mutant depends only on the mutant's function and on what the
  test's fingerprint hashes: the test (an example with its expected output,
  read as `go/doc` reads it) with the file it is in, every test of its name
  (the package's and the external package's, which go test runs as one),
  its support code (with the tests and benchmarks the test files call by
  name, or any a `//go:linkname` can bind, each with its file) and
  testdata, the
  functions it ran, and the declarations of its binary's packages (of a
  function its name, receiver and signature, not its body; the order the
  package's variables are initialized in, which follows the bodies of the
  functions the initializers name) with
  the whole of a file with a compiler directive (`//go:embed`, `//line`,
  ...: what one applies to rests on the comments and blank lines around it)
  and the `//go:build` lines of the others (the language version a file is
  compiled with: `go1.21` shares a loop variable among the iterations).
  Where code is, which a test can see (`runtime.Caller`), is
  in no hash: a verdict that depends on it is outside the model. A file's
  hash is its content's, taken again when its size, modification time or
  change time differ (an edit whose modification time is set back changes
  the change time; Windows has none). A mutant
  can take a test into functions the original never runs; the hashes of those
  its runs entered are kept with the verdict (`MutantState.Entered`) and
  checked with the fingerprints, which `Cache` folds into `fp` and `Entered`
  makes explicit. The runtime writes a function as it enters it, so a run that
  panics or is killed and the commands the tests run note theirs too; a run
  whose runtime did not start notes none, and one that cannot open or write
  the record removes it; as it ends it writes how many lines it wrote, with
  its line break, so that a record a write left short or cut, which it could
  not remove, does not pass for whole (`Blind`): its verdict is not reused.
  A process the tests started that cannot write its mark nor remove the
  record (a test that took away gomutator's write access to its cache) is
  outside the model. What a mutant's run reads (`-test.testlogfile`) beyond what the dry
  run saw its binary read is kept the same way (`MutantState.Reads`). The
  test log is written out as `m.Run()` returns, and holds nothing of what
  the processes the tests start read: a run that ended before (a panic, a
  kill, an `os.Exit` in a test; the runtime notes `m.Run()`'s return and
  its code in the record, whatever the tests print), that started an
  instrumented process, or whose exit code `TestMain`'s code after `m.Run()`
  changed (what it read is past the log) may miss reads, and keeps `Blind`
  too, as does one that called `m.Run()` twice (the log holds the first
  call's reads; such a binary's dry run runs every time, as with `Children`),
  or whose test files may call it where they do not show the call (`Run`
  taken as a value, a `*testing.M` in an interface or a struct, copied, or
  given to a helper of another file or package, or `testing.MainStart`/`Main`
  in a linked non-test file: the instrumentation adds a call of `Unseen`, and
  the record gets `UnseenMark` immediately so even a panic path keeps `Blind`;
  at runtime `noteRoot` also detects any unseen second `runTests`/`runFuzzTests`
  root),
  and one that left no log to read, or one cut short (`TestMain` removed or
  cut it: the log must start with testing's header and end with a line
  break, and each line be an operation testing writes and a name, as go
  test's own cache takes it; the same for its dry run; a log cut back to
  whole lines is outside the model). Reads in `TestMain` after `m.Run()`
  returns are captured into the fixed startup `GOMUTATOR_TESTLOG` path before
  `os.Exit` (via `StartTestLog`/`StopTestLog` on `m`, never calling
  `flag.Lookup`); any failure to stop or append marks `NoLogMark` (and `R` in
  the dry run) so an incomplete earlier prefix is never trusted as whole. A
  run that ended at the panic of a test, or of a literal given to `t.Run`,
  which no cleanup of it skipped (the runtime notes both), is the exception:
  the runtime writes the test log out as the top-level test's last cleanup
  runs (`DyingMark`), only when `singlePanic()` confirms a single active panic
  (no panic chain), the panic value has no user-defined `Error`/`String`
  method, no cleanup panic is in flight (`inCleanupPanic`), no `UnseenMark`
  was recorded, no other watched test is active, and no background goroutine
  exists (`mainG == 1` and `runtime.NumGoroutine() <= 2 + depth`). Even with
  `DyingMark`, because a pending `time.AfterFunc` timer or finalizer/cleanup
  can still run and read inputs before OS process exit, the engine marks
  panic-terminated runs `Blind = true` (attributing the current kill accurately
  without caching it for reuse). Which tests
  and subtests of a mutant's run failed, the runtime notes as each ends (its
  cleanup, `t.Failed()`), not read from the output: a test, or `TestMain`, can
  print the results of a test binary it runs; only those noted before `m.Run()`
  returned, of the tests the run selected and rooted in `m.Run()` rather than
  a foreign `testing.RunTests` (`ForeignMark`, distinguished by root
  `importPath`). An example's failure no record names
  (testing decides it from what the example printed, once it returns):
  where no test failed, an example the output names is the killer only if
  it is the unique failing example candidate that fails on its own with the
  mutant, passes on its own without the mutant, and is confirmed in the group
  sequence (its predecessors pass with the mutant while predecessors+candidate
  fail with the mutant), else the kill is named for no test (and all binary
  tests run if a candidate failed alone without the mutant).
  A run that ended at a test's panic failed that test (`PanicMark`), if it
  is one of the run's (not one a test ran itself with `testing.RunTests`),
  and in records no write left cut short (a line without its line break
  counts for nothing). Elsewhere, where the record is not whole, non-Example
  stdout names are not adopted (only runtime-recorded failures or verified
  examples stand in; the verdict is not reused anyway). The dry run runs
  without `-test.v`, as the mutant runs and a plain `go test` do
  (`testing.Verbose()` is the same in all), takes how long each test ran from
  the host's records, and of its output only the names of the binary's tests
  that failed, for the error of a failing baseline. What a worker's tests read under
  the temporary directories that worker's processes get counts for no other
  worker; a path with `..` is kept as the test named it, whatever it leads
  to as the log is read (a link can point elsewhere later, the file be made);
  a directory a test changed to counts as a stat of it, as go test's cache
  takes it.
  What a stat sees of a file is its kind and permissions and, for a regular
  file, its content; of a directory its kind and permissions only, not its
  times nor its entries (an editor's save changes those, and resolving a
  link stats the directories above the module); of a link, what it leads
  to, or why that cannot be looked at (missing, a directory that cannot be
  searched, a loop), as of a path that cannot be. What `TestMain` reads
  before `m.Run()` (the log starts in `m.Run()`), the times of files and
  directories, where a link points
  (`os.Readlink`), what the standard library reads outside the test log
  beyond the key's variables (the time package's zone files, Windows APIs,
  C code), and what a test reads besides (services,
  processes it does not start, uninstrumented processes it starts) are
  outside the model; `--cache-key` brings them in. What os.ReadDir sees of
  a directory a test opened is hashed: the names, their kinds, and whether
  it could be read. The code of the module's
  packages left uninstrumented (cgo, a file name with a line break) is
  hashed by file into the fingerprints of the tests that link them, their
  own tests too; so are the files besides Go that any package's build
  compiles or links (`go list`'s C, assembly, header, SWIG and .syso
  files), which no function's hash covers. A header outside the package's
  directory (`#include "../x.h"`) is outside the model.
- **The checks left out cannot fire** (`Impossible`), and some rest on Go
  itself rather than on the model: a selector's package name is never `""`,
  `_` or `.`; a function declaration always has a parameter list; `fmt.Fprint*`
  always has its writer; a type refers to itself only through a name. In
  `callSite`: none of the functions swapped or left out, nor `min` and `max`,
  is variadic, so their calls have no `...`; each takes one argument at
  least, and each function left out one or two; `min` and `max` are predeclared (Go 1.21), so looking one
  up finds it or a declaration that hides it; and a qualified function's
  package is the one its package name imports. In `fnValue` and
  `setReaders`: a function declaration's name defines a function, and each
  name of a var declaration a variable (`_` too); a function whose one
  return is a constant has one result; the zero value of an error is `nil`.
  In `finalize`: an operand of `&&` or `||` has the type of the result (an
  untyped one takes it); an untyped operand of a shift is a constant
  (`untypedShift`); the only site inside an operand that could be written
  inline (a constant, a variable, a field of one) is the literal it is, which
  no operand drops, so the order of the sites does not matter; the left side
  of an assignment is no constant. In `expr`: `%` and the bitwise operators
  take integers only, a float division does not panic, and every call and
  receive is among what may panic (`panicFree`). Of returns (`errorReturn`, `besideError`,
  `notNilError`): a return is inside a function and never a simple
  statement; a result written out stands beside one for each of the
  function's results (only `return f()` has fewer, a call); no function of
  the universe returns an error, and the universe has no variables. In
  `code`: a string token of Go source unquotes. In
  `loopControl`: a goto has a label and a fallthrough is in a switch, so an
  unlabeled branch that reaches a loop is a break or continue; a function's
  final statement terminates, so a loop there is a for without a condition.
- **The engine leaves out checks its own construction rules out**, and some
  rest on Go: a package the engine mutates is of the main module, so it has
  one (`allErrors`); every instrumented file has its overlay file
  (`overlaysExist`); a package instrumented again has a result for every
  file, and a compiler error at a site names one not disabled (disabled
  sites are left out of the output: `disableFailingSites`), and the files
  the overlay replaces stay the same; `--no-cache` starts from an empty
  snapshot, where every binary is stale (`affectedTests`); a selection's
  first tests are among the run's, so a lock they need is held
  (`runMutant`); `filepath.Abs("")` is the working directory, and `Rel` of
  two absolute paths does not fail (`discover`, `writeCache`); hit counts of
  zero and absent are the same (`keepCoverage`); the entry probes of a file
  are numbered as its scopes are made, one each, so every probe in range
  names a scope (`readEntered`); where the change time is read, what
  `os.Stat` returns holds a `*syscall.Stat_t` (`changeTime`).
- **The reports and the command line leave out checks that rest on Go**: a
  mutant's text comes from source, which is UTF-8, so cutting it backs up at
  most three bytes to a character (`cut`); the `mutation.json` report holds
  strings and integers, which `json.Marshal` does not fail on, and a report
  directory that cannot be made fails the write into it (`MTE`); a `--shard`
  that `Sscanf` cannot read does not print back the same (`parseArgs`).

## Agreed contract and responsibility boundary

The guarantees in `Selection.lean` (connecting `Weak.lean` and `Verdict.lean`)
separate three responsibilities explicitly:

1. **User contract (order independence)**: under both the original program and
   any active mutant, each test's pass/fail outcome does not depend on which
   other tests ran before it or share its process. When tests share mutable
   state across execution order, `Selection.order_dependent_no_procOk` and
   `Selection.order_dependent_split_mismatch` prove that `ProcOk` fails and
   splitting can disagree with whole-suite execution.
2. **Engine guarantees (candidate inclusion & cache soundness)**:
   - Every test that infects the mutant in the dry run is included in the
     scheduled plan (`Selection.selection_preserves_verdict`,
     `Selection.optimized_plan_preserves_verdict`), whether narrowed via
     `Verdict.plan` or conservatively widened to the whole binary.
   - Cached verdicts are reused only when all tracked inputs (including
     `ForTest` test-only mutable dependencies and effective worker `GOFLAGS`,
     proved in `CacheInputs.lean`) still match (`Cache.reuse_sound`,
     `Entered.survivor_reuse_sound`, `CacheInputs.collector_sound`,
     `CacheInputs.matching_row`, `CacheInputs.modulesKey_perm`,
     `CacheInputs.worker_uniform_of_not_depends`,
     `CacheInputs.goflags_reuse_sound`).
3. **Agreed observation & launch-condition equivalence**: the promised
   agreement is survival vs. detection (`runPlan proc planned = .survived ↔
   runPlan proc [ts] = .survived`, not killer identity or `Killed` vs.
   `Timeout`). Launch-condition equivalence (`ProcOk`, i.e., `-test.run`,
   `-test.failfast`, and `TestMain` do not alter an individual test's pass/fail
   outcome) is a separate premise from order independence.

## What is not modeled

- A `TestMain` that exits otherwise than with `m.Run()`'s code, where a
  process can pass with a test that failed (`Verdict.ProcOk` does not
  hold): a mutant run whose `m.Run()` failed, or is not known to have
  returned 0 once, and that exited 0 is run again, and so are its runs from
  then on, without `-test.failfast`, as go test runs it (a later test's
  panic or exit still ends it), and the process's exit decides.

- Go's type checking of the generated code: that every site compiles (sites
  that do not are left out as `CompileError`).
- Attribution of hits to the running tests in the runtime (`rt.go`), which
  the dry run's coverage depends on. The model assumes the coverage of each
  test is exact, and that a test reaches in the dry run what it reaches in
  a mutant run: the dry run starts the binary with `-test.parallel=1` where
  the mutant runs have the user's value, so a binary whose tests may read
  the flags (`readsFlags`: a test file, or a linked package outside the
  standard library, imports `flag` or names `os.Args`) has its dry run with
  the user's value too, and its hits count for every test running at the
  time (a superset: `Selection`'s `hcov` holds). Where the engine knows it is not, it does not decide from
  it: the records of a binary whose `TestMain` ends without reaching the
  runtime's final write (an `os.Exit` in a test file, or its return: a
  helper elsewhere calls `os.Exit`, or a test or example recovered an
  `os.Exit(0)` and m.Run() was called outside the test files, or an
  `os.Exit` taken as a value; or an
  `os.Exit` in a test file after an `m.Run()` the test files do not show: a
  struct field, an interface, a helper of another package, which leaves the
  last example running; but not a return from `TestMain` that the tests'
  code called as a function, which writes nothing) stop where
  they were last written (`Partial`), so the mutants its tests link are run.
  Nor does it carry over the coverage of a binary whose tests started
  instrumented processes, or whose `TestMain` called `m.Run()` twice or may
  call it unseen (`Children`): what those read, or the second call, which
  can change what they reach, is not in the test log; its dry run runs every
  time.
- Carrying a test's coverage over to the next run when its functions'
  hashes are unchanged. This needs the set of mutants in those functions to be
  unchanged too, which the token hash does not see (a removed
  `gomutator:ignore` comment).
- A kill no test is named for (the binary failed outside its tests: in
  `init`, `TestMain`, or a crash) and a timeout, which are reused only while
  the same tests cover the mutant with the same fingerprints (`reusable`):
  the model's outcomes are per test, and `reuse_sound` covers a named kill
  and a survivor.
- Timeouts beyond fuel running out, the hit limit (which the processes the
  tests start run without: the dry run does not count their hits), retries,
  and `--serial`.
- Another process replacing the test binaries or the overlay during a run:
  where `flock` exists (darwin, dragonfly, freebsd, linux, netbsd, openbsd),
  a run holds a lock on its cache, and a second run on it (one that a test
  starts on the module itself under a mutant included) stops; elsewhere the
  cache must not be shared.
- Tests that depend on one another (one prepares what another uses): outside
  the order-independence contract (`Selection.order_dependent_no_procOk`). The
  engine checks that the tests it selected, up to the one that failed, pass
  without the mutant, and else lets all the binary's tests decide; such a
  verdict records the whole package in `MutantState.WholePkgs` and is reused
  only while its tests remain unchanged.
- Confirming a failure by running again (a flaky test), and the records of
  processes the tests start: both only make the outcomes `fails` and the
  coverage `cov` that the model takes as given closer to the truth.
- What a test reads besides the module's files and the linked modules: part
  of the fingerprint, which `Adequate` takes as given.
- That the engine's keys hold what a binary links and the shapes of the rows
  it links (`CacheInputs.matching_row` takes both as premises: the two tables
  do not hold them, `CacheInputs.links_not_in_the_tables`), and that a row of
  `go list` is known to be a generated test main otherwise than by its path
  ending in `.test` (`CacheInputs.dotTest_not_unique`: the model's
  `isTestBin` is the generated main itself). `CacheInputs.ownPkgHashes`
  compares a package of the module by its whole directory, and the engine
  by the functions a verdict's runs entered and the package's other
  declarations (`Entered`): that these stand for the directory is part of
  `Adequate`, not derived.
- The uninstrumented copies (twins) that run in place of a function without
  the active mutant: the copy adds a stack frame and has another name, which
  a test can see (`runtime.Caller`, a logger's source position). A function
  has none when a reader of the stack of its package, or a function value
  (including `range` over a function iterator)
  or interface method it calls (which may hold any reader), sees it, or
  calls one that does (`framesSeen`); only a function of another package
  called by its name can see a copy, and a kill is confirmed by running the
  killer again without the copies (which does not catch what the copy
  changes only with the mutant). Whether a function has a copy is in its
  scope's hash, so no verdict of a run that entered it is reused across a
  change of it.
