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

/-- `a && a` and `a || a` (`a` written alike twice that calls and receives
nothing: the same value, as two calls alike need not be, a callee seeing
where it is): the operator swapped and either operand alone are all `a`
(`collect.go`, the `same` operands of a logical site: with no panic, the
whole site goes; else, on one line, only the right operand alone, the left
one's copy: over two lines its panic is on another line, which a recover
reads, so it stays). -/
theorem logical_same (a : Bool) : (a && a) = (a || a) ∧ (a || a) = a ∧ (a && a) = a := by
  cases a <;> decide

/-- Only those: the condition `a && a` set to `true` (or `false`) is another
program, whose variant stays. -/
theorem logical_same_cond : ∃ a : Bool, (a && a) ≠ true := ⟨false, by decide⟩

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

/-- Both rest on `x` still being zero when the sum is taken: `x += y` reads
`x` after evaluating `y` (gc evaluates the call first), so `y` must not
write `x` (`var x int; x += f()` with `f` setting `x = 10` and returning 2
gives 12, `x = f()` gives 2). Here `y` is a value and an effect on `x`. -/
def opAssign (eff : Nat → Nat) (v : Nat) (x : Nat) : Nat := eff x + v

theorem zero_then_assign_needs_no_effect (eff : Nat → Nat) (v : Nat) (h : eff 0 = 0) :
    opAssign eff v 0 = v := by
  simp [opAssign, h]

theorem zero_then_assign_effect : opAssign (fun _ => 10) 2 0 ≠ 2 := by
  decide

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

/-- `S{X: 0}` is `S{}`: a literal whose elements are all their field's zero
value is the empty literal (`zeroElements`). The element must be the zero
value of the field's type, not just a zero constant. -/
theorem lit_zero_elements (zero : K → Nat) (elts : List (K × Nat)) (h : ∀ e ∈ elts, e.2 = zero e.1) :
    lit zero elts = lit zero [] := by
  funext k
  simp only [lit, List.find?_nil]
  split
  · next e he =>
    have hk : e.1 = k := by simpa using List.find?_some he
    rw [← hk]; exact h e (List.mem_of_find?_eq_some he)
  · rfl

/-- Not for a field of an interface type: its zero value is `nil`, and the
constant 0 put there is an `int` in it, which `!= nil` tells apart
(`S{V: 0}` with `V any`). Values: 0 for `nil`, `n + 1` for the boxed `n`.
A field of a type parameter's type (or an alias of it) that takes the
constant written there is not one: a constant (or `nil`) is put into a type
parameter only when its constraint lists the types it can be, and no
interface is among them (`T any` and `T comparable`, which an interface can
instantiate, take none), so `lit_zero_elements` holds for each of them
(`S[T]{V: 0}` with `T ~int | ~float64`). -/
theorem iface_zero_element : lit (fun _ : Unit => 0) [((), 0 + 1)] ≠ lit (fun _ => 0) [] := by
  intro h
  have := congrFun h ()
  simp [lit] at this

end Literal

/-- Not for a slice: `[]int{0}` has length 1, `[]int{}` length 0. -/
theorem slice_zero_elements : ([0] : List Nat).length ≠ ([] : List Nat).length := by
  decide

/-! ## Calls with an empty prefix, suffix or cutset

`strings.TrimPrefix(s, "")`, `TrimSuffix(s, "")` and `s` are the same, as
are `HasPrefix(s, "")` and `HasSuffix(s, "")`, and `Trim(s, "")` and `s`:
the swap and the call left out are not made for a constant empty second
argument. Nor is the swap of `IndexAny(s, "")` and `LastIndexAny(s, "")`:
no element is one of none. Strings are lists of bytes here.

The same holds of the swaps of `bytes` for a prefix or suffix written with
no bytes (`nil`, `[]byte{}`, `[]byte("")`). That rests on Go beyond the
lists: `b[0:]` and `b[:len(b)]` are `b`, nil where `b` is, which a test can
tell from an empty slice. It is not so for every function (`bytes.Trim` and
`TrimLeft` give nil for an empty slice that is not nil), so the Go test
`TestCallTablesSameProgram` asks Go itself for each function of the tables. -/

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

/-- `IndexAny(s, chars)`: where the first element of `s` that is one of
`chars` is, if any. -/
def indexAny (chars s : List α) : Option Nat := s.findIdx? (· ∈ chars)

/-- `LastIndexAny(s, chars)`: where the last one is. -/
def lastIndexAny (chars s : List α) : Option Nat :=
  (s.reverse.findIdx? (· ∈ chars)).map (s.length - 1 - ·)

theorem index_any_empty (s : List α) : indexAny [] s = none ∧ lastIndexAny [] s = none := by
  simp [indexAny, lastIndexAny]

end Strings

end GomutatorSpec
