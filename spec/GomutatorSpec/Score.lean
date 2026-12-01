/-!
# The score

`report.Count` splits the in-scope mutants by where the tests stopped short
and reports `score = reach × strength`: reach is the share of valid mutants
some test runs, strength the share of those detected. Compile errors and
pending mutants are not valid. (The report rounds each percentage to 0.1 on
its own, so the printed numbers can be off by the rounding.)
-/

namespace GomutatorSpec

structure Counts where
  killed : Nat
  timeout : Nat
  notDetected : Nat
  notInfected : Nat
  notReached : Nat

namespace Counts

def detected (c : Counts) : Nat := c.killed + c.timeout
def reached (c : Counts) : Nat := c.detected + c.notDetected + c.notInfected
def valid (c : Counts) : Nat := c.reached + c.notReached

def score (c : Counts) : Rat := c.detected / c.valid
def reach (c : Counts) : Rat := c.reached / c.valid
def strength (c : Counts) : Rat := c.detected / c.reached

theorem detected_le_reached (c : Counts) : c.detected ≤ c.reached := by
  simp only [reached]; omega

theorem reached_le_valid (c : Counts) : c.reached ≤ c.valid := by
  simp only [valid]; omega

/-- `score = reach × strength`, also when nothing is reached (`x / 0 = 0`). -/
theorem score_eq_reach_mul_strength (c : Counts) : c.score = c.reach * c.strength := by
  simp only [score, reach, strength]
  by_cases h : (c.reached : Rat) = 0
  · have hd : (c.detected : Rat) = 0 := by
      have := c.detected_le_reached
      have h' : c.reached = 0 := by exact_mod_cast h
      have : c.detected = 0 := by omega
      simp [this]
    rw [h, hd]; grind
  · grind

/-- `--min-score` with the decimal `p/q` (a percentage, `64.4` is `644/10`) passes when there is
no valid mutant, or when the detected share is at least it, compared exactly
as `main.go` does with `big.Rat`: `p · valid ≤ 100 · detected · q`. -/
def passes (c : Counts) (p q : Nat) : Bool := c.valid == 0 || decide (p * c.valid ≤ 100 * c.detected * q)

theorem div_le_div (a b q v : Rat) (hq : 0 < q) (hv : 0 < v) :
    a * v ≤ b * q ↔ a / q ≤ b / v := by
  have hq1 : q * q⁻¹ = 1 := Rat.mul_inv_cancel q (by grind)
  have hv1 : v * v⁻¹ = 1 := Rat.mul_inv_cancel v (by grind)
  have hqi : 0 ≤ q⁻¹ := Rat.le_of_lt (Rat.inv_pos.mpr hq)
  have hvi : 0 ≤ v⁻¹ := Rat.le_of_lt (Rat.inv_pos.mpr hv)
  simp only [Rat.div_def]
  constructor
  · intro h
    have := Rat.mul_le_mul_of_nonneg_left h (Rat.mul_nonneg hqi hvi)
    grind
  · intro h
    have := Rat.mul_le_mul_of_nonneg_left h (Rat.mul_nonneg (Rat.le_of_lt hq) (Rat.le_of_lt hv))
    grind

/-- That is the score against the threshold. -/
theorem passes_iff (c : Counts) (p q : Nat) (hq : 0 < q) (hv : 0 < c.valid) :
    passes c p q = true ↔ (p : Rat) / q ≤ 100 * c.score := by
  have hv' : c.valid ≠ 0 := by omega
  simp only [passes, score, Bool.or_eq_true, beq_iff_eq, hv', false_or, decide_eq_true_eq]
  have e : (100 : Rat) * (c.detected / c.valid) = (100 * c.detected) / c.valid := by
    simp only [Rat.div_def]; grind
  rw [e, ← div_le_div _ _ _ _ (by exact_mod_cast hq) (by exact_mod_cast hv)]
  constructor
  · intro h; exact_mod_cast h
  · intro h; exact_mod_cast h

/-- 161 of 250 detected is 64.4% exactly: `--min-score 64.4` passes, where
`64.4 × 250` in float64 is `16100.000000000002 > 16100`. -/
theorem passes_exact : passes ⟨161, 0, 89, 0, 0⟩ 644 10 = true ∧ passes ⟨160, 0, 90, 0, 0⟩ 644 10 = false := by
  decide

end Counts

end GomutatorSpec
