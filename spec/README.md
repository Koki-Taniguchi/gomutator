# gomutator in Lean

A Lean 4 model of what gomutator relies on to give a verdict without running
everything: mutation switching, deciding from the dry run, choosing and
ordering tests, reusing verdicts, `--since`, and the score.

```sh
cd spec
lake build --wfail                                         # with elan (lean-toolchain)
mise x github:leanprover/lean4@4.36.0 -- lake build --wfail # with mise
```

## What is proved, and where it lives in the Go code

| file | theorems | Go |
|---|---|---|
| `Switching` | `instr_none`, `instr_some`, `instr_outside`, `stale_local_index` | `instrument.Instrument`, `File.V`, `disableFailingSites`, `runJobs` |
| `Weak` | `exec_of_not_infects`, `exec_of_not_reaches`, `verdict_on_infecting_tests`, `negative_zero` | `I`, `NoCoverage`, `cands`, `classify`, `observable`, `TestTypeSetsAsGoTypes` |
| `Panic` | `PExpr.eval_of_not_infects`, `div_by_zero` | `panicGuard` |
| `Verdict` | `runPlan_survived`, `verdict_independent_of_plan`, `narrowed_survivor_passed_whole`, `narrowed_detects`, `plan_perm` | `runJob`, `runTests`, `plan` |
| `Selection` | `selection_preserves_verdict`, `optimized_plan_preserves_verdict`, `order_dependent_no_procOk`, `order_dependent_split_mismatch` | `classify`, `execute`, `plan`, `hasPkgVar`, `sharedState` |
| `Cache` | `reuse_sound`, `step_inconsistent`, `stepFixed_consistent` | `reusable`, `execute`, `NoCoverage`, `cachedVerdicts` |
| `Entered` | `survivor_reuse_sound`, `union_unsound`, `adequate_of_superset`, `survivor_reuse_sound_of_superset` | `beyond`, `reusable`, `runMutant`, `j.entered`, `j.reads` |
| `CacheInputs` | `modulesKey_perm`, `collector_sound`, `drop_forTest_unsound`, `drop_mainMod_forTest_unsound`, `prune`, `ownPkgHashes_prune`, `buildModOf_prune`, `dotTest_not_unique`, `matching_row`, `links_not_in_the_tables`, `worker_uniform_of_not_depends`, `goflags_reuse_sound`, `later_fixed_override_reusable`, `jobs1_to_jobs2_unsound_without_target_check`, `skip_worker_goflags_unsound`, `name_comparison_decides_override` | `readPackages`, `hashLocalDeps`, `modulesHash`, `listPkg.main`, `binModules`, `testLogReads`, `readHash`, `lastWorkerGoFlags`, `envNameEqual`, `effectiveGoFlags` |
| `InitOrder` | `front_kept`, `late_changes`, `edge_kept`, `sys_kept`, `conditional_changes`, `sure_fixed_reach`, `sys_kept_fixed`, `external_modfile_changes`, `added_kept`, `host_between`, `host_kept`, `between_changes` | `instrument.Instrument`, `declsName`, `TestDeclsName`, `sysName`, `TestInitOrderKept`, `TestChildBuildsForAnotherSystem`, `TestSysOnEverySystem`, `Sys`, `rt.FileFor`, `TestGeneratedNamesNoUniverse`, `alwaysSys`, `placeHost`, `pickHost`, `linkPrefix`, `TestLinkPrefix`, `instrumentTests`, `testMainPackage`, `rtsrc.HostImports`, `TestPickHost`, `TestHostPlaces`, `TestHostNotAdded`, `TestHostKeepsOrder`, `TestInitOrderOfBinaries`, `TestNoInitTask`, `TestImports` |
| `Score` | `score_eq_reach_mul_strength`, `detected_le_reached`, `reached_le_valid`, `passes_iff`, `passes_exact` | `report.Count`, `gate`, `percent` |
| `Diff` | `touches_iff`, `added_line_touches` | `gitdiff.Parse`, `Changes.Touches` |
| `Logical` | `probes_complete`, `right_drops_left` | `skLogical`, `inner`, `outer` |
| `Equivalent` | `logical_same`, `and_zero_assign`, `mul_zero_assign`, `zero_then_assign`, `empty_then_concat`, `lit_zero_elements`, `trim_empty_affix`, `trim_empty_cutset`, `index_any_empty`, `float_zero_then_add`, `slice_zero_elements`, `iface_zero_element`, `zero_then_assign_effect`, `logical_same_cond`, `zero_then_assign_needs_no_effect` | `same`, `zeroBefore`, `zeroElements`, `callSite`, `emptyArg`, `TestCallTablesSameProgram` |
| `Impossible` | `window_take`, `apply_no_overlap`, `nameableSeen_eq`, `seen_lt_three`, `errLoop_lt_three` | `take`, `runJobs`, `InstrumentTestFile`, `nameable`, `fnValue`, `add` |

