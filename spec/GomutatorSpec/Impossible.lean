/-!
# Checks the code leaves out: they cannot fire

The Go code leaves out checks for what cannot happen, rather than carry
branches no test can reach. Each one is justified here.

* `take` in `runJobs` takes the job at `pick` from the queue by moving the
  jobs before it one place up and dropping the first (`copy`, then
  `pending[1:]`), instead of `slices.Delete`, which moves every job after
  it: `window_take` shows it is the same queue.
* `InstrumentTestFile` writes its insertions in order without skipping one
  that falls inside a replaced range: there is none (`apply_no_overlap`).
  The only non-empty replacements rename a blank `_` parameter (on a test,
  fuzz target, or `TestMain`), while naming a parameterless `*testing.T` /
  `*testing.M` and adding hooks at function bodies, around `t.Parallel()`,
  around the callee of deferred/`go` `os.Exit` and `m.Run`, and around the
  argument of `os.Exit` and the call `m.Run()` are zero-width insertions:
  none falls inside a replaced `_` range.
* `nameable` in `typename.go` walks a type without a set of the types seen:
  a type refers to itself only through a name, where the walk ends, so the
  walk is over a tree; a set of the types seen would change nothing
  (`nameableSeen_eq`).
* `fnValue` adds a variant without checking that it has fewer than three:
  every call of `add` comes with fewer (`seen_lt_three`,
  `errLoop_lt_three`). A type has three candidates at most, each a call;
  with an error last, the loop over them stops once two were added, and one
  call follows; a lone error result makes two calls.
-/

namespace GomutatorSpec.Impossible

/-! ## Taking a job from the queue -/

section Queue

variable {α : Type} [Inhabited α]

/-- The queue after `copy(pending[1:pick+1], pending[:pick])`: element `i`
is the one before it for `1 ≤ i ≤ pick`, the same otherwise. -/
def shiftWindow (l : List α) (pick : Nat) : List α :=
  (List.range l.length).map fun i => if 1 ≤ i ∧ i ≤ pick then l[i - 1]! else l[i]!

theorem window_take (l : List α) (pick : Nat) (h : pick < l.length) :
    (shiftWindow l pick).drop 1 = l.eraseIdx pick := by
  apply List.ext_getElem
  · simp [shiftWindow, List.length_eraseIdx, h]
  · intro i h1 h2
    simp only [shiftWindow, List.getElem_drop, List.getElem_map, List.getElem_range]
    rw [List.getElem_eraseIdx]
    have hl : i + 1 < l.length := by
      simp [shiftWindow] at h1; omega
    have hc : 1 + i = i + 1 := by omega
    split
    · next hw =>
      have : i < pick := by omega
      simp [this, hc, show i < l.length by omega]
    · next hw =>
      have : ¬ i < pick := by omega
      simp [this, hc, hl]

end Queue

/-! ## Writing the insertions of a test file -/

/-- An insertion replaces `src[start, stop)` with its text (nothing when
`stop` is `start`): `insertion` in `testfile.go`. -/
structure Ins where
  start : Nat
  stop : Nat
  text : List Char

/-- The writer before: an insertion that starts before the end of what was
written (inside a replaced range) is skipped. -/
def applySkip (src : List Char) : Nat → List Ins → List Char
  | pos, [] => src.drop pos
  | pos, i :: is =>
    if i.start < pos then applySkip src pos is
    else (src.drop pos).take (i.start - pos) ++ i.text ++ applySkip src i.stop is

/-- The writer now. -/
def apply (src : List Char) : Nat → List Ins → List Char
  | pos, [] => src.drop pos
  | pos, i :: is => (src.drop pos).take (i.start - pos) ++ i.text ++ apply src i.stop is

/-- Insertions in order, none inside what an earlier one replaces. -/
def Ordered : Nat → List Ins → Prop
  | _, [] => True
  | pos, i :: is => pos ≤ i.start ∧ Ordered i.stop is

theorem apply_no_overlap (src : List Char) (pos : Nat) (is : List Ins) (h : Ordered pos is) :
    applySkip src pos is = apply src pos is := by
  induction is generalizing pos with
  | nil => rfl
  | cons i is ih =>
    obtain ⟨hle, hrest⟩ := h
    simp only [applySkip, apply, show ¬ i.start < pos by omega, ite_false, ih i.stop hrest]

/-! ## Walking a type -/

