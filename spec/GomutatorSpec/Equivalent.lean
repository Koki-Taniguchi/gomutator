import GomutatorSpec.Weak

/-!
# Mutants not made: the same program

The instrumenter leaves out variants that compute what the original computes
for every input: no test can kill them, so they would only be survivors to
accept by hand. Each omission below is a theorem; where the omission is
limited (to integers, to structs and arrays), a counterexample shows why.

Go's integers wrap: `BitVec n` is an `n`-bit integer of either sign.
-/

namespace GomutatorSpec

/-- `a && a` and `a || a` (`a` that cannot panic, so calls and receives
nothing: no side effects): the operator swapped and either operand alone
are all `a` (`collect.go`, the `same` operands of a logical site). -/
theorem logical_same (a : Bool) : (a && a) = (a || a) ∧ (a || a) = a ∧ (a && a) = a := by
  cases a <;> decide

/-- `x &= 0` is `x = 0`, and so is `x *= 0` of an integer (`same` in the
compound assignment site). -/
theorem and_zero_assign {n : Nat} (x : BitVec n) : x &&& 0 = 0 := by
  simp

theorem mul_zero_assign {n : Nat} (x : BitVec n) : x * 0 = 0 := by
  simp

/-- Right after `var x int` (or `x := 0`), `x += y`, `x |= y` and `x ^= y`
are `x = y` (`zeroBefore`). -/
theorem zero_then_assign {n : Nat} (y : BitVec n) : 0 + y = y ∧ 0 ||| y = y ∧ 0 ^^^ y = y := by
  simp

/-- The same for strings: `s := ""; s += t` is `s = t`. -/
theorem empty_then_concat (t : String) : "" ++ t = t := by
  simp

/-- Not for floats: `var x float64; x += y` with `y = -0.0` leaves `+0.0`
(IEEE: `+0 + -0 = +0`), while `x = y` makes it `-0.0`, which `1/x` and
`fmt` tell apart. (The signed zeros of `Weak`.) -/
theorem float_zero_then_add : Zero.add .pos .neg ≠ Zero.neg := by
  decide

/-! ## Composite literals

A struct literal gives the fields it names their values and the others their
zero values; an array literal does the same by index. A slice literal has
the length of its elements. -/

section Literal

variable {K : Type} [DecidableEq K]

/-- The value of a struct or array literal: field (or index) `k` is the value
the literal gives it, or zero. -/
def lit (zero : K → Nat) (elts : List (K × Nat)) (k : K) : Nat :=
  match elts.find? (fun e => e.1 = k) with
  | some e => e.2
  | none => zero k

/-- `S{X: 0}` is `S{}`: a literal whose elements are all zero values is the
empty literal (`zeroElements`). -/
theorem lit_zero_elements (elts : List (K × Nat)) (h : ∀ e ∈ elts, e.2 = 0) :
    lit (fun _ => 0) elts = lit (fun _ => 0) [] := by
  funext k
  simp only [lit, List.find?_nil]
  split
  · next e he => exact h e (List.mem_of_find?_eq_some he)
  · rfl

end Literal

/-- Not for a slice: `[]int{0}` has length 1, `[]int{}` length 0. -/
theorem slice_zero_elements : ([0] : List Nat).length ≠ ([] : List Nat).length := by
  decide

/-! ## Calls with an empty prefix, suffix or cutset

`strings.TrimPrefix(s, "")`, `TrimSuffix(s, "")` and `s` are the same, as
are `HasPrefix(s, "")` and `HasSuffix(s, "")`, and `Trim(s, "")` and `s`:
the swap and the call left out are not made for a constant empty second
argument. Strings are lists of bytes here. -/

section Strings

variable {α : Type} [DecidableEq α]

def trimPrefix (p s : List α) : List α := if p.isPrefixOf s then s.drop p.length else s

def trimSuffix (p s : List α) : List α := (trimPrefix p.reverse s.reverse).reverse

def hasPrefix (p s : List α) : Bool := p.isPrefixOf s

def hasSuffix (p s : List α) : Bool := p.reverse.isPrefixOf s.reverse

/-- `Trim(s, cutset)`: the elements of `cutset` left out at both ends. -/
def trim (cutset s : List α) : List α :=
  ((s.dropWhile (· ∈ cutset)).reverse.dropWhile (· ∈ cutset)).reverse

theorem trim_empty_affix (s : List α) :
    trimPrefix [] s = s ∧ trimSuffix [] s = s ∧ hasPrefix [] s = hasSuffix [] s := by
  simp [trimPrefix, trimSuffix, hasPrefix, hasSuffix]

omit [DecidableEq α] in
theorem dropWhile_false (s : List α) : s.dropWhile (fun _ => false) = s := by
  cases s <;> simp [List.dropWhile]

theorem trim_empty_cutset (s : List α) : trim [] s = s := by
  simp [trim, dropWhile_false]

end Strings

end GomutatorSpec
