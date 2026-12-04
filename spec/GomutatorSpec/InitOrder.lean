/-!
# The order of initialization

Go initializes the packages of a program, and the variables of a package, in
an order a test can see (a registry another package's `init` filled, a
variable set from another's). What gomutator adds to a build must not change
it: a verdict would be of another program.

Both orders are computed the same way. Of the ones left, take the least that
waits for none (`next`), again and again (`Run`):

* the linker orders the packages that have something to initialize by their
  imports, and takes the least path among those whose imports are done
  (cmd/link, inittask.go);
* the compiler orders a package's variables by what their initializations
  use, through the functions they call too, and takes the first declared
  among those that wait for none (the language specification, "Package
  initialization").

Numbers stand for the paths in their order, or for the places of the
declarations. What gomutator adds, and why the order of the rest is kept:

* The runtime's package has nothing to initialize, nor do its imports: it is
  no package of the linker's order at all (`rtsrc`, `TestNoInitTask`).
* An import of a package the importer waits for already, through its other
  imports: `syscall` for the call that gives the runtime the system calls,
  `os` and `testing` for the `TestMain` gomutator adds, the packages of the
  types the instrumented code names (`edge_kept`).
* The host, imported by a new external test package: no package of the
  program waits for either (`added_kept`). The binary's `main` does, and is
  the last in any case: every package is among its imports; it is not in
  the model.
* The call of `Sys` in a command without tests, which no test binary links
  (`TestGivesSys`): the importer is the binary's `main`, and none of the
  program's packages waits for those `syscall` brings (`added_kept`).
* The host, imported by a test package that exists (the external one, or
  the package itself as its tests build it, where a package the binary
  links has the external one's import path or that one imports too
  little): it waits only for packages its importer waits for already (the
  engine refuses the others, `TestHostNotAdded`), nothing else waits for
  it, and no package the binary links is between the importer and it
  (`host_between`; `host_kept` where it is before the importer). A package
  between them would go before the importer (`between_changes`). The order
  is of the names of the init tasks, which are not the import paths
  (`TestLinkPrefix`); the engine places the host by them (`pickHost`,
  `TestPickHost`, `TestHostPlaces`) or refuses.
* The variables of the instrumented files, and the call of `Sys`: they wait
  for nothing and are declared before every variable of the package
  (`front_kept`), in a file of their own whose name sorts before those of
  the package's files (`declsName`). Declared anywhere else, a variable that
  waits for one of
  them lets a later one go first (`late_changes`).

`TestInitOrderKept` (the type checker's order of the variables) and
`TestInitOrderOfBinaries` (the runtime's trace of real binaries) check the
conclusions on what the toolchain does.
-/

namespace GomutatorSpec.InitOrder

/-- What each one waits for. -/
abbrev Deps := Nat → List Nat

/-- Whether all that `n` waits for are done. -/
def ready (deps : Deps) (done : List Nat) (n : Nat) : Bool :=
  (deps n).all fun d => done.contains d

/-- The least of `left` that is ready. -/
def next (deps : Deps) (done : List Nat) : List Nat → Option Nat
  | [] => none
  | n :: rest =>
    match next deps done rest with
    | some m => if ready deps done n && decide (n < m) then some n else some m
    | none => if ready deps done n then some n else none

/-- The order: from `left`, with `done` initialized already. -/
inductive Run (deps : Deps) : List Nat → List Nat → List Nat → Prop
  | stop {left done : List Nat} : next deps done left = none → Run deps left done []
  | step {left done out : List Nat} {n : Nat} : next deps done left = some n →
      Run deps (left.erase n) (n :: done) out → Run deps left done (n :: out)

theorem ready_iff {deps : Deps} {done : List Nat} {n : Nat} :
    ready deps done n = true ↔ ∀ d ∈ deps n, d ∈ done := by
  simp [ready, List.all_eq_true]

theorem next_none {deps : Deps} {done : List Nat} :
    ∀ {l : List Nat}, next deps done l = none ↔ ∀ m ∈ l, ready deps done m = false
  | [] => by simp [next]
  | n :: rest => by
    have ih := @next_none deps done rest
    cases h : next deps done rest with
    | some m =>
      have : ¬ ∀ m ∈ rest, ready deps done m = false := fun a => by
        rw [ih.mpr a] at h; cases h
      simp only [next, h]
      constructor
      · intro e; split at e <;> cases e
      · intro a; exact absurd (fun m hm => a m (List.mem_cons_of_mem _ hm)) this
    | none =>
      have hr := ih.mp h
      simp only [next, h]
      constructor
      · intro e m hm
        cases List.mem_cons.mp hm with
        | inl e' =>
          subst e'
          cases r : ready deps done m with
          | false => rfl
          | true => simp [r] at e
        | inr hm => exact hr m hm
      · intro a; simp [a n (List.mem_cons_self ..)]

theorem next_sound {deps : Deps} {done : List Nat} :
    ∀ {l : List Nat} {n : Nat}, next deps done l = some n →
      n ∈ l ∧ ready deps done n = true ∧ ∀ m ∈ l, ready deps done m = true → n ≤ m
  | [], _, h => by simp [next] at h
  | a :: rest, n, h => by
    cases hr : next deps done rest with
    | some m =>
      have ⟨hm, hrm, hmin⟩ := next_sound hr
      simp only [next, hr] at h
      split at h
      · rename_i c
        have hn : a = n := Option.some.inj h
        subst hn
        have ⟨ra, lt⟩ : ready deps done a = true ∧ a < m := by simpa using c
        refine ⟨List.mem_cons_self .., ra, fun x hx rx => ?_⟩
        cases List.mem_cons.mp hx with
        | inl e => subst e; exact Nat.le_refl _
        | inr hx => exact Nat.le_trans (Nat.le_of_lt lt) (hmin x hx rx)
      · rename_i c
        have hn : m = n := Option.some.inj h
        subst hn
        refine ⟨List.mem_cons_of_mem _ hm, hrm, fun x hx rx => ?_⟩
        cases List.mem_cons.mp hx with
        | inl e =>
          subst e
          have : ¬ x < m := fun lt => c (by simp [rx, lt])
          exact Nat.le_of_not_lt this
        | inr hx => exact hmin x hx rx
    | none =>
      have nr := next_none.mp hr
      simp only [next, hr] at h
      split at h
      · rename_i ra
        have hn : a = n := Option.some.inj h
        subst hn
        refine ⟨List.mem_cons_self .., ra, fun x hx rx => ?_⟩
        cases List.mem_cons.mp hx with
        | inl e => subst e; exact Nat.le_refl _
        | inr hx => rw [nr x hx] at rx; cases rx
      · cases h

theorem next_complete {deps : Deps} {done l : List Nat} {n : Nat} (hn : n ∈ l)
    (rn : ready deps done n = true) (least : ∀ m ∈ l, ready deps done m = true → n ≤ m) :
    next deps done l = some n := by
  cases h : next deps done l with
  | none => rw [next_none.mp h n hn] at rn; cases rn
  | some k =>
    have ⟨hk, rk, kmin⟩ := next_sound h
    rw [Nat.le_antisymm (kmin n hn rn) (least k hk rk)]

/-- The order is one. -/
theorem run_unique {deps : Deps} {left done out₁ out₂ : List Nat}
    (h₁ : Run deps left done out₁) (h₂ : Run deps left done out₂) : out₁ = out₂ := by
  induction h₁ generalizing out₂ with
  | stop e => cases h₂ with
    | stop _ => rfl
    | step e' _ => rw [e] at e'; cases e'
  | step e _ ih => cases h₂ with
    | stop e' => rw [e] at e'; cases e'
    | step e' r => rw [e] at e'; cases e'; rw [ih r]

/-- Readiness alone decides what is next. -/
theorem next_congr {d₁ d₂ : Deps} {done₁ done₂ : List Nat} :
    ∀ {l : List Nat}, (∀ n ∈ l, ready d₁ done₁ n = ready d₂ done₂ n) →
      next d₁ done₁ l = next d₂ done₂ l
  | [], _ => rfl
  | n :: rest, h => by
    simp only [next, next_congr fun m hm => h m (List.mem_cons_of_mem _ hm),
      h n (List.mem_cons_self ..)]

/-- Reached through what they wait for. -/
inductive Reach (deps : Deps) : Nat → Nat → Prop
  | refl (n : Nat) : Reach deps n n
  | step {a b c : Nat} : b ∈ deps a → Reach deps b c → Reach deps a c

/-- With each one done, what it waits for. -/
def Closed (deps : Deps) (done : List Nat) : Prop :=
  ∀ x ∈ done, ∀ d ∈ deps x, d ∈ done

theorem closed_reach {deps : Deps} {done : List Nat} (hc : Closed deps done) {a c : Nat}
    (r : Reach deps a c) : a ∈ done → c ∈ done := by
  induction r with
  | refl _ => exact id
  | step hb _ ih => exact fun ha => ih (hc _ ha _ hb)

theorem closed_cons {deps : Deps} {done : List Nat} {n : Nat} (hc : Closed deps done)
    (rn : ready deps done n = true) : Closed deps (n :: done) := by
  intro x hx d hd
  cases List.mem_cons.mp hx with
  | inl e => subst e; exact List.mem_cons_of_mem _ (ready_iff.mp rn d hd)
  | inr hx => exact List.mem_cons_of_mem _ (hc x hx d hd)

/-- An import of a package the importer waits for already, through its
other imports, changes nothing: `deps'` has all of `deps`, and what it has
more is reached from it. -/
theorem edge_kept {deps deps' : Deps} (sub : ∀ n d, d ∈ deps n → d ∈ deps' n)
    (cov : ∀ n d, d ∈ deps' n → ∃ e, e ∈ deps n ∧ Reach deps e d)
    {left done out : List Nat} (h : Run deps' left done out) :
    Closed deps done → Run deps left done out := by
  have same : ∀ {done : List Nat}, Closed deps done → ∀ n, ready deps' done n = ready deps done n := by
    intro done hc n
    apply Bool.eq_iff_iff.mpr
    rw [ready_iff, ready_iff]
    constructor
    · exact fun a d hd => a d (sub n d hd)
    · intro a d hd
      have ⟨e, he, r⟩ := cov n d hd
      exact closed_reach hc r (a e he)
  induction h with
  | stop e =>
    intro hc
    exact .stop (by rw [← e]; exact (next_congr fun n _ => same hc n).symm)
  | step e _ ih =>
    intro hc
    have e' := e
    rw [next_congr fun n _ => same hc n] at e'
    exact .step e' (ih (closed_cons hc (next_sound e').2.1))

/-! ## The builds of a package

The overlay's files are in every build of a directory: the one gomutator
reads (its tags, its system) and the ones of the processes the tests start
(`go run -tags=...`, `GOOS=... go build`). `edge_kept` asks, of the build
it is used on, that the importer wait for `syscall` already: the call of
`Sys` goes only to a package where that holds in every build. -/

/-- A Go file: its package, what it imports, and whether every build has it
(no build constraint, in its header or in its name; no test file; no
`import "C"`). -/
structure File where
  pkg : Nat
  imports : List Nat
  always : Bool

/-- What the packages wait for in the build that has the files `has` holds
for. -/
def depsIn (files : List File) (has : File → Bool) : Deps :=
  fun n => (files.filter fun f => has f && f.pkg == n).flatMap File.imports

/-- A chain of imports, each made by a file every build has (`alwaysSys`). -/
inductive Sure (files : List File) : Nat → Nat → Prop
  | refl (n : Nat) : Sure files n n
  | step {a b c : Nat} {f : File} : f ∈ files → f.always = true → f.pkg = a → b ∈ f.imports →
      Sure files b c → Sure files a c

/-- Such a chain is there in every build. -/
theorem sure_reach {files : List File} {has : File → Bool}
    (all : ∀ f ∈ files, f.always = true → has f = true) {a c : Nat}
    (s : Sure files a c) : Reach (depsIn files has) a c := by
  induction s with
  | refl n => exact .refl n
  | step hf ha hp hb _ ih =>
    refine .step ?_ ih
    simp only [depsIn, List.mem_flatMap, List.mem_filter, Bool.and_eq_true, beq_iff_eq]
    exact ⟨_, ⟨hf, all _ hf ha, hp⟩, hb⟩

/-- The call of `Sys` in a package `x` with such a chain to `s` (`syscall`):
whatever the build, the import it brings changes nothing. -/
theorem sys_kept {files : List File} {has : File → Bool}
    (all : ∀ f ∈ files, f.always = true → has f = true) {x s : Nat} (ne : x ≠ s)
    (sure : Sure files x s) {left done out : List Nat}
    (h : Run (fun n => if n = x then s :: depsIn files has n else depsIn files has n) left done out) :
    Closed (depsIn files has) done → Run (depsIn files has) left done out := by
  refine edge_kept (fun n d hd => ?_) (fun n d hd => ?_) h
  · by_cases e : n = x
    · simp only [e, ite_true]; exact List.mem_cons_of_mem _ (e ▸ hd)
    · simp only [e, ite_false]; exact hd
  · by_cases e : n = x
    · simp only [e, ite_true] at hd
      cases List.mem_cons.mp hd with
      | inl hs =>
        cases sure with
        | refl => exact absurd rfl ne
        | step hf ha hp hb rest =>
          refine ⟨_, ?_, hs ▸ sure_reach all rest⟩
          simp only [e, depsIn, List.mem_flatMap, List.mem_filter, Bool.and_eq_true, beq_iff_eq]
          exact ⟨_, ⟨hf, all _ hf ha, hp⟩, hb⟩
      | inr hd => exact ⟨d, e ▸ hd, .refl d⟩
    · simp only [e, ite_false] at hd
      exact ⟨d, hd, .refl d⟩

/-- Where only a file some build lacks makes `0` wait for `2`, there is no
such chain, and the build without the file, given the import by the call
alone, takes `1` before `0`, which it followed (Codex review 24, 3: a
`//go:build !alternate` file with the import, and a command the tests build
with the tag). -/
theorem conditional_changes :
    let files : List File := [⟨0, [2], false⟩]
    ¬ Sure files 0 2 ∧
    Run (depsIn files fun _ => false) [0, 1, 2] [] [0, 1, 2] ∧
    Run (fun n => if n = 0 then 2 :: depsIn files (fun _ => false) n else depsIn files (fun _ => false) n)
      [0, 1, 2] [] [1, 2, 0] := by
  refine ⟨?_, ?_, ?_⟩
  · intro s
    cases s with
    | step hf ha _ _ _ =>
      cases List.mem_singleton.mp hf
      exact absurd ha (by decide)
  · exact .step (n := 0) (by decide) (.step (n := 1) (by decide) (.step (n := 2) (by decide) (.stop (by decide))))
  · exact .step (n := 1) (by decide) (.step (n := 2) (by decide) (.step (n := 0) (by decide) (.stop (by decide))))

/-- A chain of unconditional imports restricted to packages whose physical
sources a child `-modfile` cannot redirect (`fixed`: `syscall`, standard
library, or same module as the importing package; Codex review 25, 5). -/
inductive SureFixed (fixed : Nat → Bool) (files : List File) : Nat → Nat → Prop
  | refl (n : Nat) : SureFixed fixed files n n
  | step {a b c : Nat} {f : File} : f ∈ files → f.always = true → f.pkg = a →
      fixed a = true → fixed b = true → b ∈ f.imports →
      SureFixed fixed files b c → SureFixed fixed files a c

/-- A `SureFixed` chain holds in every child build that keeps every `always`
file of `fixed` packages, even when non-`fixed` external modules are
redirected to different directories via `-modfile`. -/
theorem sure_fixed_reach {fixed : Nat → Bool} {files : List File} {has : File → Bool}
    (all : ∀ f ∈ files, fixed f.pkg = true → f.always = true → has f = true) {a c : Nat}
    (s : SureFixed fixed files a c) : Reach (depsIn files has) a c := by
  induction s with
  | refl n => exact .refl n
  | step hf ha hp hfa _ hb _ ih =>
    refine .step ?_ ih
    simp only [depsIn, List.mem_flatMap, List.mem_filter, Bool.and_eq_true, beq_iff_eq]
    exact ⟨_, ⟨hf, all _ hf (hp ▸ hfa) ha, hp⟩, hb⟩

/-- Adding `x → s` under `SureFixed` preserves initialization order in every
child build, including children running with `-modfile` on external modules. -/
theorem sys_kept_fixed {fixed : Nat → Bool} {files : List File} {has : File → Bool}
    (all : ∀ f ∈ files, fixed f.pkg = true → f.always = true → has f = true)
    {x s : Nat} (ne : x ≠ s) (sure : SureFixed fixed files x s) {left done out : List Nat}
    (h : Run (fun n => if n = x then s :: depsIn files has n else depsIn files has n) left done out) :
    Closed (depsIn files has) done → Run (depsIn files has) left done out := by
  refine edge_kept (fun n d hd => ?_) (fun n d hd => ?_) h
  · by_cases e : n = x
    · simp only [e, ite_true]; exact List.mem_cons_of_mem _ (e ▸ hd)
    · simp only [e, ite_false]; exact hd
  · by_cases e : n = x
    · simp only [e, ite_true] at hd
      cases List.mem_cons.mp hd with
      | inl hs =>
        cases sure with
        | refl => exact absurd rfl ne
        | step hf ha hp hfa _ hb rest =>
          refine ⟨_, ?_, hs ▸ sure_fixed_reach all rest⟩
          simp only [e, depsIn, List.mem_flatMap, List.mem_filter, Bool.and_eq_true, beq_iff_eq]
          exact ⟨_, ⟨hf, all _ hf (hp ▸ hfa) ha, hp⟩, hb⟩
      | inr hd => exact ⟨d, e ▸ hd, .refl d⟩
    · simp only [e, ite_false] at hd
      exact ⟨d, hd, .refl d⟩

/-- Review 25 #5 counterexample: package `1` (`x`) unconditionally imports
external module `0` (`bridge`, `fixed 0 = false`), which in the parent imports
`syscall` (`3`), but in a `-modfile` child is redirected to a directory without
`3`. Unrestricted `Sure` accepts `1 → 0 → 3`, while `SureFixed` rejects it;
adding `1 → 3` reverses `[0, 1, 2, 3]` (`1` before `2`) into `[0, 2, 3, 1]`
(`2` before `1`) in the child. -/
theorem external_modfile_changes :
    let fixed : Nat → Bool := fun n => n != 0
    let xFile : File := ⟨1, [0], true⟩
    let depFile : File := ⟨0, [3], true⟩
    let files : List File := [xFile, depFile]
    let childHas : File → Bool := fun f => f.pkg == 1
    Sure files 1 3 ∧
    ¬ SureFixed fixed files 1 3 ∧
    Run (depsIn files childHas) [0, 1, 2, 3] [] [0, 1, 2, 3] ∧
    Run (fun n => if n = 1 then 3 :: depsIn files childHas n else depsIn files childHas n)
      [0, 1, 2, 3] [] [0, 2, 3, 1] := by
  refine ⟨?_, ?_, ?_, ?_⟩
  · exact .step (f := ⟨1, [0], true⟩) (b := 0) (by simp) rfl rfl (by decide)
      (.step (f := ⟨0, [3], true⟩) (b := 3) (by simp) rfl rfl (by decide) (.refl 3))
  · intro s
    cases s with
    | step hf _ hp _ hfb hb _ =>
      rcases List.mem_cons.mp hf with rfl | h2
      · simp at hb; subst hb; simp at hfb
      · rcases List.mem_singleton.mp h2 with rfl
        simp at hp
  · exact .step (n := 0) (by decide) (.step (n := 1) (by decide) (.step (n := 2) (by decide) (.step (n := 3) (by decide) (.stop (by decide)))))
  · exact .step (n := 0) (by decide) (.step (n := 2) (by decide) (.step (n := 3) (by decide) (.step (n := 1) (by decide) (.stop (by decide)))))

theorem filter_erase_neg (p : Nat → Bool) {n : Nat} (h : p n = false) :
    ∀ l : List Nat, (l.erase n).filter p = l.filter p
  | [] => rfl
  | a :: l => by
    by_cases e : a = n
    · subst e; simp [h]
    · have : (a == n) = false := by simpa using e
      simp [this, List.filter_cons, filter_erase_neg p h l]

theorem filter_erase_pos (p : Nat → Bool) {n : Nat} (h : p n = true) :
    ∀ l : List Nat, (l.erase n).filter p = (l.filter p).erase n
  | [] => rfl
  | a :: l => by
    by_cases e : a = n
    · subst e; simp [h]
    · have ne : (a == n) = false := by simpa using e
      cases pa : p a <;> simp [ne, pa, filter_erase_pos p h l]

/-- The simulation the theorems below share: `keep` tells the ones of the
source; the others are dropped from the order. Where the build with the
additions takes one of the source, the source's takes it too (`take`); where
it stops, so does the source's (`halt`); `inv` holds on the way. -/
theorem sim {deps deps' : Deps} (keep : Nat → Bool) (inv : List Nat → List Nat → Prop)
    (take : ∀ left done n, inv left done → next deps' done left = some n → keep n = true →
      next deps (done.filter keep) (left.filter keep) = some n)
    (halt : ∀ left done, inv left done → next deps' done left = none →
      next deps (done.filter keep) (left.filter keep) = none)
    (pres : ∀ left done n, inv left done → next deps' done left = some n →
      inv (left.erase n) (n :: done))
    {left done out : List Nat} (h : Run deps' left done out) :
    inv left done → Run deps (left.filter keep) (done.filter keep) (out.filter keep) := by
  induction h with
  | stop e => exact fun i => .stop (halt _ _ i e)
  | @step left done out n e _ ih =>
    intro i
    have r := ih (pres _ _ _ i e)
    cases k : keep n with
    | true =>
      rw [filter_erase_pos keep k, List.filter_cons_of_pos (by simpa using k)] at r
      rw [List.filter_cons_of_pos (by simpa using k)]
      exact .step (take _ _ _ i e k) r
    | false =>
      rw [filter_erase_neg keep k, List.filter_cons_of_neg (by simp [k])] at r
      rw [List.filter_cons_of_neg (by simp [k])]
      exact r

/-- Packages that none of the program's waits for (a new external test
package, and the host it imports) come where they like: the others keep
their order. -/
theorem added_kept {deps deps' : Deps} (new : Nat → Bool)
    (same : ∀ o, new o = false → deps' o = deps o)
    (orig : ∀ o, new o = false → ∀ d ∈ deps o, new d = false)
    {left done out : List Nat} (h : Run deps' left done out) :
    Run deps (left.filter (!new ·)) (done.filter (!new ·)) (out.filter (!new ·)) := by
  have rd : ∀ (done : List Nat) o, new o = false →
      ready deps' done o = ready deps (done.filter (!new ·)) o := by
    intro done o ho
    apply Bool.eq_iff_iff.mpr
    rw [ready_iff, ready_iff, same o ho]
    constructor
    · exact fun a d hd => List.mem_filter.mpr ⟨a d hd, by simp [orig o ho d hd]⟩
    · exact fun a d hd => (List.mem_filter.mp (a d hd)).1
  have old : ∀ {l : List Nat} {m}, m ∈ l.filter (!new ·) → m ∈ l ∧ new m = false := by
    intro l m hm
    have ⟨a, b⟩ := List.mem_filter.mp hm
    exact ⟨a, by simpa using b⟩
  refine sim (!new ·) (fun _ _ => True) ?_ ?_ (fun _ _ _ _ _ => trivial) h trivial
  · intro left done n _ e k
    have hn : new n = false := by simpa using k
    have ⟨m, r, least⟩ := next_sound e
    refine next_complete (List.mem_filter.mpr ⟨m, k⟩) (by rw [← rd done n hn]; exact r) ?_
    intro x hx rx
    have ⟨xl, xo⟩ := old hx
    exact least x xl (by rw [rd done x xo]; exact rx)
  · intro left done _ e
    refine next_none.mpr fun x hx => ?_
    have ⟨xl, xo⟩ := old hx
    rw [← rd done x xo]
    exact next_none.mp e x xl

/-- The host `h`, imported by a package `x` that exists (others may wait
for `x`): nothing else waits for the host, it waits only for packages `x`
waits for already, and none of the packages left is between `x` and it
(`free`). Once the imports of `x` are done, so are the host's: it is ready.
Where `x` would be taken, the least of the ready ones, the build with the
host takes none of the others first: one would be before the host, which is
ready, and after `x`. -/
theorem host_between {deps deps' : Deps} {h x : Nat}
    (same : ∀ o, o ≠ h → o ≠ x → deps' o = deps o)
    (waits : ∀ d, d ∈ deps' x ↔ d = h ∨ d ∈ deps x)
    (orig : ∀ o, h ∉ deps o)
    (cov : ∀ d, d ∈ deps' h → d ≠ h ∧ ∃ e, e ∈ deps x ∧ Reach deps e d)
    {left done out : List Nat} (run : Run deps' left done out)
    (free : ∀ y ∈ left, x < y → y < h → False)
    (there : h ∈ left ∨ h ∈ done) (closed : Closed deps (done.filter (· != h))) :
    Run deps (left.filter (· != h)) (done.filter (· != h)) (out.filter (· != h)) := by
  have mem : ∀ {l : List Nat} {m}, m ∈ l.filter (· != h) ↔ m ∈ l ∧ m ≠ h := by
    intro l m; simp [List.mem_filter]
  -- The packages but the host and `x`: as ready as they were.
  have r1 : ∀ (done : List Nat) o, o ≠ h → o ≠ x →
      ready deps' done o = ready deps (done.filter (· != h)) o := by
    intro done o oh ox
    apply Bool.eq_iff_iff.mpr
    rw [ready_iff, ready_iff, same o oh ox]
    constructor
    · exact fun a d hd => mem.mpr ⟨a d hd, fun e => orig o (e ▸ hd)⟩
    · exact fun a d hd => (mem.mp (a d hd)).1
  -- `x` waits for the host besides.
  have r2 : ∀ (done : List Nat), ready deps' done x = true ↔
      h ∈ done ∧ ready deps (done.filter (· != h)) x = true := by
    intro done
    rw [ready_iff, ready_iff]
    constructor
    · intro a
      exact ⟨a h ((waits h).mpr (.inl rfl)),
        fun d hd => mem.mpr ⟨a d ((waits d).mpr (.inr hd)), fun e => orig x (e ▸ hd)⟩⟩
    · intro ⟨hh, a⟩ d hd
      cases (waits d).mp hd with
      | inl e => exact e ▸ hh
      | inr hd => exact (mem.mp (a d hd)).1
  -- The host is ready once the imports of `x` are done.
  have r3 : ∀ (done : List Nat), Closed deps (done.filter (· != h)) →
      ready deps (done.filter (· != h)) x = true → ready deps' done h = true := by
    intro done hc rx
    rw [ready_iff]
    intro d hd
    have ⟨_, e, he, r⟩ := cov d hd
    exact (mem.mp (closed_reach hc r (ready_iff.mp rx e he))).1
  refine sim (· != h) (fun left done => (h ∈ left ∨ h ∈ done) ∧
    Closed deps (done.filter (· != h)) ∧ ∀ y ∈ left, x < y → y < h → False)
    ?_ ?_ ?_ run ⟨there, closed, free⟩
  · intro left done n ⟨th, hc, fr⟩ e k
    have nh : n ≠ h := by simpa using k
    have ⟨m, r, least⟩ := next_sound e
    have rn : ready deps (done.filter (· != h)) n = true := by
      by_cases nx : n = x
      · subst nx; exact ((r2 done).mp r).2
      · rw [← r1 done n nh nx]; exact r
    refine next_complete (mem.mpr ⟨m, nh⟩) rn fun y hy ry => ?_
    have ⟨yl, yh⟩ := mem.mp hy
    by_cases yx : y = x
    · subst yx
      by_cases hd : h ∈ done
      · exact least y yl ((r2 done).mpr ⟨hd, ry⟩)
      · -- The host is ready: `n` is before it, and so not after `x`.
        have hl : h ∈ left := th.resolve_right hd
        have nle : n ≤ h := least h hl (r3 done hc ry)
        exact Nat.le_of_not_lt fun yn => fr n m yn (Nat.lt_of_le_of_ne nle nh)
    · exact least y yl (by rw [r1 done y yh yx]; exact ry)
  · intro left done ⟨th, hc, _⟩ e
    have nr := next_none.mp e
    refine next_none.mpr fun y hy => ?_
    have ⟨yl, yh⟩ := mem.mp hy
    by_cases yx : y = x
    · subst yx
      cases ry : ready deps (done.filter (· != h)) y with
      | false => rfl
      | true =>
        by_cases hd : h ∈ done
        · have no := nr y yl
          rw [(r2 done).mpr ⟨hd, ry⟩] at no
          cases no
        · have no := nr h (th.resolve_right hd)
          rw [r3 done hc ry] at no
          cases no
    · rw [← r1 done y yh yx]; exact nr y yl
  · intro left done n ⟨th, hc, fr⟩ e
    have ⟨_, r, _⟩ := next_sound e
    refine ⟨?_, ?_, fun y hy => fr y (List.mem_of_mem_erase hy)⟩
    · by_cases nh : n = h
      · exact .inr (nh ▸ List.mem_cons_self ..)
      · cases th with
        | inl hl => exact .inl ((List.mem_erase_of_ne (Ne.symm nh)).mpr hl)
        | inr hd => exact .inr (List.mem_cons_of_mem _ hd)
    · by_cases nh : n = h
      · rw [List.filter_cons_of_neg (by simp [nh])]; exact hc
      · rw [List.filter_cons_of_pos (by simpa using nh)]
        refine closed_cons hc ?_
        by_cases nx : n = x
        · subst nx; exact ((r2 done).mp r).2
        · rw [← r1 done n nh nx]; exact r

/-- The same where the host is before `x`: no package is between them. -/
theorem host_kept {deps deps' : Deps} {h x : Nat} (before : h < x)
    (same : ∀ o, o ≠ h → o ≠ x → deps' o = deps o)
    (waits : ∀ d, d ∈ deps' x ↔ d = h ∨ d ∈ deps x)
    (orig : ∀ o, h ∉ deps o)
    (cov : ∀ d, d ∈ deps' h → d ≠ h ∧ ∃ e, e ∈ deps x ∧ Reach deps e d)
    {left done out : List Nat} (run : Run deps' left done out)
    (there : h ∈ left ∨ h ∈ done) (closed : Closed deps (done.filter (· != h))) :
    Run deps (left.filter (· != h)) (done.filter (· != h)) (out.filter (· != h)) :=
  host_between same waits orig cov run
    (fun _ _ xy yh => Nat.lt_irrefl _ (Nat.lt_trans (Nat.lt_trans before xy) yh)) there closed

/-- A package between `x` and a host after it goes before `x`, which it
followed: `1` and `2` wait for none, the host `3` neither, and `1` for the
host. -/
theorem between_changes :
    Run (fun _ => []) [1, 2] [] [1, 2] ∧
    Run (fun n => if n = 1 then [3] else []) [1, 2, 3] [] [2, 3, 1] := by
  refine ⟨.step (n := 1) (by decide) (.step (n := 2) (by decide) (.stop (by decide))),
    .step (n := 2) (by decide) (.step (n := 3) (by decide) (.step (n := 1) (by decide) (.stop (by decide))))⟩

/-- Variables that wait for nothing and are declared before all the
others (the instrumented files', the call of `Sys`): the others, which may
wait for them, keep their order. -/
theorem front_kept {deps deps' : Deps} (new : Nat → Bool)
    (free : ∀ g, new g = true → deps' g = [])
    (first : ∀ g o, new g = true → new o = false → g < o)
    (sub : ∀ o, new o = false → ∀ d, d ∈ deps o → d ∈ deps' o)
    (more : ∀ o, new o = false → ∀ d, d ∈ deps' o → new d = false → d ∈ deps o)
    (orig : ∀ o, new o = false → ∀ d ∈ deps o, new d = false)
    {left done out : List Nat} (run : Run deps' left done out)
    (there : ∀ g, new g = true → g ∈ left ∨ g ∈ done) :
    Run deps (left.filter (!new ·)) (done.filter (!new ·)) (out.filter (!new ·)) := by
  have old : ∀ {l : List Nat} {m}, m ∈ l.filter (!new ·) ↔ m ∈ l ∧ new m = false := by
    intro l m; simp [List.mem_filter]
  -- With the added ones done, the others are as ready as they were.
  have rd : ∀ (done : List Nat), (∀ g, new g = true → g ∈ done) → ∀ o, new o = false →
      ready deps' done o = ready deps (done.filter (!new ·)) o := by
    intro done all o ho
    apply Bool.eq_iff_iff.mpr
    rw [ready_iff, ready_iff]
    constructor
    · exact fun a d hd => old.mpr ⟨a d (sub o ho d hd), orig o ho d hd⟩
    · intro a d hd
      cases nd : new d with
      | true => exact all d nd
      | false => exact (old.mp (a d (more o ho d hd nd))).1
  have rg : ∀ (done : List Nat) g, new g = true → ready deps' done g = true := by
    intro done g hg; simp [ready, free g hg]
  refine sim (!new ·) (fun left done => ∀ g, new g = true → g ∈ left ∨ g ∈ done) ?_ ?_ ?_ run there
  · intro left done n th e k
    have hn : new n = false := by simpa using k
    have ⟨m, r, least⟩ := next_sound e
    -- None of the added ones is left: it would have been taken.
    have all : ∀ g, new g = true → g ∈ done := fun g hg =>
      (th g hg).resolve_left fun gl =>
        Nat.lt_irrefl _ (Nat.lt_of_lt_of_le (first g n hg hn) (least g gl (rg done g hg)))
    refine next_complete (old.mpr ⟨m, hn⟩) (by rw [← rd done all n hn]; exact r) fun y hy ry => ?_
    have ⟨yl, yo⟩ := old.mp hy
    exact least y yl (by rw [rd done all y yo]; exact ry)
  · intro left done th e
    have nr := next_none.mp e
    have all : ∀ g, new g = true → g ∈ done := fun g hg =>
      (th g hg).resolve_left fun gl => by
        have no := nr g gl
        rw [rg done g hg] at no
        cases no
    refine next_none.mpr fun y hy => ?_
    have ⟨yl, yo⟩ := old.mp hy
    rw [← rd done all y yo]
    exact nr y yl
  · intro left done n th e g hg
    by_cases gn : g = n
    · exact .inr (gn ▸ List.mem_cons_self ..)
    · cases th g hg with
      | inl gl => exact .inl ((List.mem_erase_of_ne gn).mpr gl)
      | inr gd => exact .inr (List.mem_cons_of_mem _ gd)

/-- As it was: a file's variable declared after the others. `0` calls a
function of the file and waits for the file's variable `2`; `1` waits for
nothing. The source's order is `0`, `1`; with the variable declared last,
`1` goes first. Declared first (`0`, with the source's variables `1` and
`2` after it), the order is the source's. -/
theorem late_changes :
    Run (fun _ => []) [0, 1] [] [0, 1] ∧
    Run (fun n => if n = 0 then [2] else []) [0, 1, 2] [] [1, 2, 0] ∧
    Run (fun n => if n = 1 then [0] else []) [0, 1, 2] [] [0, 1, 2] := by
  refine ⟨?_, ?_, ?_⟩
  · exact .step (n := 0) (by decide) (.step (n := 1) (by decide) (.stop (by decide)))
  · exact .step (n := 1) (by decide) (.step (n := 2) (by decide) (.step (n := 0) (by decide) (.stop (by decide))))
  · exact .step (n := 0) (by decide) (.step (n := 1) (by decide) (.step (n := 2) (by decide) (.stop (by decide))))

end GomutatorSpec.InitOrder
