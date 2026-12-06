import GomutatorSpec.Cache
import GomutatorSpec.Entered

/-!
# Cache input completeness: `ForTest` mutable dependencies and effective `GOFLAGS`

`Cache.reuse_sound` and `Entered.survivor_reuse_sound` rely on `Adequate`:
equal keys imply equal test outcomes. This module discharges two concrete
obligations behind `Adequate` without tautological definitions:

1. **Linked build variants (`ForTest`, `vendor`, `go.work`, `./p` subset runs)**:
   - **Semantic side (`SemanticDep`)**: defined directly from a linked package
     row in `go list -deps -test` and the physical filesystem (`DirSource`),
     independent of how the engine partitions `e.pkgs` vs `e.modOf`.
   - **Collector side (`ownPkgHashes`, `buildModOf`, `modulesKey`)**: models
     Go's two-table collection (`readPackages` + `hashLocalDeps` +
     `modulesHash`), compared order-independently (`SameKeySet`, matching Go's
     deduplicated `sort.Strings`).
   - **Theorems**: `modulesKey_perm` (order independence), `collector_sound`
     (equal collected keys imply identical physical source for every linked
     mutable dependency across all 4 cases: external/vendor, plain own-module,
     own-module `ForTest` covered by `e.pkgs`, and own-module / `go.work`
     `ForTest` outside `e.pkgs`), plus minimal counterexamples
     `drop_forTest_unsound` and `drop_mainMod_forTest_unsound`.
   - **Rows (Review 22 #5)**: an import path names one row only among the
     rows without the generated test mains (`prune`, `dotTest_not_unique`);
     leaving them out changes neither table (`ownPkgHashes_prune`,
     `buildModOf_prune`). The row of the other side that `collector_sound`
     compares with is found from the links and the rows' shapes
     (`matching_row`), which the two tables do not hold
     (`links_not_in_the_tables`).

2. **Effective worker `GOFLAGS` (`Fin jobs`, `quoteGoFlag`, last-override)**:
   - Models `lastGoFlagsOverride` (last `--worker-env=GOFLAGS=...` wins),
     `{worker}` expansion, `quoteGoFlag` (matching Go's `quoted.Split`), and
     bounded worker indices `Fin e.jobs`.
   - **Theorems**: `worker_uniform_of_not_depends` (derived, not assumed:
     either `jobs ≤ 1` so `Fin jobs` has at most worker `0`, or no `{worker}`
     placeholder appears in the final override), `goflags_reuse_sound` (every
     active worker in the reuse run observes the exact same quoted `GOFLAGS`
     as in the recorded run), `later_fixed_override_reusable`, and minimal
     counterexamples `jobs1_to_jobs2_unsound_without_target_check` and
     `skip_worker_goflags_unsound`.
   - Which entry of `--worker-env` is `GOFLAGS` is by the system's comparison
     of names, a part of the environment (`GoFlagsEnv.isGoFlags`): as
     written, or with the case folded on Windows
     (`name_comparison_decides_override`).

## Boundary assumptions to Go

* Keys are compared structurally (`SameKeySet` / `String` equality); Go hashes
  sorted key lists with truncated SHA-256, assuming collision resistance.
* Completeness of `go list -deps -test` and constancy of untracked external
  inputs remain boundary assumptions.
* `ListPkg.isTestBin` is the test main go generates, and nothing else: a
  package whose path ends in `.test` is not one (`dotTest_not_unique`).
  Telling them apart from a row of `go list` is Go's.
* The links of a binary and the shapes of its rows (`matching_row`'s
  `hlinks`, `hshapes`) are premises about the key, not derived from the two
  tables.
* `ownPkgHashes` compares a package of the module by its directory, whole.
  The engine reuses a verdict by less: the functions its runs entered and
  the package's other declarations (`Entered`). That what it compares stands
  for the directory is not derived here: it is part of `Adequate`.
-/

namespace GomutatorSpec.CacheInputs

/-! ## Part 1: Linked build variants and physical directory sources -/

/-- Physical filesystem map from directory path to its regular files' contents. -/
abbrev DirSource := String → String

/-- A package row from `go list -deps -test`. -/
structure ListPkg where
  importPath : String
  basePath : String
  dir : String
  isStd : Bool
  isTestBin : Bool
  isMainMod : Bool
  forTest : Option String
  modSpec : String
  isMutable : Bool
  deriving DecidableEq

/-- Semantic contribution of a linked package `p` under filesystem `src`,
defined directly from `p` and `src p.dir` without referencing the collector's
tables. -/
structure SemanticDep where
  importPath : String
  origin : String
  mutableSource : Option String
  deriving DecidableEq

def semanticDepOf (src : DirSource) (p : ListPkg) : SemanticDep :=
  let origin := if p.isMainMod then "workspace:" ++ p.basePath else p.modSpec
  let source := if p.isMainMod || p.isMutable then some (src p.dir) else none
  ⟨p.importPath, origin, source⟩

/-- Order-independent set equality of key lists (matching Go's deduplicated
`sort.Strings`). -/
def SameKeySet {α : Type} (xs ys : List α) : Prop :=
  ∀ x, x ∈ xs ↔ x ∈ ys

/-- Plain main-module packages placed in `e.pkgs` (`p.main()` in `golist.go`). -/
def ownPkgs (list : List ListPkg) : List ListPkg :=
  list.filter fun p => p.isMainMod && p.forTest.isNone && !p.isTestBin && !p.isStd

/-- Per-package source hashes recorded for `e.pkgs` (`hashInputs` / `extFiles`). -/
def ownPkgHashes (src : DirSource) (list : List ListPkg) : List (String × String) :=
  (ownPkgs list).map fun p => (p.importPath, src p.dir)

/-- Per-package entry in `e.modOf` after `readPackages` and `hashLocalDeps`. -/
def modOfEntry (ownNames linked : List String) (src : DirSource) (p : ListPkg) :
    Option (String × String × Option String) :=
  if p.isStd || p.isTestBin || (p.isMainMod && p.forTest.isNone) then
    none
  else if !p.isMainMod then
    if p.modSpec == "" then none
    else
      let s := if p.isMutable && (p.forTest.isNone || decide (p.importPath ∈ linked))
        then some (src p.dir) else none
      some (p.importPath, p.modSpec, s)
  else
    match p.forTest with
    | none => none
    | some ft =>
      if decide (p.importPath ∈ linked) && !decide (p.basePath ∈ ownNames) &&
          p.basePath != ft && p.basePath != ft ++ "_test" then
        some (p.importPath, "workspace:" ++ p.basePath, some (src p.dir))
      else
        none

theorem modOfEntry_importPath {ownNames linked : List String} {src : DirSource}
    {p : ListPkg} {id orig : String} {s : Option String}
    (h : modOfEntry ownNames linked src p = some (id, orig, s)) :
    p.importPath = id := by
  unfold modOfEntry at h
  split at h
  · contradiction
  · split at h
    · split at h
      · contradiction
      · injection h with h'; exact congrArg Prod.fst h'
    · cases hft : p.forTest with
      | none => simp only [hft] at h; contradiction
      | some ft =>
        simp only [hft] at h
        split at h
        · injection h with h'; exact congrArg Prod.fst h'
        · contradiction

/-- `e.modOf` after `readPackages` and `hashLocalDeps`: collects non-Main
dependencies (including `ForTest` variants) AND Main/workspace `ForTest`
variants whose `basePath` is absent from `e.pkgs`. -/
def buildModOf (src : DirSource) (list : List ListPkg) (linked : List String) :
    List (String × String × Option String) :=
  let ownNames := (ownPkgs list).map (·.importPath)
  list.filterMap (modOfEntry ownNames linked src)

/-- The rows without the test mains go generates (`p.test`, package `main`,
which `readPackages` leaves out before it reads a row). A generated main can
have the import path of a real package (`m/a.test`, a package in a directory
named `a.test`, beside the main of `m/a`'s tests: `dotTest_not_unique`), so an
import path names one row only among the rows that are left. `isTestBin` is
the generated main itself, not "the path ends in `.test`": telling the two
apart is Go's to do (`listPkg`), and is measured there, not proved here. -/
def prune (list : List ListPkg) : List ListPkg :=
  list.filter fun p => !p.isTestBin

theorem mem_prune {list : List ListPkg} {p : ListPkg} :
    p ∈ prune list ↔ p ∈ list ∧ p.isTestBin = false := by
  simp [prune]

theorem mem_of_mem_ownPkgs {list : List ListPkg} {p : ListPkg} (h : p ∈ ownPkgs list) :
    p ∈ list ∧ p.isTestBin = false := by
  simp only [ownPkgs, List.mem_filter, Bool.and_eq_true, Bool.not_eq_true'] at h
  exact ⟨h.1, h.2.1.2⟩

theorem modOfEntry_not_testBin {ownNames linked : List String} {src : DirSource}
    {p : ListPkg} {x : String × String × Option String}
    (h : modOfEntry ownNames linked src p = some x) : p.isTestBin = false := by
  cases hb : p.isTestBin with
  | false => rfl
  | true => simp [modOfEntry, hb] at h

/-- Leaving the generated mains out changes neither table: both skip them. -/
theorem ownPkgs_prune (list : List ListPkg) : ownPkgs (prune list) = ownPkgs list := by
  unfold ownPkgs prune
  rw [List.filter_filter]
  congr 1
  funext p
  cases p.isTestBin <;> simp

theorem ownPkgHashes_prune (src : DirSource) (list : List ListPkg) :
    ownPkgHashes src (prune list) = ownPkgHashes src list := by
  simp [ownPkgHashes, ownPkgs_prune]

theorem filterMap_prune {α : Type} (f : ListPkg → Option α)
    (h : ∀ p : ListPkg, p.isTestBin = true → f p = none) (list : List ListPkg) :
    (prune list).filterMap f = list.filterMap f := by
  induction list with
  | nil => rfl
  | cons p rest ih =>
    have ih' : (rest.filter fun q => !q.isTestBin).filterMap f = rest.filterMap f := ih
    cases hb : p.isTestBin
    · simp [prune, hb, List.filterMap_cons, ih']
    · simp [prune, hb, h p hb, ih']

theorem buildModOf_prune (src : DirSource) (list : List ListPkg) (linked : List String) :
    buildModOf src (prune list) linked = buildModOf src list linked := by
  simp only [buildModOf, ownPkgs_prune]
  apply filterMap_prune
  intro p hp
  simp [modOfEntry, hp]

/-- Review 20's collector (before fixing Review 21 #1): omitted the
`p.isMainMod && p.forTest.isSome` branch in `readPackages`. -/
def buildModOfReview20 (src : DirSource) (list : List ListPkg) (linked : List String) :
    List (String × String × Option String) :=
  list.filterMap fun p =>
    if p.isStd || p.isTestBin || p.isMainMod || p.modSpec == "" then
      none
    else
      let s := if p.isMutable && (p.forTest.isNone || decide (p.importPath ∈ linked))
        then some (src p.dir) else none
      some (p.importPath, p.modSpec, s)

/-- Review 19's collector (before Stage 2): also dropped `p.forTest.isSome`. -/
def buildModOfReview19 (src : DirSource) (list : List ListPkg) :
    List (String × String × Option String) :=
  list.filterMap fun p =>
    if p.isStd || p.isTestBin || p.isMainMod || p.forTest.isSome || p.modSpec == "" then
      none
    else
      let s := if p.isMutable then some (src p.dir) else none
      some (p.importPath, p.modSpec, s)

/-- `modulesHash` / `binModules`: joins `modOf` against `deps`. -/
def modulesKey (modOf : List (String × String × Option String)) (deps : List String) :
    List SemanticDep :=
  modOf.filterMap fun (id, orig, s) =>
    if decide (id ∈ deps) then some ⟨id, orig, s⟩ else none

/-- Permuting `deps` preserves the collected key set. -/
theorem modulesKey_perm (modOf : List (String × String × Option String))
    {d1 d2 : List String} (hp : d1.Perm d2) :
    SameKeySet (modulesKey modOf d1) (modulesKey modOf d2) := by
  intro x
  simp only [modulesKey, List.mem_filterMap]
  constructor <;> rintro ⟨⟨id, orig, s⟩, hm, hif⟩ <;> refine ⟨⟨id, orig, s⟩, hm, ?_⟩
  · split at hif <;> rename_i h
    · have h2 : id ∈ d2 := hp.mem_iff.mp (of_decide_eq_true h)
      simpa [h2] using hif
    · contradiction
  · split at hif <;> rename_i h
    · have h1 : id ∈ d1 := hp.mem_iff.mpr (of_decide_eq_true h)
      simpa [h1] using hif
    · contradiction

/-- Well-formedness of a linked non-self dependency `p` of test binary `binPkg`
in `list`: non-standard, not a `.test` binary, not `binPkg` or `binPkg_test`
itself (which the binary's own package/test files hash), non-Main packages
carry a non-empty `modSpec`, plain Main packages have `basePath = importPath`,
and if a `ForTest` variant's `basePath` also appears in `ownPkgs list`, that
plain package shares the same physical directory `p.dir`. -/
structure ValidLinkedDep (list : List ListPkg) (binPkg : String)
    (linked : List String) (p : ListPkg) : Prop where
  mem_list : p ∈ list
  mem_linked : p.importPath ∈ linked
  not_std : p.isStd = false
  not_testBin : p.isTestBin = false
  not_self : p.basePath ≠ binPkg
  not_self_test : p.basePath ≠ binPkg ++ "_test"
  forTest_bin : ∀ ft, p.forTest = some ft → ft = binPkg
  plain_base : p.isMainMod = true → p.forTest = none → p.basePath = p.importPath
  nonMain_mod : p.isMainMod = false → p.modSpec ≠ ""
  same_dir_if_own : ∀ q ∈ ownPkgs list, q.importPath = p.basePath → q.dir = p.dir

/-- Non-tautological soundness of the two-table collector: if `ownPkgHashes`
and `modulesKey` both match (as sets) between `(src1, list1)` and
`(src2, list2)`, then every valid linked dependency `p1` of `binPkg` in `list1`
has the exact same `SemanticDep` (same origin and, when mutable or in-module,
identical physical `DirSource` content) as the row `p2` of `list2` with its
import path and shape. That `p2` exists is not concluded here but given
(`hv2`, `hid`, `hshape`): `matching_row` derives it from keys that also hold
the binary's links and its rows' shapes, and `links_not_in_the_tables` shows
the two tables alone do not. Import paths name one row among the rows of
`list2` without the generated mains (`huniq2`, over `prune`): over all rows
they need not (`dotTest_not_unique`). -/
theorem collector_sound
    {src1 src2 : DirSource} {list1 list2 : List ListPkg}
    {binPkg : String} {linked : List String}
    (huniq2 : ∀ a ∈ prune list2, ∀ b ∈ prune list2, a.importPath = b.importPath → a = b)
    (hown : SameKeySet (ownPkgHashes src1 list1) (ownPkgHashes src2 list2))
    (hmod : SameKeySet (modulesKey (buildModOf src1 list1 linked) linked)
                       (modulesKey (buildModOf src2 list2 linked) linked))
    {p1 p2 : ListPkg}
    (hv1 : ValidLinkedDep list1 binPkg linked p1)
    (hv2 : ValidLinkedDep list2 binPkg linked p2)
    (hid : p1.importPath = p2.importPath)
    (hshape : p1.basePath = p2.basePath ∧ p1.isMainMod = p2.isMainMod ∧
              p1.forTest = p2.forTest ∧ p1.isMutable = p2.isMutable) :
    semanticDepOf src1 p1 = semanticDepOf src2 p2 := by
  obtain ⟨hbase, hmain, hft, hmut⟩ := hshape
  cases hm1 : p1.isMainMod with
  | false =>
    have hm2 : p2.isMainMod = false := hmain.symm.trans hm1
    have hms1 : (p1.modSpec == "") = false := beq_false_of_ne (hv1.nonMain_mod hm1)
    have hmem1 : SemanticDep.mk p1.importPath p1.modSpec
        (if p1.isMutable then some (src1 p1.dir) else none) ∈
        modulesKey (buildModOf src1 list1 linked) linked := by
      simp only [modulesKey, buildModOf, List.mem_filterMap]
      refine ⟨(p1.importPath, p1.modSpec, if p1.isMutable then some (src1 p1.dir) else none), ?_, ?_⟩
      · refine ⟨p1, hv1.mem_list, ?_⟩
        simp [modOfEntry, hv1.not_std, hv1.not_testBin, hm1, hms1, hv1.mem_linked]
      · simp [hv1.mem_linked]
    have hmem2 := (hmod _).mp hmem1
    simp only [modulesKey, buildModOf, List.mem_filterMap] at hmem2
    obtain ⟨⟨id2, orig2, s2⟩, ⟨q2, hq2mem, hq2eq⟩, hq2in⟩ := hmem2
    split at hq2in <;> try contradiction
    injection hq2in with hq2in'
    injection hq2in' with hidEq horigEq hsEq
    have hqid : q2.importPath = p2.importPath :=
      (modOfEntry_importPath hq2eq).trans (hidEq.trans hid)
    have hqp : q2 = p2 := huniq2 q2 (mem_prune.mpr ⟨hq2mem, modOfEntry_not_testBin hq2eq⟩)
      p2 (mem_prune.mpr ⟨hv2.mem_list, hv2.not_testBin⟩) hqid
    subst hqp
    have hms2 : (q2.modSpec == "") = false := beq_false_of_ne (hv2.nonMain_mod hm2)
    have hq2val : modOfEntry ((ownPkgs list2).map (·.importPath)) linked src2 q2 =
        some (q2.importPath, q2.modSpec, if q2.isMutable then some (src2 q2.dir) else none) := by
      simp [modOfEntry, hv2.not_std, hv2.not_testBin, hm2, hms2, hv2.mem_linked]
    rw [hq2val] at hq2eq
    injection hq2eq with htuple
    injection htuple with _ hrest
    injection hrest with horig2 hs2
    have hmodEq : p1.modSpec = q2.modSpec := horigEq.symm.trans horig2.symm
    have hsrcEq : (if p1.isMutable then some (src1 p1.dir) else none) =
        (if q2.isMutable then some (src2 q2.dir) else none) := hsEq.symm.trans hs2.symm
    simp [semanticDepOf, hm1, hm2, hid, hmodEq, hsrcEq]
  | true =>
    have hm2 : p2.isMainMod = true := hmain.symm.trans hm1
    cases hft1 : p1.forTest with
    | none =>
      have hft2 : p2.forTest = none := hft.symm.trans hft1
      have hown1 : (p1.importPath, src1 p1.dir) ∈ ownPkgHashes src1 list1 := by
        simp only [ownPkgHashes, ownPkgs, List.mem_map, List.mem_filter]
        exact ⟨p1, ⟨hv1.mem_list, by simp [hm1, hft1, hv1.not_testBin, hv1.not_std]⟩, rfl⟩
      have hown2 := (hown _).mp hown1
      simp only [ownPkgHashes, List.mem_map, Prod.mk.injEq] at hown2
      obtain ⟨q2, hq2own, hqid, hqsrc⟩ := hown2
      have hqp : q2 = p2 := huniq2 q2 (mem_prune.mpr (mem_of_mem_ownPkgs hq2own))
        p2 (mem_prune.mpr ⟨hv2.mem_list, hv2.not_testBin⟩) (hqid.trans hid)
      subst hqp
      simp [semanticDepOf, hm1, hm2, hid, hbase, hqsrc]
    | some ft =>
      have hftBin : ft = binPkg := hv1.forTest_bin ft hft1
      subst hftBin
      have hft2 : p2.forTest = some ft := hft.symm.trans hft1
      by_cases hbaseOwn : p1.basePath ∈ (ownPkgs list1).map (·.importPath)
      · simp only [List.mem_map] at hbaseOwn
        obtain ⟨q1, hq1own, hq1id⟩ := hbaseOwn
        have hdir1 : q1.dir = p1.dir := hv1.same_dir_if_own q1 hq1own hq1id
        have hown1 : (p1.basePath, src1 p1.dir) ∈ ownPkgHashes src1 list1 := by
          rw [← hq1id, ← hdir1]
          exact List.mem_map_of_mem hq1own
        have hown2 := (hown _).mp hown1
        simp only [ownPkgHashes, List.mem_map, Prod.mk.injEq] at hown2
        obtain ⟨q2, hq2own, hq2id, hq2src⟩ := hown2
        have hdir2 : q2.dir = p2.dir := hv2.same_dir_if_own q2 hq2own (hq2id.trans hbase)
        rw [hdir2] at hq2src
        simp [semanticDepOf, hm1, hm2, hid, hbase, hq2src]
      · have hmem1 : SemanticDep.mk p1.importPath ("workspace:" ++ p1.basePath) (some (src1 p1.dir)) ∈
            modulesKey (buildModOf src1 list1 linked) linked := by
          simp only [modulesKey, buildModOf, List.mem_filterMap]
          refine ⟨(p1.importPath, "workspace:" ++ p1.basePath, some (src1 p1.dir)), ?_, ?_⟩
          · refine ⟨p1, hv1.mem_list, ?_⟩
            have hns1 : (p1.basePath != ft) = true := bne_iff_ne.mpr hv1.not_self
            have hns2 : (p1.basePath != ft ++ "_test") = true := bne_iff_ne.mpr hv1.not_self_test
            simp [modOfEntry, hv1.not_std, hv1.not_testBin, hm1, hft1, hv1.mem_linked, hns1, hns2]
            intro x hx hxeq
            exact hbaseOwn (List.mem_map.mpr ⟨x, hx, hxeq⟩)
          · simp [hv1.mem_linked]
        have hmem2 := (hmod _).mp hmem1
        simp only [modulesKey, buildModOf, List.mem_filterMap] at hmem2
        obtain ⟨⟨id2, orig2, s2⟩, ⟨q2, hq2mem, hq2eq⟩, hq2in⟩ := hmem2
        split at hq2in <;> try contradiction
        injection hq2in with hq2in'
        injection hq2in' with hidEq _ hsEq
        have hqid : q2.importPath = p2.importPath :=
          (modOfEntry_importPath hq2eq).trans (hidEq.trans hid)
        have hqp : q2 = p2 := huniq2 q2 (mem_prune.mpr ⟨hq2mem, modOfEntry_not_testBin hq2eq⟩)
          p2 (mem_prune.mpr ⟨hv2.mem_list, hv2.not_testBin⟩) hqid
        subst hqp
        unfold modOfEntry at hq2eq
        simp only [hv2.not_std, hv2.not_testBin, hm2, hft2, Option.isNone_some,
          Bool.and_false, Bool.or_false, Bool.not_true, Bool.false_eq_true, ↓reduceIte] at hq2eq
        split at hq2eq <;> try contradiction
        injection hq2eq with htuple
        injection htuple with _ hrest
        injection hrest with _ hs2
        have hsrcEq : some (src1 p1.dir) = some (src2 q2.dir) := hsEq.symm.trans hs2.symm
        injection hsrcEq with hdirEq
        simp [semanticDepOf, hm1, hm2, hid, hbase, hdirEq]

/-- Review 22 #5: a real package in a directory named `a.test` and the main
go generates for the tests of `m/a` have one import path, `m/a.test`. Over all
the rows of `go list -deps -test` an import path does not name one row (the
premise `collector_sound` had); without the generated mains it does. -/
def dotTestPkg : ListPkg :=
  ⟨"m/a.test", "m/a.test", "a.test", false, false, true, none, "", false⟩

def generatedMain : ListPkg :=
  ⟨"m/a.test", "m/a.test", "a", false, true, true, none, "", false⟩

theorem dotTest_not_unique :
    ¬ (∀ a ∈ [dotTestPkg, generatedMain], ∀ b ∈ [dotTestPkg, generatedMain],
        a.importPath = b.importPath → a = b) ∧
    prune [dotTestPkg, generatedMain] = [dotTestPkg] := by
  refine ⟨fun h => ?_, by decide⟩
  have hne : dotTestPkg ≠ generatedMain := by decide
  exact hne (h dotTestPkg (by simp) generatedMain (by simp) rfl)

/-- What of a row, besides its source, `collector_sound` needs alike on both
sides (`hid`, `hshape`). -/
structure RowShape where
  id : String
  base : String
  mainMod : Bool
  forTest : Option String
  mutableDir : Bool
  deriving DecidableEq

def shape (p : ListPkg) : RowShape :=
  ⟨p.importPath, p.basePath, p.isMainMod, p.forTest, p.isMutable⟩

/-- The row `collector_sound` is given, found. With the same links (`hlinks`)
and, for every valid linked dependency of the one side, a valid one of the
other with its shape (`hshapes`), the two tables give every valid linked
dependency of the one side a row of the other with the same `SemanticDep`: a
dependency that appears or goes changes the links or the shapes, and the
tables then say that the sources are alike. `hlinks` and `hshapes` are
premises: they say what a key must hold besides the two tables
(`links_not_in_the_tables`), and whether the engine's keys do is not proved
here. -/
theorem matching_row
    {src1 src2 : DirSource} {list1 list2 : List ListPkg} {binPkg : String}
    {linked1 linked2 : List String}
    (hlinks : linked1 = linked2)
    (hshapes : ∀ p1, ValidLinkedDep list1 binPkg linked1 p1 →
      ∃ p2, ValidLinkedDep list2 binPkg linked2 p2 ∧ shape p1 = shape p2)
    (huniq2 : ∀ a ∈ prune list2, ∀ b ∈ prune list2, a.importPath = b.importPath → a = b)
    (hown : SameKeySet (ownPkgHashes src1 list1) (ownPkgHashes src2 list2))
    (hmod : SameKeySet (modulesKey (buildModOf src1 list1 linked1) linked1)
                       (modulesKey (buildModOf src2 list2 linked2) linked2))
    {p1 : ListPkg} (hv1 : ValidLinkedDep list1 binPkg linked1 p1) :
    ∃ p2, ValidLinkedDep list2 binPkg linked2 p2 ∧
      semanticDepOf src1 p1 = semanticDepOf src2 p2 := by
  subst hlinks
  obtain ⟨p2, hv2, heq⟩ := hshapes p1 hv1
  refine ⟨p2, hv2, collector_sound huniq2 hown hmod hv1 hv2 ?_ ?_⟩
  · exact congrArg RowShape.id heq
  · exact ⟨congrArg RowShape.base heq, congrArg RowShape.mainMod heq,
           congrArg RowShape.forTest heq, congrArg RowShape.mutableDir heq⟩

/-- Review 22 #5: the two tables do not hold what a binary links. With the
plain packages `m/a` and `m/b` both collected, a binary that linked `m/a` and
now links `m/b` has the same `modulesKey` (plain packages of the main module
are in no `modOf`) and the same `ownPkgHashes` (which does not take the
links: the rows and their sources are the same), and other linked sources:
`matching_row` needs the links (`hlinks`). -/
def linkRoot : ListPkg := ⟨"m/p", "m/p", "p", false, false, true, none, "", false⟩
def linkA : ListPkg := ⟨"m/a", "m/a", "a", false, false, true, none, "", false⟩
def linkB : ListPkg := ⟨"m/b", "m/b", "b", false, false, true, none, "", false⟩
def linkMain : ListPkg := ⟨"m/p.test", "m/p.test", "p", false, true, true, none, "", false⟩
def linkRows : List ListPkg := [linkRoot, linkA, linkB, linkMain]

/-- The sources a binary with the links `linked` is built from. -/
def linkedSources (src : DirSource) (list : List ListPkg) (linked : List String) :
    List SemanticDep :=
  (list.filter fun p => decide (p.importPath ∈ linked)).map (semanticDepOf src)

theorem links_not_in_the_tables :
    let src : DirSource := fun dir => "content of " ++ dir
    modulesKey (buildModOf src linkRows ["m/a"]) ["m/a"] =
      modulesKey (buildModOf src linkRows ["m/b"]) ["m/b"] ∧
    linkedSources src linkRows ["m/a"] ≠ linkedSources src linkRows ["m/b"] := by
  decide

/-- Minimal counterexample 1 (Review 20 #1): dropping `ForTest` misses a
vendored external-test-only `bridge [p.test]` edit. -/
def vendorBridgePkg : ListPkg :=
  ⟨"dep.example/bridge [p.test]", "dep.example/bridge", "vendor/dep.example/bridge",
   false, false, false, some "p", "dep.example/bridge@v0.1.0", true⟩

theorem drop_forTest_unsound :
    let s1 : DirSource := fun _ => "return true"
    let s2 : DirSource := fun _ => "return false"
    let linked := ["dep.example/bridge [p.test]"]
    modulesKey (buildModOfReview19 s1 [vendorBridgePkg]) linked =
      modulesKey (buildModOfReview19 s2 [vendorBridgePkg]) linked ∧
    semanticDepOf s1 vendorBridgePkg ≠ semanticDepOf s2 vendorBridgePkg ∧
    modulesKey (buildModOf s1 [vendorBridgePkg] linked) linked ≠
      modulesKey (buildModOf s2 [vendorBridgePkg] linked) linked := by
  decide

/-- Minimal counterexample 2 (Review 21 #1): under `gomutator ./p` (or `go.work`
sibling / `testdata`), `internal/bridge [p.test]` has `isMainMod = true` and
`forTest = some "p"`, with no plain `internal/bridge` in `ownPkgs`. Review 20's
collector produced empty `ownPkgHashes` and empty `modulesKey` for both `"true"`
and `"false"`, whereas the fixed `buildModOf` distinguishes them. -/
def internalBridgePkg : ListPkg :=
  ⟨"m/internal/bridge [m/p.test]", "m/internal/bridge", "internal/bridge",
   false, false, true, some "m/p", "", false⟩

theorem drop_mainMod_forTest_unsound :
    let s1 : DirSource := fun _ => "return true"
    let s2 : DirSource := fun _ => "return false"
    let linked := ["m/internal/bridge [m/p.test]"]
    ownPkgHashes s1 [internalBridgePkg] = ownPkgHashes s2 [internalBridgePkg] ∧
    modulesKey (buildModOfReview20 s1 [internalBridgePkg] linked) linked =
      modulesKey (buildModOfReview20 s2 [internalBridgePkg] linked) linked ∧
    semanticDepOf s1 internalBridgePkg ≠ semanticDepOf s2 internalBridgePkg ∧
    modulesKey (buildModOf s1 [internalBridgePkg] linked) linked ≠
      modulesKey (buildModOf s2 [internalBridgePkg] linked) linked := by
  decide

/-! ## Part 2: Effective worker `GOFLAGS`, `quoteGoFlag`, and `Fin jobs` -/

def isSpaceChar (c : Char) : Bool :=
  c == ' ' || c == '\t' || c == '\n' || c == '\r'

/-- Exact model of `quoteGoFlag` in `internal/engine/exec.go` (matching Go's
`cmd/internal/quoted.Split`). -/
def quoteGoFlag (arg : String) : Option String :=
  let cs := arg.toList
  let sawSpace := cs.any isSpaceChar
  let sawSingle := cs.any (· == '\'')
  let sawDouble := cs.any (· == '"')
  let startsQuote := match cs with
    | c :: _ => c == '\'' || c == '"'
    | [] => false
  if !sawSpace && !startsQuote then some arg
  else if !sawSingle then some ("'" ++ arg ++ "'")
  else if !sawDouble then some ("\"" ++ arg ++ "\"")
  else none

/-- A variable's name is `GOFLAGS` where names are compared as written: every
system but Windows (`envNameEqual` with `caseInsensitive = false`). -/
def exactName (k : String) : Bool := k == "GOFLAGS"

/-- A variable's name is `GOFLAGS` whatever the case of its ASCII letters, as
on Windows (`goflags`, `GoFlags`). Go's `envNameEqual` uses
`strings.EqualFold` there, which folds letters outside ASCII too: the
definitions and theorems below take the comparison as a parameter
(`isGoFlags`) and hold for any, this one and `exactName` are for the
examples. -/
def foldName (k : String) : Bool := k.toList.map Char.toUpper == "GOFLAGS".toList

/-- Last `GOFLAGS=...` entry in `--worker-env` wins (`lastWorkerGoFlags`),
`GOFLAGS` being a name the system takes for it (`isGoFlags`). -/
def lastGoFlagsOverride (isGoFlags : String → Bool) : List (String × String) → Option String
  | [] => none
  | (k, v) :: rest =>
    match lastGoFlagsOverride isGoFlags rest with
    | some later => some later
    | none => if isGoFlags k then some v else none

/-- `{worker}` expansion on a list of segments around `"{worker}"`: `fixed s`
has no placeholder, `withWorker pre post` represents `pre ++ "{worker}" ++ post`
(or multiple occurrences via a list of pieces). -/
inductive FlagTemplate where
  | const (s : String)
  | templated (head : String) (tail : List String)
  deriving DecidableEq

def FlagTemplate.hasWorker : FlagTemplate → Bool
  | .const _ => false
  | .templated _ _ => true

def FlagTemplate.expand (t : FlagTemplate) (w : Nat) : String :=
  match t with
  | .const s => s
  | .templated h ts =>
    let ws := toString w
    ts.foldl (fun acc seg => acc ++ ws ++ seg) h

theorem FlagTemplate.expand_of_not_hasWorker (t : FlagTemplate) (h : t.hasWorker = false)
    (w1 w2 : Nat) : t.expand w1 = t.expand w2 := by
  cases t with
  | const s => rfl
  | templated _ _ => simp [FlagTemplate.hasWorker] at h

/-- Last `GOFLAGS` override template in `--worker-env`, by the system's
comparison of names (`isGoFlags`). -/
def lastGoFlagsTemplate (isGoFlags : String → Bool) :
    List (String × FlagTemplate) → Option FlagTemplate
  | [] => none
  | (k, v) :: rest =>
    match lastGoFlagsTemplate isGoFlags rest with
    | some later => some later
    | none => if isGoFlags k then some v else none

/-- Run configuration for worker `GOFLAGS` across `jobs` workers (`0 .. jobs-1`).
`isGoFlags` is how the system the tests run on compares a variable's name
with `GOFLAGS` (`exactName`, or one that folds case on Windows): the names in
`workerEnv` are as written, not normalized (Review 22 #5:
`name_comparison_decides_override`). -/
structure GoFlagsEnv where
  jobs : Nat
  defaultFlags : String
  workerEnv : List (String × FlagTemplate)
  overlayPath : String
  isGoFlags : String → Bool

/-- Matches `e.goFlagsDependsOnWorker()` in `internal/engine/exec.go`: true iff
`jobs > 1` and the final effective `GOFLAGS` override contains `{worker}`. -/
def goFlagsDependsOnWorker (e : GoFlagsEnv) : Bool :=
  decide (1 < e.jobs) &&
    match lastGoFlagsTemplate e.isGoFlags e.workerEnv with
    | some t => t.hasWorker
    | none => false

/-- Exact `GOFLAGS` value observed by worker `w` (or `none` if `overlayPath`
cannot be quoted). -/
def effectiveGoFlags (e : GoFlagsEnv) (w : Nat) : Option String :=
  match quoteGoFlag ("-overlay=" ++ e.overlayPath) with
  | none => none
  | some ov =>
    let base := match lastGoFlagsTemplate e.isGoFlags e.workerEnv with
      | some t => t.expand w
      | none => e.defaultFlags
    some (if base == "" then ov else base ++ " " ++ ov)

/-- Derived uniformity over active workers `Fin e.jobs`: when
`goFlagsDependsOnWorker e = false`, every active worker `w : Fin e.jobs`
observes the exact same `effectiveGoFlags` as worker `0` (covering both
`jobs = 1` with `slot{worker}` and `jobs > 1` without `{worker}`). -/
theorem worker_uniform_of_not_depends (e : GoFlagsEnv)
    (h : goFlagsDependsOnWorker e = false) (w : Fin e.jobs) :
    effectiveGoFlags e w.val = effectiveGoFlags e 0 := by
  by_cases hj : e.jobs ≤ 1
  · have hw : w.val = 0 := by omega
    rw [hw]
  · have h1 : decide (1 < e.jobs) = true := decide_eq_true (by omega)
    simp only [goFlagsDependsOnWorker, h1, Bool.true_and] at h
    unfold effectiveGoFlags
    cases quoteGoFlag ("-overlay=" ++ e.overlayPath) with
    | none => rfl
    | some ov =>
      cases hlast : lastGoFlagsTemplate e.isGoFlags e.workerEnv with
      | none => rfl
      | some t =>
        simp only [hlast] at h
        simp [FlagTemplate.expand_of_not_hasWorker t h w.val 0]

/-- Mutant/binary read record for `GOFLAGS`. -/
structure GoFlagsRecord where
  blind : Bool
  recorded : Option String
  deriving DecidableEq

/-- Fixed recorder: never skips `GOFLAGS`, marks `blind = true` if
`goFlagsDependsOnWorker e` (or overlay unquoteable), else records worker `0`'s
effective `GOFLAGS`. -/
def recordGoFlags (e : GoFlagsEnv) (observed : Bool) : GoFlagsRecord :=
  if !observed then ⟨false, none⟩
  else if goFlagsDependsOnWorker e then ⟨true, none⟩
  else match effectiveGoFlags e 0 with
    | some v => ⟨false, some v⟩
    | none => ⟨true, none⟩

/-- Reuse check on target environment `e'`: requires `!rec.blind` and, when a
value was recorded, `!goFlagsDependsOnWorker e'` (matching Go's
`"worker-dependent"` sentinel in `readHash` and `envHash` scope) and matching
`effectiveGoFlags e' 0`. -/
def goFlagsReusable (e' : GoFlagsEnv) (rec : GoFlagsRecord) : Bool :=
  if rec.blind then false
  else match rec.recorded with
    | none => true
    | some v => !goFlagsDependsOnWorker e' && (effectiveGoFlags e' 0 == some v)

/-- Soundness over active workers: if a test observed `GOFLAGS` in `e` and reuse
is accepted in `e'`, then every active worker `w1 : Fin e.jobs` and
`w2 : Fin e'.jobs` observes the exact same quoted `GOFLAGS` string. -/
theorem goflags_reuse_sound (e e' : GoFlagsEnv)
    (hre : goFlagsReusable e' (recordGoFlags e true) = true)
    (w1 : Fin e.jobs) (w2 : Fin e'.jobs) :
    effectiveGoFlags e' w2.val = effectiveGoFlags e w1.val := by
  unfold recordGoFlags at hre
  cases hd : goFlagsDependsOnWorker e with
  | true => simp [hd, goFlagsReusable] at hre
  | false =>
    simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte, hd] at hre
    cases he0 : effectiveGoFlags e 0 with
    | none => simp [he0, goFlagsReusable] at hre
    | some v =>
      simp only [he0, goFlagsReusable, Bool.false_eq_true, ↓reduceIte,
        Bool.and_eq_true, Bool.not_eq_true', beq_iff_eq] at hre
      obtain ⟨hd', he0'⟩ := hre
      rw [worker_uniform_of_not_depends e' hd' w2,
          worker_uniform_of_not_depends e hd w1, he0', he0]

/-- Buggy reuse check from Review 21 #2: omitted `!goFlagsDependsOnWorker e'`
when comparing worker `0`'s `GOFLAGS`. -/
def goFlagsReusableNoTargetCheck (e' : GoFlagsEnv) (rec : GoFlagsRecord) : Bool :=
  if rec.blind then false
  else match rec.recorded with
    | none => true
    | some v => effectiveGoFlags e' 0 == some v

/-- Minimal counterexample for Review 21 #2: `slot{worker}` recorded at `-j 1`
is uniform across `Fin 1`, but switching to `-j 2` exposes `"-tags=slot1 ..."`
on worker `1`; omitting the target check falsely approves reuse, whereas
`goFlagsReusable` rejects it. -/
def envJobs1 : GoFlagsEnv :=
  ⟨1, "", [("GOFLAGS", .templated "-tags=slot" [""])], "/tmp/ov.json", exactName⟩

def envJobs2 : GoFlagsEnv :=
  ⟨2, "", [("GOFLAGS", .templated "-tags=slot" [""])], "/tmp/ov.json", exactName⟩

theorem jobs1_to_jobs2_unsound_without_target_check :
    goFlagsDependsOnWorker envJobs1 = false ∧
    goFlagsReusableNoTargetCheck envJobs2 (recordGoFlags envJobs1 true) = true ∧
    goFlagsReusable envJobs2 (recordGoFlags envJobs1 true) = false ∧
    effectiveGoFlags envJobs2 1 ≠ effectiveGoFlags envJobs1 0 := by
  decide

/-- Review 21 #4: when a later `--worker-env=GOFLAGS=-tags=fixed` overrides an
earlier `{worker}` entry at `-j 2`, `goFlagsDependsOnWorker` is `false`, the run
is not marked `Blind`, and an unedited rerun is reusable. -/
def envOverriddenFixed : GoFlagsEnv :=
  ⟨2, "", [("GOFLAGS", .templated "-tags=slot" [""]), ("GOFLAGS", .const "-tags=fixed")],
   "/tmp/my cache/ov.json", exactName⟩

theorem later_fixed_override_reusable :
    goFlagsDependsOnWorker envOverriddenFixed = false ∧
    (recordGoFlags envOverriddenFixed true).blind = false ∧
    goFlagsReusable envOverriddenFixed (recordGoFlags envOverriddenFixed true) = true ∧
    effectiveGoFlags envOverriddenFixed 1 = some "-tags=fixed '-overlay=/tmp/my cache/ov.json'" := by
  decide

/-- Minimal counterexample for Review 20 #5 (`skipEnv["GOFLAGS"]` under explicit
`--worker-env=GOFLAGS=-p=2` when parent `TMPDIR` changes). -/
def recordGoFlagsSkipExplicit (e : GoFlagsEnv) (observed : Bool) : GoFlagsRecord :=
  if !observed || (lastGoFlagsTemplate e.isGoFlags e.workerEnv).isSome then ⟨false, none⟩
  else recordGoFlags e observed

def envTmpA : GoFlagsEnv :=
  ⟨2, "", [("GOFLAGS", .const "-p=2")], "/pathA/ov.json", exactName⟩

def envTmpB : GoFlagsEnv :=
  ⟨2, "", [("GOFLAGS", .const "-p=2")], "/pathB/ov.json", exactName⟩

theorem skip_worker_goflags_unsound :
    goFlagsReusable envTmpB (recordGoFlagsSkipExplicit envTmpA true) = true ∧
    goFlagsReusable envTmpB (recordGoFlags envTmpA true) = false ∧
    effectiveGoFlags envTmpA 0 ≠ effectiveGoFlags envTmpB 0 := by
  decide

/-- Review 22 #5: `--worker-env=GOFLAGS=-p=2` and then
`--worker-env=goflags=-tags=w{worker}` at `-j 2`. Where names are compared as
written the second is another variable: every worker has `-p=2`. Where case
is folded (Windows) it is the last `GOFLAGS`: worker 0 has `-tags=w0` and
worker 1 `-tags=w1` (as `mergeWorkerEnv` gives them), the flags depend on the
worker, and a record of them is blind. The comparison is the system's, a
part of the environment (`GoFlagsEnv.isGoFlags`): a model that compared as
written everywhere would call the second run's flags uniform. -/
def envTwoCases (isGoFlags : String → Bool) : GoFlagsEnv :=
  ⟨2, "", [("GOFLAGS", .const "-p=2"), ("goflags", .templated "-tags=w" [""])], "/c/ov",
   isGoFlags⟩

theorem name_comparison_decides_override :
    goFlagsDependsOnWorker (envTwoCases exactName) = false ∧
    effectiveGoFlags (envTwoCases exactName) 0 = some "-p=2 -overlay=/c/ov" ∧
    effectiveGoFlags (envTwoCases exactName) 1 = some "-p=2 -overlay=/c/ov" ∧
    goFlagsDependsOnWorker (envTwoCases foldName) = true ∧
    effectiveGoFlags (envTwoCases foldName) 0 = some "-tags=w0 -overlay=/c/ov" ∧
    effectiveGoFlags (envTwoCases foldName) 1 = some "-tags=w1 -overlay=/c/ov" ∧
    (recordGoFlags (envTwoCases foldName) true).blind = true := by
  decide

end GomutatorSpec.CacheInputs