## Assumptions

The model makes these assumptions explicit. The Go code has to make them true.

- **The dry run's comparison is observational** (`hsame` in `Weak`). The dry
  run calls a mutant infected when the variant's value is `!=` the
  original's. If `!=` calls two values equal that a test can tell apart, a
  mutant reported "not infected" can be killed. A string is such a case to a
  test that looks at where it is stored (`unsafe.StringData`):
  `TrimPrefix("aaa", "a")` and `TrimSuffix` are equal strings from different
  places; the model takes tests to look at a string's content only.
- **The hashes are adequate** (`Adequate` in `Cache`). A test's outcome
  against a mutant depends only on the mutant's function and on what the
  test's fingerprint hashes. Where code is, which a test can see
  (`runtime.Caller`), is in no hash: a verdict that depends on it is outside
  the model. A process the tests started that cannot write its mark nor
  remove the record (a test that took away gomutator's write access to its
  cache) is outside the model. A test log cut back to whole lines is outside
  the model. A header outside the package's directory (`#include "../x.h"`)
  is outside the model.
- Some of the checks left out rest on Go itself rather than on the model: a
  selector's package name is never `""`, `_` or `.`; a function declaration
  always has a parameter list; `fmt.Fprint*` always has its writer; a type
  refers to itself only through a name. In `callSite`: none of the functions
  swapped or left out, nor `min` and `max`, is variadic, so their calls have
  no `...`; each takes one argument at least, and each function left out one
  or two; `min` and `max` are predeclared (Go 1.21), so looking one up finds
  it or a declaration that hides it; and a qualified function's package is
  the one its package name imports. In `fnValue` and
  `setReaders`: a function declaration's name defines a function, and each
  name of a var declaration a variable (`_` too); a function whose one
  return is a constant has one result; the zero value of an error is `nil`.
  In `finalize`: an operand of `&&` or `||` has the type of the result (an
  untyped one takes it); an untyped operand of a shift is a constant
  (`untypedShift`); the only site inside an operand that could be written
  inline (a constant, a variable, a field of one) is the literal it is, which
  no operand drops, so the order of the sites does not matter; the left side
  of an assignment is no constant. In `expr`: `%` and the bitwise operators
  take integers only, and a float division does not panic. Of returns
  (`errorReturn`, `besideError`, `notNilError`): a return is inside a
  function and never a simple
  statement; a result written out stands beside one for each of the
  function's results (only `return f()` has fewer, a call); no function of
  the universe returns an error, and the universe has no variables. In
  `code`: a string token of Go source unquotes. In
  `loopControl`: a goto has a label and a fallthrough is in a switch, so an
  unlabeled branch that reaches a loop is a break or continue; a function's
  final statement terminates, so a loop there is a for without a condition.
- **The engine leaves out checks its own construction rules out**, and some
  rest on Go: a selection's first tests are among the run's, so a lock they
  need is held (`runMutant`); `filepath.Abs("")` is the working directory,
  and `Rel` of two absolute paths does not fail (`discover`, `writeCache`);
  where the change time is read, what `os.Stat` returns holds a
  `*syscall.Stat_t` (`changeTime`).

## Agreed contract and responsibility boundary

1. **User contract (order independence)**: under both the original program and
   any active mutant, each test's pass/fail outcome does not depend on which
   other tests ran before it or share its process.
2. Launch-condition equivalence (`ProcOk`, i.e., `-test.run`,
   `-test.failfast`, and `TestMain` do not alter an individual test's pass/fail
   outcome) is a separate premise from order independence.

## What is not modeled

- A `TestMain` that exits otherwise than with `m.Run()`'s code, where a
  process can pass with a test that failed (`Verdict.ProcOk` does not
  hold).
- Go's type checking of the generated code: that every site compiles.
- The dry run starts the binary with `-test.parallel=1` where the mutant runs have the user's value, so a binary whose tests may read
  the flags (`readsFlags`: a test file, or a linked package outside the
  standard library, imports `flag` or names `os.Args`) has its dry run with
  the user's value too, and its hits count for every test running at the
  time (a superset: `Selection`'s `hcov` holds).
- Carrying a test's coverage over to the next run when its functions'
  hashes are unchanged. This needs the set of mutants in those functions to be
  unchanged too, which the token hash does not see (a removed
  `gomutator:ignore` comment).
- Timeouts beyond fuel running out, the hit limit, retries, and `--serial`.
- Another process replacing the test binaries or the overlay during a run.
- Tests that depend on one another (one prepares what another uses): outside
  the order-independence contract (`Selection.order_dependent_no_procOk`).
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
  a test can see (`runtime.Caller`, a logger's source position).
