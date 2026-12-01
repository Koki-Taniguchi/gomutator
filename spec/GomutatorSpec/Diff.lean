/-!
# `--since`: which mutants a diff touches

`gitdiff.Parse` turns the hunks of `git diff -U0 --inter-hunk-context=0
--no-textconv --text <ref>` (no line of context, so a hunk's lines are the
changed ones, numbered as in the file and not in a textconv filter's output,
whatever `GIT_DIFF_OPTS` says; `Diff` takes a changed file with a clean
filter, and a link whose hunk is the name it holds, as changed all over) into line
ranges on the new side, and a mutant is in scope when its lines `[a, b]` share a line
with a range (`Changes.Touches`). A hunk that only removes lines
(`+start,0`) marks the lines around the gap. Function-value mutants span the
whole function, so any change inside a function puts them in scope.
-/

namespace GomutatorSpec

/-- The new side of a hunk header `@@ -… +start,count @@`. -/
structure Hunk where
  start : Nat
  count : Nat

/-- The lines `Parse` records for a hunk. -/
def Hunk.range (h : Hunk) : Nat × Nat :=
  if h.count = 0 then (h.start, h.start + 1) else (h.start, h.start + h.count - 1)

theorem Hunk.range_le (h : Hunk) : h.range.1 ≤ h.range.2 := by
  unfold Hunk.range; split <;> simp <;> omega

/-- `Changes.Touches`. -/
def touches (rs : List (Nat × Nat)) (a b : Nat) : Bool :=
  rs.any (fun r => decide (r.1 ≤ b) && decide (a ≤ r.2))

/-- A mutant is in scope exactly when one of its lines changed. -/
theorem touches_iff (rs : List (Nat × Nat)) (a b : Nat) (hab : a ≤ b)
    (hr : ∀ r ∈ rs, r.1 ≤ r.2) :
    touches rs a b = true ↔ ∃ r ∈ rs, ∃ l, a ≤ l ∧ l ≤ b ∧ r.1 ≤ l ∧ l ≤ r.2 := by
  simp only [touches, List.any_eq_true, Bool.and_eq_true, decide_eq_true_eq]
  constructor
  · rintro ⟨r, hm, h1, h2⟩
    have := hr r hm
    exact ⟨r, hm, max a r.1, by omega, by omega, by omega, by omega⟩
  · rintro ⟨r, hm, l, h1, h2, h3, h4⟩
    exact ⟨r, hm, by omega, by omega⟩

/-- A line the diff adds is in scope for every mutant that spans it. -/
theorem added_line_touches (h : Hunk) (l a b : Nat)
    (hl : h.start ≤ l ∧ l < h.start + h.count) (hab : a ≤ l ∧ l ≤ b) :
    touches [h.range] a b = true := by
  simp only [touches, Hunk.range, List.any_cons, List.any_nil, Bool.or_false,
    Bool.and_eq_true, decide_eq_true_eq]
  split <;> simp <;> omega

end GomutatorSpec
