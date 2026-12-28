/-!
# Reusing verdicts

A verdict is kept with the hash of the mutant's function and the
fingerprints of the tests that ran it (`MutantState` in
internal/engine/snapshot.go), and reused while they still match
(`reusable` in exec.go). This is sound under one assumption about the hashes,
`Adequate`: a test's outcome against a mutant is a function of the mutant's
function and of what the test's fingerprint hashes (with the functions the
mutant's runs entered beyond it, `MutantState.Entered`, folded into `fp`). Everything else the
outcome depends on (environment, services, files outside testdata) is
outside the model; `--cache-key` is how a user brings it in.

`World` is everything a run observes. `cov` is the tests the dry run found
to cover the mutant: those that infect it for a weak mutant, those that reach
it otherwise. Weak.lean shows that no other test can kill it, so the true
verdict is decided by `cov` alone (`World.killed`).
-/

namespace GomutatorSpec

variable {M T : Type} [DecidableEq T]

structure World (M T : Type) where
  scopeHash : M → Nat
  fp : T → Nat
  reach : M → List T
  infect : M → List T
  weak : M → Bool
  fails : M → T → Bool

/-- The tests a mutant runs against (`cands` in exec.go). -/
def World.cov (w : World M T) (m : M) : List T :=
  if w.weak m then w.infect m else w.reach m

/-- Whether some covering test kills the mutant. -/
def World.killed (w : World M T) (m : M) : Bool := (w.cov m).any (w.fails m)

