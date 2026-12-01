/-!
# `&&` and `||`: the probes of a logical site

A logical site `x op y` has three variants: the operator swapped, the left
operand alone (`drop`), the right operand alone (`right`). The dry run
evaluates the original as Go does, `y` only when `x` does not decide, and
marks variants infected with two probes (`render.go`, `skLogical`):

* `inner`, where `y` is evaluated and decides the result: the swap and the
  left operand alone;
* `outer`, where `y` is not evaluated: the swap and the right operand alone,
  whose value the original never looks at.

`probes_complete`: with operands that have no side effects and do not panic,
a variant whose value differs from the original's is marked. The right
operand alone also leaves the left one out, so it is weak only when that one
has no side effects and cannot panic (`right_drops_left`): its values can
agree while what it does differs.
-/

namespace GomutatorSpec.Logical

inductive Op where
  | land
  | lor
  deriving DecidableEq

inductive Variant where
  | swap
  | drop
  | right
  deriving DecidableEq

def Op.eval : Op → Bool → Bool → Bool
  | .land, x, y => x && y
  | .lor, x, y => x || y

def Op.swap : Op → Op
  | .land => .lor
  | .lor => .land

def Variant.eval (o : Op) (x y : Bool) : Variant → Bool
  | .swap => o.swap.eval x y
  | .drop => x
  | .right => y

/-- Whether `x` alone decides the original (`y` is not evaluated). -/
def Op.decides : Op → Bool → Bool
  | .land, x => !x
  | .lor, x => x

/-- `outer`: where `x` decides. -/
def outer (o : Op) (x : Bool) : Bool := o.decides x

/-- `inner`: where `y` is evaluated and makes the result other than `x`
(`!y` for `&&`, `y` for `||`). -/
def inner (o : Op) (x y : Bool) : Bool := !o.decides x && o.eval x y != x

/-- The probes as `render.go` places them: the swap under both, the left
operand alone under `inner`, the right operand alone under `outer`. -/
def marks (o : Op) (x y : Bool) : Variant → Bool
  | .swap => outer o x || inner o x y
  | .drop => inner o x y
  | .right => outer o x

/-- Every variant whose value differs is marked. -/
theorem probes_complete (o : Op) (x y : Bool) (v : Variant) :
    v.eval o x y ≠ o.eval x y → marks o x y v = true := by
  cases o <;> cases x <;> cases y <;> cases v <;> decide

/-- The right operand alone is never marked where `y` is evaluated: there
it is the original. -/
theorem right_inner_same (o : Op) (x y : Bool) (h : o.decides x = false) :
    Variant.right.eval o x y = o.eval x y := by
  cases o <;> cases x <;> cases y <;> simp_all [Op.decides, Variant.eval, Op.eval]

/-! ## A left operand with a side effect

`left(n) && b` with `left` counting its calls: the original calls it once,
`b` alone never. With `left` true and `b` true the values agree, so a check
of values alone calls the variant not infected, yet a test that checks the
count kills it. -/

/-- The value and the count of calls of `left` after evaluating the original
`left() && b` or the variant `b`, `left` returning `x`. -/
def withEffect (x b : Bool) (variant : Bool) : Bool × Nat :=
  if variant then (b, 0) else (x && b, 1)

theorem right_drops_left :
    (withEffect true true true).1 = (withEffect true true false).1 ∧
    withEffect true true true ≠ withEffect true true false := by
  decide

end GomutatorSpec.Logical