/-- A type as `nameable` sees it: whether its own name (or kind) can be
written, and the types it is made of (type arguments, elements, fields,
parameters). A type refers to itself only through a name, which `nameable`
does not look into: the walk is over a tree. -/
inductive Ty where
  | mk (ok : Bool) (parts : List Ty)

open Classical in
noncomputable instance : DecidableEq Ty := fun a b => Classical.propDecidable (a = b)

def Ty.size : Ty → Nat
  | .mk _ parts => 1 + sizes parts
where
  sizes : List Ty → Nat
    | [] => 0
    | t :: ts => t.size + sizes ts

mutual
/-- `nameable` now. -/
def nameable : Ty → Bool
  | .mk ok parts => ok && allNameable parts

def allNameable : List Ty → Bool
  | [] => true
  | t :: ts => nameable t && allNameable ts
end

mutual
/-- `nameable` before: a type seen already counts as nameable; the set
grows as the walk goes (siblings see each other's). -/
noncomputable def nameableSeen (seen : List Ty) : Ty → Bool × List Ty
  | t@(.mk ok parts) =>
    if t ∈ seen then (true, seen)
    else if ok then allSeen (t :: seen) parts
    else (false, t :: seen)

noncomputable def allSeen (seen : List Ty) : List Ty → Bool × List Ty
  | [] => (true, seen)
  | t :: ts =>
    match nameableSeen seen t with
    | (true, s) => allSeen s ts
    | (false, s) => (false, s)
end

/-- What is in the set: types already found nameable, and the types the
walk is inside of, all bigger than what it walks into. -/
def Good (seen : List Ty) (n : Nat) : Prop := ∀ u ∈ seen, nameable u = true ∨ n < u.size

theorem Good.mono {seen : List Ty} {n m : Nat} (h : Good seen n) (hm : m ≤ n) : Good seen m :=
  fun u hu => (h u hu).elim Or.inl (fun hl => Or.inr (by omega))

theorem size_pos (t : Ty) : 0 < t.size := by
  cases t; simp only [Ty.size]; omega

theorem sizes_cons (t : Ty) (ts : List Ty) : Ty.size.sizes (t :: ts) = t.size + Ty.size.sizes ts := rfl

mutual
theorem nameableSeen_spec (t : Ty) (seen : List Ty) (h : Good seen t.size) :
    (nameableSeen seen t).1 = nameable t ∧
    (∀ u ∈ (nameableSeen seen t).2, u ∈ seen ∨ nameable u = true ∨ (nameableSeen seen t).1 = false) := by
  match t with
  | .mk ok parts =>
    simp only [nameableSeen]
    split
    · next hin =>
      rcases h _ hin with hn | hs
      · exact ⟨hn.symm, fun u hu => Or.inl hu⟩
      · omega
    · split
      · next hok =>
        subst hok
        have hg : Good (Ty.mk true parts :: seen) (Ty.size.sizes parts) := by
          intro u hu
          rcases List.mem_cons.mp hu with rfl | hu
          · right; simp [Ty.size]
          · exact (h u hu).elim Or.inl (fun hl => Or.inr (by simp [Ty.size] at hl ⊢; omega))
        obtain ⟨h1, h2⟩ := allSeen_spec parts _ hg
        refine ⟨h1.trans (by simp [nameable]), ?_⟩
        intro u hu
        rcases h2 u hu with hu | hu | hu
        · rcases List.mem_cons.mp hu with rfl | hu
          · by_cases hp : allNameable parts = true
            · right; left; simp [nameable, hp]
            · right; right; rw [h1]; simpa using hp
          · left; exact hu
        · right; left; exact hu
        · right; right; exact hu
      · next hok =>
        simp only [Bool.not_eq_true] at hok
        refine ⟨by simp [nameable, hok], ?_⟩
        intro u hu
        right; right; rfl
termination_by 2 * t.size
decreasing_by all_goals (simp_wf; simp only [Ty.size]; omega)

theorem allSeen_spec (ts : List Ty) (seen : List Ty) (h : Good seen (Ty.size.sizes ts)) :
    (allSeen seen ts).1 = allNameable ts ∧
    (∀ u ∈ (allSeen seen ts).2, u ∈ seen ∨ nameable u = true ∨ (allSeen seen ts).1 = false) := by
  match ts with
  | [] => exact ⟨rfl, fun u hu => Or.inl hu⟩
  | t :: rest =>
    have ht : Good seen t.size := h.mono (by rw [sizes_cons]; omega)
    obtain ⟨e1, e2⟩ := nameableSeen_spec t seen ht
    simp only [allSeen]
    split
    · next s hs =>
      rw [hs] at e1 e2
      simp only at e1 e2
      have hg : Good s (Ty.size.sizes rest) := by
        intro u hu
        rcases e2 u hu with hu | hu | hu
        · exact (h u hu).elim Or.inl (fun hl => Or.inr (by rw [sizes_cons] at hl; omega))
        · exact Or.inl hu
        · exact absurd hu (by simp)
      obtain ⟨r1, r2⟩ := allSeen_spec rest s hg
      refine ⟨by simp [allNameable, ← e1, r1], ?_⟩
      intro u hu
      rcases r2 u hu with hu | hu | hu
      · rcases e2 u hu with hu | hu | hu
        · left; exact hu
        · right; left; exact hu
        · exact absurd hu (by simp)
      · right; left; exact hu
      · right; right; exact hu
    · next s hs =>
      rw [hs] at e1
      simp only at e1
      refine ⟨by simp [allNameable, ← e1], ?_⟩
      intro u hu
      right; right; rfl
termination_by 2 * Ty.size.sizes ts + 1
decreasing_by
  all_goals simp_wf
  all_goals (have := size_pos t; rw [sizes_cons]; omega)
end

/-- The set of types seen changes nothing: starting from none, the walk
gives what `nameable` does. -/
theorem nameableSeen_eq (t : Ty) : (nameableSeen [] t).1 = nameable t :=
  (nameableSeen_spec t [] (by intro u hu; simp at hu)).1

/-! ## The variants of FnValue

A call of `add` adds a variant or not (a value the function returns
already, or a literal mutant's); `adds` are those outcomes in order. -/

/-- The number of variants each call of `add` sees, starting from `n`. -/
def seen : Nat → List Bool → List Nat
  | _, [] => []
  | n, b :: bs => n :: seen (n + b.toNat) bs

theorem seen_lt (n : Nat) (bs : List Bool) : ∀ m ∈ seen n bs, m < n + bs.length := by
  induction bs generalizing n with
  | nil => simp [seen]
  | cons b bs ih =>
    intro m hm
    have hb : b.toNat ≤ 1 := by cases b <;> decide
    simp only [seen, List.mem_cons] at hm
    rcases hm with rfl | hm
    · simp
    · have := ih _ m hm
      simp only [List.length_cons]
      omega

/-- One call per candidate, three at most (or the two of a lone error
result): each sees fewer than three variants. -/
theorem seen_lt_three (bs : List Bool) (h : bs.length ≤ 3) : ∀ m ∈ seen 0 bs, m < 3 := by
  intro m hm
  have := seen_lt 0 bs m hm
  omega

/-- The loop over the candidates with an error last, from `n` variants: the
numbers its calls see, and the number it ends with. It stops once two were
added. -/
def errLoop : Nat → List Bool → List Nat × Nat
  | n, [] => ([], n)
  | n, b :: bs =>
    if 2 ≤ n + b.toNat then ([n], n + b.toNat)
    else (n :: (errLoop (n + b.toNat) bs).1, (errLoop (n + b.toNat) bs).2)

theorem errLoop_le (n : Nat) (hn : n ≤ 1) (bs : List Bool) :
    (∀ m ∈ (errLoop n bs).1, m ≤ 1) ∧ (errLoop n bs).2 ≤ 2 := by
  induction bs generalizing n with
  | nil => exact ⟨by simp [errLoop], by simp only [errLoop]; omega⟩
  | cons b bs ih =>
    have hb : b.toNat ≤ 1 := by cases b <;> decide
    by_cases h : 2 ≤ n + b.toNat
    · simp only [errLoop, h, ↓reduceIte]
      refine ⟨fun m hm => ?_, by omega⟩
      simp only [List.mem_singleton] at hm
      omega
    · simp only [errLoop, h, ↓reduceIte]
      obtain ⟨h1, h2⟩ := ih (n + b.toNat) (by omega)
      refine ⟨fun m hm => ?_, h2⟩
      simp only [List.mem_cons] at hm
      rcases hm with rfl | hm
      · exact hn
      · exact h1 m hm

/-- With an error last: the loop's calls, and the call for the error after
it, each see fewer than three variants. -/
theorem errLoop_lt_three (bs : List Bool) :
    (∀ m ∈ (errLoop 0 bs).1, m < 3) ∧ (errLoop 0 bs).2 < 3 := by
  obtain ⟨h1, h2⟩ := errLoop_le 0 (by omega) bs
  exact ⟨fun m hm => by have := h1 m hm; omega, by omega⟩

end GomutatorSpec.Impossible
