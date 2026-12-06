/-!
# Running a mutant: plan and fail-fast

`runJob` (internal/engine/exec.go) runs the tests that cover a mutant as a
sequence of processes (`plan`) and stops at the first that does not pass.
The verdict must not depend on how the tests are split and ordered: the
mutant is detected exactly when one of its tests does not pass. Which test
reports it, and whether as `Killed` or `Timeout`, may depend on the order;
the score counts both as detected.
-/

namespace GomutatorSpec

/-- The outcome of one test with the mutant active. -/
inductive Outcome where
  | pass
  | fail
  | timeout
  deriving DecidableEq

/-- A mutant's verdict from its runs. -/
inductive Status where
  | killed
  | survived
  | timeout
  deriving DecidableEq

variable {T : Type}

/-- Run the processes in order, stopping at the first that does not pass.
`proc r` is the outcome of the process running the tests `r`. -/
def runPlan (proc : List T → Outcome) : List (List T) → Status
  | [] => .survived
  | r :: rs =>
    match proc r with
    | .pass => runPlan proc rs
    | .fail => .killed
    | .timeout => .timeout

/-- A process passes when all its tests pass (`-test.failfast` only changes
which failure it reports). Not where `TestMain` exits otherwise than with
`m.Run()`'s code (it exits 0 after a failure): there the engine runs the
mutant's tests without `-test.failfast`, as go test does, and takes the
process's exit; these theorems do not cover it. -/
def ProcOk (res : T → Outcome) (proc : List T → Outcome) : Prop :=
  ∀ r, proc r = .pass ↔ ∀ t ∈ r, res t = .pass

theorem runPlan_survived {res : T → Outcome} {proc : List T → Outcome}
    (hp : ProcOk res proc) (plan : List (List T)) :
    runPlan proc plan = .survived ↔ ∀ t ∈ plan.flatten, res t = .pass := by
  induction plan with
  | nil => simp [runPlan]
  | cons r rs ih =>
    simp only [runPlan, List.flatten_cons, List.mem_append]
    cases h : proc r with
    | pass =>
      simp only [ih]
      have := (hp r).mp h
      constructor
      · intro hrs t ht
        rcases ht with ht | ht
        · exact this t ht
        · exact hrs t ht
      · intro hall t ht; exact hall t (Or.inr ht)
    | fail =>
      simp only [reduceCtorEq, false_iff]
      intro hall
      have := (hp r).mpr (fun t ht => hall t (Or.inl ht))
      simp [h] at this
    | timeout =>
      simp only [reduceCtorEq, false_iff]
      intro hall
      have := (hp r).mpr (fun t ht => hall t (Or.inl ht))
      simp [h] at this

/-- The verdict does not depend on the plan: any plan that runs the
covering tests (in any split and order) detects the mutant exactly when one
of them does not pass. -/
theorem verdict_independent_of_plan {res : T → Outcome} {proc : List T → Outcome}
    (hp : ProcOk res proc) {cands : List T} {p q : List (List T)}
    (hpq : p.flatten.Perm cands) (hq : q.flatten.Perm cands) :
    (runPlan proc p = .survived ↔ runPlan proc q = .survived) := by
  rw [runPlan_survived hp, runPlan_survived hp]
  constructor
  · intro h t ht; exact h t ((hpq.mem_iff.mpr (hq.mem_iff.mp ht)))
  · intro h t ht; exact h t ((hq.mem_iff.mpr (hpq.mem_iff.mp ht)))

/-!
## The plan covers each test once

`plan` orders the covering tests: the previous killer, the tests that killed
other mutants of the same function, then the others in batches (`doubling`
in the Go code: cheapest first, each batch as costly as those before it
together). (The Go code also splits each group by package, which only
refines the split.) Whatever the batches, as long as they hold each test
once, the plan runs exactly the covering tests: its flattening is a
permutation of them, which is what `verdict_independent_of_plan` needs.
-/

theorem flatten_filter_nonempty (L : List (List T)) :
    (L.filter (fun r => !r.isEmpty)).flatten = L.flatten := by
  induction L with
  | nil => rfl
  | cons r rs ih =>
    cases r with
    | nil => simp [ih]
    | cons x xs => simp [ih]

variable [DecidableEq T]

def plan (killer : Option T) (siblings : List T) (batches : List T → List (List T))
    (cands : List T) : List (List T) :=
  let p1 := cands.filter (fun t => decide (killer = some t))
  let r1 := cands.filter (fun t => !decide (killer = some t))
  let p2 := r1.filter (fun t => decide (t ∈ siblings))
  let r2 := r1.filter (fun t => !decide (t ∈ siblings))
  [p1, p2].filter (fun r => !r.isEmpty) ++ batches r2

theorem plan_perm (killer : Option T) (siblings : List T) (batches : List T → List (List T))
    (hb : ∀ l, (batches l).flatten.Perm l) (cands : List T) :
    (plan killer siblings batches cands).flatten.Perm cands := by
  simp only [plan, List.flatten_append, flatten_filter_nonempty]
  simp only [List.flatten_cons, List.flatten_nil, List.append_nil, List.append_assoc]
  refine List.Perm.trans ?_ (List.filter_append_perm (fun t => decide (killer = some t)) cands)
  refine List.Perm.append_left _ ?_
  refine List.Perm.trans ?_ (List.filter_append_perm (fun t => decide (t ∈ siblings)) _)
  exact List.Perm.append_left _ (hb _)

end GomutatorSpec
