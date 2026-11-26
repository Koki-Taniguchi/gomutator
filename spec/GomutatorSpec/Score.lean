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

end Counts

end GomutatorSpec
