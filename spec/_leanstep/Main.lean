import GomutatorSpec.Cache
import LeanStep

open GomutatorSpec

/-- What one run of gomutator sees of a mutant. Tests are numbered; `fps`
holds their fingerprints. A test fails by the hashes alone, which is the
`Adequate` assumption. -/
structure Run where
  scopeHash : Nat
  fps : List Nat
  weak : Bool
  reach : List Nat
  infect : List Nat
  inScope : Bool
  deriving Lean.FromJson

def Run.world (r : Run) : World Unit Nat where
  scopeHash _ := r.scopeHash
  fp t := r.fps.getD t 0
  reach _ := r.reach
  infect _ := r.infect
  weak _ := r.weak
  fails _ t := (r.scopeHash + r.fps.getD t 0) % 2 == 1

/-- What running the mutant stores (`Recorded`). -/
def Run.result (r : Run) : MState Nat :=
  let w := r.world
  let killer := (w.cov ()).find? (w.fails ())
  ⟨if killer.isSome then .killed else .survived, r.scopeHash, killer, (w.cov ()).map fun t => (t, w.fp t)⟩

deriving instance Lean.ToJson for Verdict

structure Answer where
  status : Verdict
  killer : Option Nat
  deriving Lean.ToJson

def main : List String → IO UInt32
  | ["cache"] => LeanStep.serve none fun old (r : Run) =>
    let new := stepFixed r.world () r.inScope old r.result
    (new, new.map fun s => Answer.mk s.status s.killer)
  | args => do IO.eprintln s!"unknown model {args}"; return 1
