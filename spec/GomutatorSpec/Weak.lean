import GomutatorSpec.Lang

/-!
# Deciding without running: not reached, not infected

The dry run runs the tests once without a mutant and records, per test,
the mutants it reaches (`V` called) and the ones it infects (`I`: at an
evaluation of the site, the variant's value differs from the original's).

* A mutant a test does not infect behaves, in that test, exactly like the
  original program (`exec_of_not_infects`). So a mutant no test infects
  survives (`Survived`, "not infected") without being run, and a mutant only
  needs the tests that infect it (`verdict_on_infecting_tests`).
* Reaching is infection under a check that calls no two values the same
  (`reaches`), so the same holds for "not reached" (`NoCoverage`) and for
  running only the tests that reach a mutant.

Both rest on one premise: the check `same` that the dry run compares values
with must imply that they are indistinguishable (`hsame`). Go's `!=` on
floats does not: `-0.0 == 0.0`, yet `fmt.Sprint` and `1/x` tell them apart.
`negative_zero` shows the verdict going wrong.
-/

namespace GomutatorSpec

variable {S : Sem} (same : S.V → S.V → Bool)

/-- Whether evaluating `e` without a mutant infects mutant `a`. -/
def IExpr.infects (a : Nat) (σ : Store S) : IExpr S → Bool
  | .lit _ | .var _ => false
  | .sw b o vs l r =>
    (covers b vs a &&
      !same (S.op (vs.getD (a - b) o) (l.eval none σ) (r.eval none σ))
        (S.op o (l.eval none σ) (r.eval none σ)))
      || l.infects a σ || r.infects a σ

/-- Whether the run of `s` without a mutant infects mutant `a`, following the
original program's path (the dry run). -/
def infects (a : Nat) : Nat → Store S → Stmt S → Bool
  | 0, _, _ => false
  | _ + 1, _, .skip => false
  | _ + 1, σ, .assign _ e => e.infects same a σ
  | n + 1, σ, .seq s t =>
    infects a n σ s ||
      match exec none n σ s with
      | some σ' => infects a n σ' t
      | none => false
  | n + 1, σ, .ite c s t =>
    c.infects same a σ ||
      if S.truthy (c.eval none σ) then infects a n σ s else infects a n σ t
  | n + 1, σ, .loop c s =>
    c.infects same a σ ||
      if S.truthy (c.eval none σ) then
        infects a n σ s ||
          match exec none n σ s with
          | some σ' => infects a n σ' (.loop c s)
          | none => false
      else false

/-- Whether the run of `s` without a mutant reaches mutant `a`: infection
under a check that never calls two values the same. -/
def reaches (a : Nat) (n : Nat) (σ : Store S) (s : Stmt S) : Bool :=
  infects (S := S) (fun _ _ => false) a n σ s

variable {same}

