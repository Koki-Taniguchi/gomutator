/-!
# What a mutant's runs enter beyond the fingerprints

`Cache` folds into `fp` what a mutant's runs enter beyond what the tests'
fingerprints hash. Here that is made explicit. A test's fingerprint hashes
the inputs it ran without a mutant (`ran`: functions, and files and
environment variables its binary read). With a mutant active it can run
more (`enters`: a branch the mutant turns). The verdict keeps, with their
hashes, the inputs the runs entered that the fingerprints do not hash
(`MutantState.Entered` for functions, `MutantState.Reads` for what they
read), and is reused only while those are the same.

A survivor is reused by any of its covering tests that are left: fewer tests
kill no more. So an input counts as hashed by the fingerprints only if every
covering test's fingerprint hashes it (`knownAll`, `enteredBeyond` and
`readsBeyond` in exec.go): `survivor_reuse_sound`. An input any covering
test's fingerprint hashes (`knownAny`, the union) is not enough: when that
test is gone, nothing checks it (`union_unsound`).

A run that wrote none of what it entered (the runtime did not start), or
whose reads the test log may miss (it ended before `m.Run()` returned,
started an instrumented process, or exited with a code `TestMain` set after
`m.Run()`), keeps `Blind`, and its verdict is not reused: the inputs it
entered or read are unknown.
-/

namespace GomutatorSpec.Entered

variable {M T F : Type} [DecidableEq T] [DecidableEq F]

structure World (M T F : Type) where
  hash : F → Nat
  ran : T → List F
  enters : M → T → List F
  cov : M → List T
  fails : M → T → Bool

/-- A test's fingerprint: the inputs it ran, with their hashes. -/
def World.fp (w : World M T F) (t : T) : List (F × Nat) := (w.ran t).map fun f => (f, w.hash f)

/-- The hashes are adequate: a test runs the same inputs and its outcome
against a mutant is the same while the hashes of what it ran, without the
mutant and with it, are. -/
def Adequate (w w' : World M T F) : Prop :=
  ∀ m t, w.ran t = w'.ran t → (∀ f ∈ w.ran t ++ w.enters m t, w.hash f = w'.hash f) →
    w.fails m t = w'.fails m t

/-- A stored survivor: its covering tests with their fingerprints, and the
inputs entered beyond them with their hashes. -/
structure Survivor (T F : Type) where
  covering : List (T × List (F × Nat))
  entered : List (F × Nat)

/-- An input every covering test's fingerprint hashes (the intersection). -/
def knownAll (w : World M T F) (m : M) (f : F) : Bool := (w.cov m).all fun t => decide (f ∈ w.ran t)

/-- An input some covering test's fingerprint hashes (the union). -/
def knownAny (w : World M T F) (m : M) (f : F) : Bool := (w.cov m).any fun t => decide (f ∈ w.ran t)

/-- What `runJob` stores for a survivor, given which inputs count as hashed. -/
def record (known : F → Bool) (w : World M T F) (m : M) : Survivor T F :=
  ⟨(w.cov m).map (fun t => (t, w.fp t)),
    (((w.cov m).flatMap (w.enters m)).filter (fun f => !known f)).map (fun f => (f, w.hash f))⟩

/-- `reusable` for a survivor: every test that covers it now is one it
survived, with the same fingerprint, and what its runs entered beyond the
fingerprints has the same hashes. -/
def reusable (w : World M T F) (m : M) (st : Survivor T F) : Bool :=
  (w.cov m).all (fun t => decide ((t, w.fp t) ∈ st.covering)) &&
    st.entered.all (fun e => w.hash e.1 == e.2)

omit [DecidableEq T] [DecidableEq F] in
theorem fp_eq {w w' : World M T F} {t : T} (h : w.fp t = w'.fp t) :
    w.ran t = w'.ran t ∧ ∀ f ∈ w.ran t, w.hash f = w'.hash f := by
  have hr : w.ran t = w'.ran t := by
    have := congrArg (List.map Prod.fst) h
    simpa [World.fp, List.map_map, Function.comp_def] using this
  refine ⟨hr, fun f hf => ?_⟩
  have hm : (f, w.hash f) ∈ w'.fp t := h ▸ List.mem_map_of_mem hf
  simp only [World.fp, List.mem_map, Prod.mk.injEq] at hm
  obtain ⟨_, _, rfl, he⟩ := hm
  exact he.symm

