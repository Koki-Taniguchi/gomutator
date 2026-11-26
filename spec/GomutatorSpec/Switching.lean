import GomutatorSpec.Lang

/-!
# Mutation switching

Every mutant of a file is compiled into it once, with a local index
(`instrumentFile` numbers the live sites in order). With no mutant active the
instrumented code computes what the source computes; with mutant `j` active
it computes what the source with only mutant `j` applied computes.

`muts o` is the mutator table: the variants of operator `o` (`arithOps`,
`cmpOps`, ... in `internal/instrument/collect.go`).
-/

namespace GomutatorSpec

variable {S : Sem} (muts : S.O → List S.O)

/-- The number of mutants of `e`. -/
def Expr.count : Expr S → Nat
  | .lit _ | .var _ => 0
  | .bin o l r => (muts o).length + l.count + r.count

/-- The source with only its `j`-th mutant applied, numbered in pre-order: a
site's own variants, then those of its left and right operands. -/
def Expr.mutate (j : Nat) : Expr S → Expr S
  | .lit v => .lit v
  | .var x => .var x
  | .bin o l r =>
    if j < (muts o).length then .bin ((muts o).getD j o) l r
    else if j - (muts o).length < l.count muts then
      .bin o (l.mutate (j - (muts o).length)) r
    else .bin o l (r.mutate (j - (muts o).length - l.count muts))

/-- Instrumentation: the mutants of `e` get the local indices `b, b+1, …`. -/
def Expr.instr (b : Nat) : Expr S → IExpr S
  | .lit v => .lit v
  | .var x => .var x
  | .bin o l r =>
    .sw b o (muts o) (l.instr (b + (muts o).length))
      (r.instr (b + (muts o).length + l.count muts))

theorem pick_out {b a : Nat} {o : S.O} {vs : List S.O} (h : a < b ∨ b + vs.length ≤ a) :
    pick (some a) b o vs = o := by
  have hc : covers b vs a = false := by
    simp only [covers, Bool.and_eq_false_iff, decide_eq_false_iff_not]; omega
  simp [pick, hc]

theorem pick_in {b j : Nat} {o : S.O} {vs : List S.O} (h : j < vs.length) :
    pick (some (b + j)) b o vs = vs.getD j o := by
  have hc : covers b vs (b + j) = true := by
    simp only [covers, Bool.and_eq_true, decide_eq_true_eq]; omega
  simp [pick, hc]

/-- An index outside `e`'s range activates none of its mutants: `e` computes
what the source computes. This is also the case of a mutant of another file. -/
theorem instr_outside (σ : Store S) (e : Expr S) :
    ∀ (b a : Nat), (a < b ∨ b + e.count muts ≤ a) →
      (e.instr muts b).eval (some a) σ = e.eval σ := by
  induction e with
  | lit v => intros; rfl
  | var x => intros; rfl
  | bin o l r ihl ihr =>
    intro b a h
    simp only [Expr.count] at h
    have hp : pick (some a) b o (muts o) = o := pick_out (by omega)
    simp only [Expr.instr, IExpr.eval, Expr.eval, hp]
    rw [ihl _ _ (by omega), ihr _ _ (by omega)]

/-- With no mutant active, the instrumented code is the source. -/
theorem instr_none (σ : Store S) (e : Expr S) (b : Nat) :
    (e.instr muts b).eval none σ = e.eval σ := by
  induction e generalizing b with
  | lit v => rfl
  | var x => rfl
  | bin o l r ihl ihr =>
    simp only [Expr.instr, IExpr.eval, Expr.eval, pick, ihl, ihr]

/-- With mutant `b + j` active, the instrumented code is mutant `j`. -/
theorem instr_some (σ : Store S) (e : Expr S) :
    ∀ (b j : Nat), j < e.count muts →
      (e.instr muts b).eval (some (b + j)) σ = (e.mutate muts j).eval σ := by
  induction e with
  | lit v => intro _ _ h; simp [Expr.count] at h
  | var x => intro _ _ h; simp [Expr.count] at h
  | bin o l r ihl ihr =>
    intro b j h
    simp only [Expr.count] at h
    simp only [Expr.instr, IExpr.eval, Expr.mutate]
    by_cases h1 : j < (muts o).length
    · have hp : pick (some (b + j)) b o (muts o) = (muts o).getD j o := pick_in h1
      simp only [h1, ↓reduceIte, Expr.eval, hp]
      rw [instr_outside muts σ l _ _ (by omega), instr_outside muts σ r _ _ (by omega)]
    · have hp : pick (some (b + j)) b o (muts o) = o := pick_out (by omega)
      simp only [h1, ↓reduceIte, hp]
      by_cases h2 : j - (muts o).length < l.count muts
      · simp only [h2, ↓reduceIte, Expr.eval]
        have : b + j = b + (muts o).length + (j - (muts o).length) := by omega
        rw [this, ihl _ _ h2, ← this, instr_outside muts σ r _ _ (by omega)]
      · simp only [h2, ↓reduceIte, Expr.eval]
        have : b + j = b + (muts o).length + l.count muts
            + (j - (muts o).length - l.count muts) := by omega
        rw [this, ihr _ _ (by omega), ← this, instr_outside muts σ l _ _ (by omega)]

/-!
## Local indices belong to one build

A local index only names a mutant in the instrumentation it was assigned in.
A site left out after a compile error (`disableFailingSites`) renumbers the
sites after it, so a run must take the index from the instrumentation its
binary was built from. Below, the sum `(x + y) + z` with `+ ↦ -`: mutant 1
(`x - y`) of the full instrumentation is no mutant at all once the outer site
is left out.
-/

/-- Integers with `+` and `-`. -/
inductive IntOp where
  | add
  | sub

abbrev intSem : Sem where
  V := Int
  O := IntOp
  op := fun o x y => match o with | .add => x + y | .sub => x - y
  truthy := fun v => v != 0

/-- `(x + y) + z`, all sites live: locals 0 (outer) and 1 (inner). -/
def sumAll : IExpr intSem :=
  .sw 0 .add [.sub] (.sw 1 .add [.sub] (.var 0) (.var 1)) (.var 2)

/-- The same with the outer site left out: the inner site has local 0 now. -/
def sumOuterOut : IExpr intSem :=
  .sw 0 .add [] (.sw 0 .add [.sub] (.var 0) (.var 1)) (.var 2)

def σ123 : Store intSem := fun x => (x : Int) + 1

theorem stale_local_index :
    sumAll.eval (some 1) σ123 = -1 + 3 ∧ sumOuterOut.eval (some 1) σ123 = 1 + 2 + 3 := by
  decide

end GomutatorSpec
