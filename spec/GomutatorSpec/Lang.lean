/-!
# A small language with mutation switching

The model gomutator's instrumentation works on: a store of numbered
variables, binary operators, `if`, `while`, and fuel standing for the time
limit. Values and operators are left abstract (`Sem`), so that the same
theorems hold for integers, floats or strings.

Source expressions (`Expr`) are what the user wrote; instrumented expressions
(`IExpr`) are what `instrument.Instrument` emits. A site `sw b o vs l r`
applies the operator `o`, or its variant `vs[a - b]` when the active mutant
`a` (`GOMUTATOR_ACTIVE`) is one of the site's local indices
`b, …, b + vs.length - 1`: this is `File.V(b, n)` in `internal/rtsrc/rt.go`.
-/

namespace GomutatorSpec

/-- Values, binary operators, and how a value reads as a condition. -/
structure Sem where
  V : Type
  O : Type
  op : O → V → V → V
  truthy : V → Bool

/-- Variables are numbered. -/
abbrev Store (S : Sem) := Nat → S.V

def Store.set {S : Sem} (σ : Store S) (x : Nat) (v : S.V) : Store S :=
  fun y => if y = x then v else σ y

/-- A source expression. -/
inductive Expr (S : Sem) where
  | lit : S.V → Expr S
  | var : Nat → Expr S
  | bin : S.O → Expr S → Expr S → Expr S

/-- An instrumented expression: `sw b o vs l r` is a mutation site with the
local indices `b, …, b + vs.length - 1`. -/
inductive IExpr (S : Sem) where
  | lit : S.V → IExpr S
  | var : Nat → IExpr S
  | sw : Nat → S.O → List S.O → IExpr S → IExpr S → IExpr S

variable {S : Sem}

/-- Whether the active mutant is one of the site's (`V(b, n) != 0`). -/
def covers {α : Type} (b : Nat) (vs : List α) (a : Nat) : Bool :=
  decide (b ≤ a) && decide (a < b + vs.length)

/-- The operator a site applies with mutant `act` active. -/
def pick {α : Type} (act : Option Nat) (b : Nat) (o : α) (vs : List α) : α :=
  match act with
  | some a => if covers b vs a then vs.getD (a - b) o else o
  | none => o

def Expr.eval (σ : Store S) : Expr S → S.V
  | .lit v => v
  | .var x => σ x
  | .bin o l r => S.op o (l.eval σ) (r.eval σ)

def IExpr.eval (act : Option Nat) (σ : Store S) : IExpr S → S.V
  | .lit v => v
  | .var x => σ x
  | .sw b o vs l r => S.op (pick act b o vs) (l.eval act σ) (r.eval act σ)

/-- Statements over instrumented expressions. -/
inductive Stmt (S : Sem) where
  | skip
  | assign : Nat → IExpr S → Stmt S
  | seq : Stmt S → Stmt S → Stmt S
  | ite : IExpr S → Stmt S → Stmt S → Stmt S
  | loop : IExpr S → Stmt S → Stmt S

/-- Execution with mutant `act` active (`none`: no mutant, the dry run's
code path). `none` as a result means the fuel ran out: a timeout. -/
def exec (act : Option Nat) : Nat → Store S → Stmt S → Option (Store S)
  | 0, _, _ => none
  | _ + 1, σ, .skip => some σ
  | _ + 1, σ, .assign x e => some (σ.set x (e.eval act σ))
  | n + 1, σ, .seq s t =>
    match exec act n σ s with
    | some σ' => exec act n σ' t
    | none => none
  | n + 1, σ, .ite c s t =>
    if S.truthy (c.eval act σ) then exec act n σ s else exec act n σ t
  | n + 1, σ, .loop c s =>
    if S.truthy (c.eval act σ) then
      match exec act n σ s with
      | some σ' => exec act n σ' (.loop c s)
      | none => none
    else some σ

end GomutatorSpec
