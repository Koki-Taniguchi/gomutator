/-!
# Running a mutant: plan, fail-fast and narrowing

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
process's exit; these theorems do not cover it (spec/README.md). -/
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
## Narrowing a slow test to its subtests

Before a slow test runs whole, a selection of its subtests may run first
(`runTests`). A selection is a probe: it can detect the mutant (a failure that
a subtest reports, or a timeout), but when it passes, or fails only in the
test's own code, the whole test decides. So a survivor has always passed
every whole run.
-/

/-- What a narrowed run can decide. -/
inductive Detected where
  | killed
  | timeout

def Detected.status : Detected → Status
  | .killed => .killed
  | .timeout => .timeout

/-- `runPlan` with a probe before each process: `probe r = some d` decides
`d`, `none` leaves the decision to the process. -/
def runPlanNarrowed (probe : List T → Option Detected) (proc : List T → Outcome) :
    List (List T) → Status
  | [] => .survived
  | r :: rs =>
    match probe r with
    | some d => d.status
    | none =>
      match proc r with
      | .pass => runPlanNarrowed probe proc rs
      | .fail => .killed
      | .timeout => .timeout

theorem narrowed_survivor_passed_whole {res : T → Outcome} {proc : List T → Outcome}
    (hp : ProcOk res proc) (probe : List T → Option Detected) (plan : List (List T))
    (h : runPlanNarrowed probe proc plan = .survived) :
    ∀ t ∈ plan.flatten, res t = .pass := by
  induction plan with
  | nil => simp
  | cons r rs ih =>
    simp only [runPlanNarrowed] at h
    split at h
    · next d _ => cases d <;> simp [Detected.status] at h
    · split at h
      · next hpass =>
        intro t ht
        simp only [List.flatten_cons, List.mem_append] at ht
        rcases ht with ht | ht
        · exact (hp r).mp hpass t ht
        · exact ih h t ht
      · simp at h
      · simp at h

/-- Narrowing never turns a detected mutant into a survivor: when a covering
test does not pass, the narrowed plan does not report a survivor either. -/
theorem narrowed_detects {res : T → Outcome} {proc : List T → Outcome}
    (hp : ProcOk res proc) (probe : List T → Option Detected) (plan : List (List T))
    (h : ∃ t ∈ plan.flatten, res t ≠ .pass) :
    runPlanNarrowed probe proc plan ≠ .survived := by
  intro hs
  obtain ⟨t, ht, hne⟩ := h
  exact hne (narrowed_survivor_passed_whole hp probe plan hs t ht)

/-!
## The plan covers each test once

`plan` orders the covering tests: the previous killer, the tests that killed
other mutants of the same function, the fast tests together, then each slow
test alone, shortest first. (The Go code also splits each group by package,
which only refines the split.) Whatever the order, the plan runs exactly the
covering tests: its flattening is a permutation of them, which is what
`verdict_independent_of_plan` needs.
-/

theorem flatten_filter_nonempty (L : List (List T)) :
    (L.filter (fun r => !r.isEmpty)).flatten = L.flatten := by
  induction L with
  | nil => rfl
  | cons r rs ih =>
    cases r with
    | nil => simp [ih]
    | cons x xs => simp [ih]

theorem flatten_singletons (l : List T) : (l.map (fun t => [t])).flatten = l := by
  induction l with
  | nil => rfl
  | cons x xs ih => simp [ih]

variable [DecidableEq T]

def plan (killer : Option T) (siblings : List T) (fast : T → Bool)
    (shorter : T → T → Bool) (cands : List T) : List (List T) :=
  let p1 := cands.filter (fun t => decide (killer = some t))
  let r1 := cands.filter (fun t => !decide (killer = some t))
  let p2 := r1.filter (fun t => decide (t ∈ siblings))
  let r2 := r1.filter (fun t => !decide (t ∈ siblings))
  let p3 := r2.filter fast
  let p4 := (r2.filter (fun t => !fast t)).mergeSort shorter
  [p1, p2, p3].filter (fun r => !r.isEmpty) ++ p4.map (fun t => [t])

theorem plan_perm (killer : Option T) (siblings : List T) (fast : T → Bool)
    (shorter : T → T → Bool) (cands : List T) :
    (plan killer siblings fast shorter cands).flatten.Perm cands := by
  simp only [plan, List.flatten_append, flatten_filter_nonempty, flatten_singletons]
  simp only [List.flatten_cons, List.flatten_nil, List.append_nil, List.append_assoc]
  refine List.Perm.trans ?_ (List.filter_append_perm (fun t => decide (killer = some t)) cands)
  refine List.Perm.append_left _ ?_
  refine List.Perm.trans ?_ (List.filter_append_perm (fun t => decide (t ∈ siblings)) _)
  refine List.Perm.append_left _ ?_
  refine List.Perm.trans ?_ (List.filter_append_perm fast _)
  exact List.Perm.append_left _ (List.mergeSort_perm _ _)

end GomutatorSpec