/-- The hashes are adequate between two runs: equal hashes, equal outcomes. -/
def Adequate (w w' : World M T) : Prop :=
  ∀ m t, w.scopeHash m = w'.scopeHash m → w.fp t = w'.fp t → w.fails m t = w'.fails m t

/-- Stored verdicts. `Killed`, `Survived` come from running the mutant;
`NoCoverage` and "not infected" are decided from coverage alone. -/
inductive Verdict where
  | killed
  | survived
  | noCoverage
  | notInfected
  deriving DecidableEq

structure MState (T : Type) where
  status : Verdict
  scopeHash : Nat
  killer : Option T
  /-- Every covering test with its fingerprint at the time. -/
  covering : List (T × Nat)

/-- What `runJob` stores after running mutant `m` in world `w`. -/
def Recorded (w : World M T) (m : M) (st : MState T) : Prop :=
  st.scopeHash = w.scopeHash m ∧
  st.covering = (w.cov m).map (fun t => (t, w.fp t)) ∧
  (st.status = .killed → ∃ k, st.killer = some k ∧ k ∈ w.cov m ∧ w.fails m k = true) ∧
  (st.status = .survived → ∀ t ∈ w.cov m, w.fails m t = false)

/-- `reusable` in exec.go: same function; for a kill, the killer still covers
the mutant with the same fingerprint; for a survivor, every covering test is
one it survived, with the same fingerprint (fewer tests kill no more, so a
run on fewer packages reuses it). -/
def reusable (w : World M T) (m : M) (st : MState T) : Bool :=
  st.scopeHash == w.scopeHash m &&
    match st.status, st.killer with
    | .killed, some k => decide (k ∈ w.cov m) && decide ((k, w.fp k) ∈ st.covering)
    | .survived, _ => (w.cov m).all (fun t => decide ((t, w.fp t) ∈ st.covering))
    | _, _ => false

omit [DecidableEq T] in
theorem mem_covering {l : List T} {fp : T → Nat} {t : T} {x : Nat} :
    (t, x) ∈ l.map (fun t => (t, fp t)) ↔ t ∈ l ∧ fp t = x := by
  simp only [List.mem_map, Prod.mk.injEq]
  constructor
  · rintro ⟨t', ht', rfl, rfl⟩; exact ⟨ht', rfl⟩
  · rintro ⟨ht, rfl⟩; exact ⟨t, ht, rfl, rfl⟩

/-- Reuse is sound: a reused verdict is the verdict a run would give now. -/
theorem reuse_sound {w0 w : World M T} {m : M} {st : MState T}
    (had : Adequate w0 w) (hrec : Recorded w0 m st) (hre : reusable w m st = true) :
    (st.status = .killed ∧ w.killed m = true) ∨ (st.status = .survived ∧ w.killed m = false) := by
  obtain ⟨hsh, hcov, hk, hs⟩ := hrec
  simp only [reusable, Bool.and_eq_true, beq_iff_eq] at hre
  obtain ⟨hsh', hrest⟩ := hre
  have hscope : w0.scopeHash m = w.scopeHash m := by rw [← hsh, hsh']
  cases hst : st.status with
  | killed =>
    left
    refine ⟨rfl, ?_⟩
    obtain ⟨k, hkk, hkcov, hkf⟩ := hk hst
    rw [hst, hkk] at hrest
    simp only [Bool.and_eq_true, decide_eq_true_eq] at hrest
    obtain ⟨hkw, hkc⟩ := hrest
    rw [hcov, mem_covering] at hkc
    simp only [World.killed, List.any_eq_true]
    exact ⟨k, hkw, by rw [← had m k hscope hkc.2]; exact hkf⟩
  | survived =>
    right
    refine ⟨rfl, ?_⟩
    rw [hst] at hrest
    simp only [List.all_eq_true, decide_eq_true_eq] at hrest
    have hall := hrest
    simp only [World.killed, List.any_eq_false, Bool.not_eq_true]
    intro t ht
    have := hall t ht
    rw [hcov, mem_covering] at this
    rw [← had m t hscope this.2]
    exact hs hst t this.1
  | noCoverage => rw [hst] at hrest; simp at hrest
  | notInfected => rw [hst] at hrest; simp at hrest

/-!
## Decided verdicts and the shortcut

When nothing changed since the last run (`Snapshot.Inputs`), the run reports
the stored verdicts after checking them (`cachedVerdicts`); it trusts a
stored `NoCoverage` or "not infected" as it is. That is right only if the
snapshot keeps `Consistent`: such a verdict agrees with the coverage of the
inputs the snapshot was written for.
-/

def noCov : MState T := ⟨.noCoverage, 0, none, []⟩
def notInf : MState T := ⟨.notInfected, 0, none, []⟩

/-- The decided verdicts of `st` agree with the coverage of `w`. -/
def Consistent (w : World M T) (m : M) : Option (MState T) → Prop
  | some st =>
    (st.status = .noCoverage → w.reach m = []) ∧
    (st.status = .notInfected → w.weak m = true ∧ w.infect m = [])
  | none => True

/-- One mutant's step of `execute` as written: decided from coverage, reused,
left as it was when out of scope (`--since`, `--only`), or run. -/
def step (w : World M T) (m : M) (inScope : Bool) (old : Option (MState T))
    (run : MState T) : Option (MState T) :=
  if w.reach m = [] then some noCov
  else if w.weak m && w.infect m = [] then some notInf
  else match old with
    | some o => if reusable w m o then some o else if inScope then some run else some o
    | none => if inScope then some run else none

/-- `step` breaks `Consistent`: a `NoCoverage` from an older run, out of scope
now that a test reaches the mutant, is kept, and the next run's shortcut
reports it. (A test added outside the diff of a `--since` run, then a full
run with no change.) -/
theorem step_inconsistent :
    ∃ (w : World Unit Unit) (old : MState Unit) (run : MState Unit),
      ¬ Consistent w () (step w () false (some old) run) := by
  refine ⟨⟨fun _ => 0, fun _ => 0, fun _ => [()], fun _ => [()], fun _ => false,
    fun _ _ => true⟩, noCov, noCov, ?_⟩
  simp [step, Consistent, reusable, noCov]

/-- The fix, in the order of `classify` in verdict.go: out of scope is decided
before the coverage, and keeps only verdicts that came from running. -/
def stepFixed (w : World M T) (m : M) (inScope : Bool) (old : Option (MState T))
    (run : MState T) : Option (MState T) :=
  if inScope then
    if w.reach m = [] then some noCov
    else if w.weak m && w.infect m = [] then some notInf
    else match old with
      | some o => if reusable w m o then some o else some run
      | none => some run
  else match old with
    | some o => if o.status = .killed ∨ o.status = .survived then some o else none
    | none => none

theorem stepFixed_consistent (w : World M T) (m : M) (inScope : Bool)
    (old : Option (MState T)) (run : MState T)
    (hrun : run.status = .killed ∨ run.status = .survived) :
    Consistent w m (stepFixed w m inScope old run) := by
  have hr : ∀ st : MState T, (st.status = .killed ∨ st.status = .survived) →
      Consistent w m (some st) := by
    intro st hst
    rcases hst with hst | hst <;> simp [Consistent, hst]
  unfold stepFixed
  split
  · split
    · next h => simp [Consistent, noCov, h]
    · split
      · next h => simp_all [Consistent, notInf]
      · split
        · next o =>
          split
          · next hre =>
            apply hr
            simp only [reusable, Bool.and_eq_true] at hre
            obtain ⟨_, hre⟩ := hre
            split at hre <;> simp_all
          · exact hr run hrun
        · exact hr run hrun
  · split
    · split
      · next ho => exact hr _ ho
      · trivial
    · trivial

end GomutatorSpec
