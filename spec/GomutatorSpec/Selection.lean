import GomutatorSpec.Weak
import GomutatorSpec.Verdict

/-!
# Composing test selection and plan splitting

This module connects `Weak.verdict_on_infecting_tests` (narrowing to tests that
infect a mutant) with `Verdict.verdict_independent_of_plan` (splitting and
reordering candidate tests into processes).

## Contract and responsibilities

Three separate premises bridge the full-suite baseline to an optimized run:

1. **User contract — order independence**: under both the original program and
   the mutated program, each test's pass/fail outcome does not depend on which
   other tests run before it or share its process.
2. **Engine responsibility — candidate coverage**: every test in the target
   suite that infects the mutant under the dry run is included in the planned
   runs (`hcov`), and the plan only runs tests from the target suite (`hsub`).
   This covers both plans of the infecting tests alone (`Verdict.plan`) and
   conservative whole-binary fallbacks.
3. **Launch-condition equivalence (`ProcOk`)**: running a process on a test list
   `r` passes iff every test in `r` passes individually. Even a single
   order-independent test can violate this if it inspects `-test.run` or
   `-test.failfast`, or if `TestMain` overrides `m.Run()`'s exit code; hence
   `ProcOk` is stated explicitly rather than derived from order independence.

Under these three premises, **the optimized plan survives iff running the full
suite in one process survives** (`selection_preserves_verdict`,
`optimized_plan_preserves_verdict`). The boundary of the contract is witnessed
by `order_dependent_no_procOk` and `order_dependent_split_mismatch`.
-/

namespace GomutatorSpec

/-- Per-test outcome of running mutant `a` of program `p` for `n` steps. -/
def testOutcome {S : Sem} (p : Stmt S) (n a : Nat) (t : Test S) : Outcome :=
  if kills p n a t then .fail else .pass

theorem testOutcome_pass_iff {S : Sem} (p : Stmt S) (n a : Nat) (t : Test S) :
    testOutcome p n a t = .pass ↔ kills p n a t = false := by
  unfold testOutcome
  cases kills p n a t <;> simp

/-- Under `ProcOk`, a mutant survives the full suite in a single process iff
no test in the suite kills it. -/
theorem full_suite_survived_iff {S : Sem} (p : Stmt S) (n a : Nat) (ts : List (Test S))
    {proc : List (Test S) → Outcome} (hp : ProcOk (testOutcome p n a) proc) :
    runPlan proc [ts] = .survived ↔ ts.any (kills p n a) = false := by
  rw [runPlan_survived hp]
  simp only [List.flatten_cons, List.flatten_nil, List.append_nil,
    List.any_eq_false, Bool.not_eq_true, testOutcome_pass_iff]

/-- Composed selection-and-splitting theorem: if every infecting test of `ts`
appears in `planned` (`hcov`) and `planned` stays within `ts` (`hsub`), then
running `planned` survives iff running the full suite `[ts]` survives. -/
theorem selection_preserves_verdict
    {S : Sem} {same : S.V → S.V → Bool}
    (hsame : ∀ x y, same x y = true → x = y)
    (p : Stmt S) (n a : Nat) (ts : List (Test S))
    (base : ∀ t ∈ ts, t.ok (exec none n t.input p) = true)
    {proc : List (Test S) → Outcome}
    (hp : ProcOk (testOutcome p n a) proc)
    (planned : List (List (Test S)))
    (hcov : ∀ t ∈ ts, infects same a n t.input p = true → t ∈ planned.flatten)
    (hsub : ∀ t ∈ planned.flatten, t ∈ ts) :
    runPlan proc planned = .survived ↔ runPlan proc [ts] = .survived := by
  rw [runPlan_survived hp, full_suite_survived_iff p n a ts hp]
  rw [verdict_on_infecting_tests hsame p n a ts base]
  simp only [List.any_eq_false, List.mem_filter, Bool.not_eq_true, testOutcome_pass_iff]
  constructor
  · intro h t ⟨ht, hinf⟩
    exact h t (hcov t ht hinf)
  · intro h t hmem
    have ht : t ∈ ts := hsub t hmem
    cases hinf : infects same a n t.input p with
    | true => exact h t ⟨ht, hinf⟩
    | false =>
      simp only [kills, exec_of_not_infects hsame a n t.input p hinf, base t ht, Bool.not_true]