omit [DecidableEq T] [DecidableEq F] in
theorem mem_fps {l : List T} {fp : T → List (F × Nat)} {t : T} {x : List (F × Nat)} :
    (t, x) ∈ l.map (fun t => (t, fp t)) ↔ t ∈ l ∧ fp t = x := by
  simp only [List.mem_map, Prod.mk.injEq]
  constructor
  · rintro ⟨t', ht', rfl, rfl⟩; exact ⟨ht', rfl⟩
  · rintro ⟨ht, rfl⟩; exact ⟨t, ht, rfl, rfl⟩

/-- Reusing a survivor recorded against the intersection is sound: every
test that covers it now still passes. -/
theorem survivor_reuse_sound {w w' : World M T F} {m : M}
    (had : Adequate w w') (hsurv : ∀ t ∈ w.cov m, w.fails m t = false)
    (hre : reusable w' m (record (knownAll w m) w m) = true) :
    ∀ t ∈ w'.cov m, w'.fails m t = false := by
  intro t ht
  simp only [reusable, record, Bool.and_eq_true, List.all_eq_true, beq_iff_eq] at hre
  obtain ⟨hcov, hent⟩ := hre
  obtain ⟨htw, hfp⟩ := mem_fps.mp (of_decide_eq_true (hcov t ht))
  obtain ⟨hran, hhash⟩ := fp_eq hfp
  rw [← had m t hran ?_]
  · exact hsurv t htw
  intro f hf
  rcases List.mem_append.mp hf with hf | hf
  · exact hhash f hf
  · by_cases hk : knownAll w m f = true
    · simp only [knownAll, List.all_eq_true, decide_eq_true_eq] at hk
      exact hhash f (hk t htw)
    · have := hent (f, w.hash f) (by
        simp only [List.mem_map, List.mem_filter, List.mem_flatMap, Prod.mk.injEq]
        exact ⟨f, ⟨⟨t, htw, hf⟩, by simpa using hk⟩, rfl, rfl⟩)
      exact this.symm

/-- Recording more than a run entered keeps the hashes adequate: where the
records of a run that ended at a panic come from a run that recovers it
(`recordPanic` in exec.go), the same run up to the panic and more after it,
the inputs kept with the verdict are a superset of what decided it. -/
theorem adequate_of_superset {w w' : World M T F} {e : M → T → List F}
    (had : Adequate w w') (hsub : ∀ m t, ∀ f ∈ w.enters m t, f ∈ e m t) :
    Adequate { w with enters := e } w' := by
  intro m t hran hh
  exact had m t hran fun f hf => by
    rcases List.mem_append.mp hf with hf | hf
    · exact hh f (List.mem_append_left _ hf)
    · exact hh f (List.mem_append_right _ (hsub m t f hf))

/-- So a survivor recorded with such a superset is reused soundly too. -/
theorem survivor_reuse_sound_of_superset {w w' : World M T F} {m : M} {e : M → T → List F}
    (had : Adequate w w') (hsub : ∀ m t, ∀ f ∈ w.enters m t, f ∈ e m t)
    (hsurv : ∀ t ∈ w.cov m, w.fails m t = false)
    (hre : reusable w' m (record (knownAll { w with enters := e } m) { w with enters := e } m) = true) :
    ∀ t ∈ w'.cov m, w'.fails m t = false :=
  survivor_reuse_sound (w := { w with enters := e }) (adequate_of_superset had hsub) hsurv hre

/-- Against the union it is not: test `A` reaches the mutant, which takes it
into `f`; test `B` ran `f`, so the record leaves `f` out. Once `B` is gone
and `f` changed, `A` kills the mutant, yet the survivor is reused. -/
theorem union_unsound :
    ∃ (w w' : World Unit Bool Unit), Adequate w w' ∧ (∀ t ∈ w.cov (), w.fails () t = false) ∧
      reusable w' () (record (knownAny w ()) w ()) = true ∧ w'.fails () false = true ∧ false ∈ w'.cov () := by
  refine ⟨⟨fun _ => 0, fun t => if t then [()] else [], fun _ t => if t then [] else [()],
      fun _ => [false, true], fun _ _ => false⟩,
    ⟨fun _ => 1, fun t => if t then [()] else [], fun _ _ => [], fun _ => [false], fun _ _ => true⟩,
    ?_, ?_, ?_, rfl, by simp⟩
  · intro m t _ hh
    cases t <;> simp at hh
  · intro t _; rfl
  · decide

end GomutatorSpec.Entered