theorem IExpr.eval_of_not_infects (hsame : ∀ x y, same x y = true → x = y)
    (a : Nat) (σ : Store S) (e : IExpr S) (h : e.infects same a σ = false) :
    e.eval (some a) σ = e.eval none σ := by
  induction e with
  | lit v => rfl
  | var x => rfl
  | sw b o vs l r ihl ihr =>
    simp only [IExpr.infects, Bool.or_eq_false_iff] at h
    obtain ⟨⟨h0, hl⟩, hr⟩ := h
    simp only [IExpr.eval, ihl hl, ihr hr]
    cases hc : covers b vs a with
    | false => simp [pick, hc]
    | true =>
      simp only [hc, Bool.true_and, Bool.not_eq_false'] at h0
      simp only [pick, hc, ite_true]
      exact hsame _ _ (by simpa using h0)

/-- A mutant the run does not infect leaves the run as it is: same final
store, same timeout. -/
theorem exec_of_not_infects (hsame : ∀ x y, same x y = true → x = y) (a : Nat) :
    ∀ (n : Nat) (σ : Store S) (s : Stmt S),
      infects same a n σ s = false → exec (some a) n σ s = exec none n σ s := by
  intro n
  induction n with
  | zero => intro _ _ _; rfl
  | succ n ih =>
    intro σ s h
    cases s with
    | skip => rfl
    | assign x e =>
      simp only [infects] at h
      simp only [exec, IExpr.eval_of_not_infects hsame a σ e h]
    | seq s t =>
      simp only [infects, Bool.or_eq_false_iff] at h
      obtain ⟨hs, ht⟩ := h
      simp only [exec, ih σ s hs]
      cases hx : exec none n σ s with
      | none => rfl
      | some σ' => simp only [hx] at ht; exact ih σ' t ht
    | ite c s t =>
      simp only [infects, Bool.or_eq_false_iff] at h
      obtain ⟨hc, hb⟩ := h
      simp only [exec, IExpr.eval_of_not_infects hsame a σ c hc]
      split
      · next hcond => simp only [hcond, ite_true] at hb; exact ih σ s hb
      · next hcond => simp only [hcond] at hb; exact ih σ t hb
    | loop c s =>
      simp only [infects, Bool.or_eq_false_iff] at h
      obtain ⟨hc, hb⟩ := h
      simp only [exec, IExpr.eval_of_not_infects hsame a σ c hc]
      split
      · next hcond =>
        simp only [hcond, ite_true, Bool.or_eq_false_iff] at hb
        obtain ⟨hs, hrest⟩ := hb
        rw [ih σ s hs]
        cases hx : exec none n σ s with
        | none => rfl
        | some σ' => simp only [hx] at hrest; exact ih σ' _ hrest
      · rfl

/-- A mutant the run does not reach leaves the run as it is. -/
theorem exec_of_not_reaches (a n : Nat) (σ : Store S) (s : Stmt S)
    (h : reaches a n σ s = false) : exec (some a) n σ s = exec none n σ s :=
  exec_of_not_infects (same := fun _ _ => false) (by simp) a n σ s h

/-- A test: an input and an oracle over the outcome (`none`: a timeout). -/
structure Test (S : Sem) where
  input : Store S
  ok : Option (Store S) → Bool

/-- Test `t` kills mutant `a` of program `p`. -/
def kills (p : Stmt S) (n a : Nat) (t : Test S) : Bool :=
  !t.ok (exec (some a) n t.input p)

/-- Running all tests or only those that infect the mutant gives the same
verdict, when the tests pass without a mutant (the dry run's baseline). With
`same := fun _ _ => false` this is the same for the tests that reach it. -/
theorem verdict_on_infecting_tests (hsame : ∀ x y, same x y = true → x = y)
    (p : Stmt S) (n a : Nat) (ts : List (Test S))
    (base : ∀ t ∈ ts, t.ok (exec none n t.input p) = true) :
    ts.any (kills p n a) =
      (ts.filter (fun t => infects same a n t.input p)).any (kills p n a) := by
  apply Bool.eq_iff_iff.mpr
  simp only [List.any_eq_true, List.mem_filter]
  constructor
  · rintro ⟨t, ht, hk⟩
    refine ⟨t, ⟨ht, ?_⟩, hk⟩
    cases hi : infects same a n t.input p with
    | true => rfl
    | false =>
      simp only [kills, exec_of_not_infects hsame a n t.input p hi, base t ht] at hk
      contradiction
  · rintro ⟨t, ⟨ht, _⟩, hk⟩
    exact ⟨t, ht, hk⟩

/-!
## Signed zeros: the premise is needed

The two zeros of IEEE 754 with `+` and `-`, and IEEE equality as the check.
`x := v1 - v2` with `v1 = -0`, `v2 = +0` gives `-0`; the mutant `x := v1 + v2`
gives `+0`. The check calls them the same, so the dry run reports the mutant
not infected, yet the final stores differ.
-/

inductive Zero where
  | pos
  | neg
  deriving DecidableEq

inductive ZOp where
  | add
  | sub

def Zero.add : Zero → Zero → Zero
  | .neg, .neg => .neg
  | _, _ => .pos

def Zero.negate : Zero → Zero
  | .pos => .neg
  | .neg => .pos

abbrev zeroSem : Sem where
  V := Zero
  O := ZOp
  op := fun o x y => match o with | .add => Zero.add x y | .sub => Zero.add x y.negate
  truthy := fun _ => false

/-- IEEE 754 `==`: `-0 == +0`. -/
def ieeeEq : Zero → Zero → Bool := fun _ _ => true

def subProg : Stmt zeroSem := .assign 0 (.sw 0 .sub [.add] (.var 1) (.var 2))

def σzero : Store zeroSem := fun x => if x = 1 then .neg else .pos

theorem negative_zero :
    infects ieeeEq 0 1 σzero subProg = false ∧
    (exec none 1 σzero subProg).map (· 0) = some Zero.neg ∧
    (exec (some 0) 1 σzero subProg).map (· 0) = some Zero.pos := by
  decide

end GomutatorSpec