/-- Corollary for `Verdict.plan` over the infecting tests: narrowing to the
infecting tests and scheduling them with `plan` (previous killer, sibling
killers, the others in batches that hold each once) preserves survival vs
detection compared to running the full suite `[ts]`. -/
theorem optimized_plan_preserves_verdict
    {S : Sem} {same : S.V → S.V → Bool} [DecidableEq (Test S)]
    (hsame : ∀ x y, same x y = true → x = y)
    (p : Stmt S) (n a : Nat) (ts : List (Test S))
    (base : ∀ t ∈ ts, t.ok (exec none n t.input p) = true)
    {proc : List (Test S) → Outcome}
    (hp : ProcOk (testOutcome p n a) proc)
    (killer : Option (Test S)) (siblings : List (Test S))
    (batches : List (Test S) → List (List (Test S)))
    (hb : ∀ l, (batches l).flatten.Perm l) :
    runPlan proc (plan killer siblings batches (ts.filter (fun t => infects same a n t.input p))) = .survived ↔
      runPlan proc [ts] = .survived := by
  let cands := ts.filter (fun t => infects same a n t.input p)
  have hperm := plan_perm killer siblings batches hb cands
  apply selection_preserves_verdict hsame p n a ts base hp
  · intro t ht hinf
    exact hperm.mem_iff.mpr (List.mem_filter.mpr ⟨ht, hinf⟩)
  · intro t hmem
    exact (List.mem_filter.mp (hperm.mem_iff.mp hmem)).1

/-- Same equivalence phrased in terms of detection (killed or timed out). -/
theorem selection_detected_iff
    {S : Sem} {same : S.V → S.V → Bool}
    (hsame : ∀ x y, same x y = true → x = y)
    (p : Stmt S) (n a : Nat) (ts : List (Test S))
    (base : ∀ t ∈ ts, t.ok (exec none n t.input p) = true)
    {proc : List (Test S) → Outcome}
    (hp : ProcOk (testOutcome p n a) proc)
    (planned : List (List (Test S)))
    (hcov : ∀ t ∈ ts, infects same a n t.input p = true → t ∈ planned.flatten)
    (hsub : ∀ t ∈ planned.flatten, t ∈ ts) :
    runPlan proc planned ≠ .survived ↔ ts.any (kills p n a) = true := by
  rw [ne_eq, selection_preserves_verdict hsame p n a ts base hp planned hcov hsub,
    full_suite_survived_iff p n a ts hp]
  cases ts.any (kills p n a) <;> simp

/-!
## Boundary counterexample: order-dependent tests violate `ProcOk`

Test `A` writes a mutated value into a shared variable and passes on its own;
test `B` checks that shared variable and passes on its own. Only running `A`
followed by `B` in the same process fails (`ordProc [A, B] = .fail`).

No per-test outcome function `res` can satisfy `ProcOk res ordProc`, and
splitting `[[A], [B]]` reports `.survived` where whole-suite `[[A, B]]` reports
`.killed`. This defines the boundary of the order-independence contract.
-/

inductive OrdTest where
  | A
  | B
  deriving DecidableEq

/-- Process outcome when `A` writes shared state read by `B`: passes unless
both `A` and `B` run in the same process with `A` preceding `B`. -/
def ordProc : List OrdTest → Outcome
  | [.A, .B] => .fail
  | _ => .pass

theorem order_dependent_no_procOk :
    ¬ ∃ res : OrdTest → Outcome, ProcOk res ordProc := by
  rintro ⟨res, hp⟩
  have hA : res .A = .pass := (hp [.A]).mp rfl .A (by simp)
  have hB : res .B = .pass := (hp [.B]).mp rfl .B (by simp)
  have hAB : ordProc [.A, .B] = .pass := (hp [.A, .B]).mpr (by
    intro t ht
    simp only [List.mem_cons, List.not_mem_nil, or_false] at ht
    rcases ht with rfl | rfl
    · exact hA
    · exact hB)
  simp [ordProc] at hAB

theorem order_dependent_split_mismatch :
    runPlan ordProc [[.A], [.B]] = .survived ∧
    runPlan ordProc [[.A, .B]] = .killed := by
  decide

end GomutatorSpec
