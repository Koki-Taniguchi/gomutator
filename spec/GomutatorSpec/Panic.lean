import GomutatorSpec.Lang

/-!
# Sites that panic

`Weak` assumes every operator returns a value. In Go an integer division by
zero panics, and so can an operand (a nil dereference). Then the dry run
leaves the site before it compares the variant with the original, and
records no infection, yet the variant may not panic: `a / b` with `b = 0`
panics, `a * b` is `0`. A test that expects the panic kills that mutant.

Here operators are partial (`none` is a panic). The check the dry run makes
must count a site as infected whenever exactly one of the original and the
variant fails (`infects`); `render.go` does this with a deferred probe that
marks the weak variants infected when the site is left by a panic. Checking
only when the original succeeds (`infectsOld`) is unsound (`div_by_zero`).
-/

namespace GomutatorSpec

/-- Values and partial operators. -/
structure PSem where
  V : Type
  O : Type
  op : O → V → V → Option V

abbrev PStore (S : PSem) := Nat → S.V

inductive PExpr (S : PSem) where
  | lit : S.V → PExpr S
  | var : Nat → PExpr S
  | sw : Nat → S.O → List S.O → PExpr S → PExpr S → PExpr S

variable {S : PSem}

def PExpr.eval (act : Option Nat) (σ : PStore S) : PExpr S → Option S.V
  | .lit v => some v
  | .var x => some (σ x)
  | .sw b o vs l r =>
    match l.eval act σ, r.eval act σ with
    | some x, some y => S.op (pick act b o vs) x y
    | _, _ => none

/-- Whether two outcomes differ for the dry run: a value not `same` as the
other, or a panic on one side only. -/
def differ (same : S.V → S.V → Bool) : Option S.V → Option S.V → Bool
  | some w, some u => !same w u
  | none, none => false
  | _, _ => true

/-- The dry run's check: at an evaluation of a site of mutant `a` whose
operands succeed, the variant and the original differ. -/
def PExpr.infects (same : S.V → S.V → Bool) (a : Nat) (σ : PStore S) : PExpr S → Bool
  | .lit _ | .var _ => false
  | .sw b o vs l r =>
    (covers b vs a &&
      match l.eval none σ, r.eval none σ with
      | some x, some y => differ same (S.op (vs.getD (a - b) o) x y) (S.op o x y)
      | _, _ => false)
      || l.infects same a σ || r.infects same a σ

theorem PExpr.eval_of_not_infects {same : S.V → S.V → Bool}
    (hsame : ∀ x y, same x y = true → x = y) (a : Nat) (σ : PStore S) (e : PExpr S)
    (h : e.infects same a σ = false) : e.eval (some a) σ = e.eval none σ := by
  induction e with
  | lit v => rfl
  | var x => rfl
  | sw b o vs l r ihl ihr =>
    simp only [PExpr.infects, Bool.or_eq_false_iff] at h
    obtain ⟨⟨h0, hl⟩, hr⟩ := h
    simp only [PExpr.eval, ihl hl, ihr hr]
    cases hx : l.eval none σ with
    | none => rfl
    | some x =>
      cases hy : r.eval none σ with
      | none => rfl
      | some y =>
        simp only
        cases hc : covers b vs a with
        | false => simp [pick, hc]
        | true =>
          simp only [hc, Bool.true_and, hx, hy] at h0
          simp only [pick, hc, ite_true]
          revert h0
          cases S.op (vs.getD (a - b) o) x y <;> cases S.op o x y <;>
            simp [differ] <;> intro h0 <;> rw [hsame _ _ h0]

/-- The check before the fix: compare only when the original succeeds (a
variant that panics was already counted, the `refs[1] == 0` guard). -/
def PExpr.infectsOld (same : S.V → S.V → Bool) (a : Nat) (σ : PStore S) : PExpr S → Bool
  | .lit _ | .var _ => false
  | .sw b o vs l r =>
    (covers b vs a &&
      match l.eval none σ, r.eval none σ with
      | some x, some y =>
        match S.op o x y with
        | some u => differ same (S.op (vs.getD (a - b) o) x y) (some u)
        | none => false
      | _, _ => false)
      || l.infectsOld same a σ || r.infectsOld same a σ

/-- Integers with `/` (a panic on zero) and `*`. -/
inductive DivOp where
  | div
  | mul

abbrev divSem : PSem where
  V := Int
  O := DivOp
  op := fun o x y => match o with
    | .div => if y = 0 then none else some (x / y)
    | .mul => some (x * y)

/-- `v0 / v1` with the mutant `v0 * v1`, at `v0 = 1`, `v1 = 0`. -/
def divSite : PExpr divSem := .sw 0 .div [.mul] (.var 0) (.var 1)

def σdiv : PStore divSem := fun x => if x = 0 then 1 else 0

theorem div_by_zero :
    divSite.infectsOld (fun (x y : Int) => decide (x = y)) 0 σdiv = false ∧
    divSite.eval none σdiv = none ∧
    divSite.eval (some 0) σdiv = some 0 ∧
    divSite.infects (fun (x y : Int) => decide (x = y)) 0 σdiv = true := by
  decide

end GomutatorSpec
