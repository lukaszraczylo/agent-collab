import Mathlib

/-!
# Scope claims

Model of `internal/scope/scope.go`. A normalised repository path is its list of components;
the root prefix `.` is the empty list. `scope.Covers` (`p == prefix || HasPrefix(p, prefix+"/")`)
is the list-prefix relation on components, because `scope.Normalize` cleans every path
(no empty, `.` or `..` component, no trailing slash).

Omitted: the string encoding itself, symlinks, and Unicode normalisation.
-/

namespace Collab.Scope

/-- A normalised path: its components. `[]` is the root `.`. -/
abbrev Path := List String

/-- `scope.Covers(prefix, p)`. -/
def Covers (pre p : Path) : Prop := pre <+: p

/-- `scope.Overlap(a, b)`. -/
def Overlap (a b : Path) : Prop := Covers a b ∨ Covers b a

/-- `scope.Allowed(p, list)`. -/
def Allowed (p : Path) (l : List Path) : Prop := ∃ s ∈ l, Covers s p

theorem covers_trans {a b c : Path} (h₁ : Covers a b) (h₂ : Covers b c) : Covers a c :=
  List.IsPrefix.trans h₁ h₂

/-- Two prefixes of one path always overlap: one of them is a prefix of the other. -/
theorem overlap_of_common {a b p : Path} (ha : Covers a p) (hb : Covers b p) : Overlap a b := by
  unfold Overlap Covers at *
  rcases List.prefix_or_prefix_of_prefix ha hb with h | h
  · exact Or.inl h
  · exact Or.inr h

/-- `scope.Clashes` reports no clash for the pair `(w, hp)`: `w` or `hp` lies under a shared
prefix, or they do not overlap. -/
def NoClash (shared : List Path) (w hp : Path) : Prop :=
  Allowed w shared ∨ Allowed hp shared ∨ ¬ Overlap w hp

/-- Soundness of `scope.Clashes`: when it reports no clash for a wanted prefix and a held prefix,
every path that both cover is a shared path. Hence two live tasks that passed `collab start`
can only both change shared paths (the queue scope check adds `generated` paths). -/
theorem no_clash_disjoint {shared : List Path} {w hp p : Path}
    (h : NoClash shared w hp) (hw : Covers w p) (hh : Covers hp p) : Allowed p shared := by
  rcases h with ⟨s, hs, hsw⟩ | ⟨s, hs, hsh⟩ | hno
  · exact ⟨s, hs, covers_trans hsw hw⟩
  · exact ⟨s, hs, covers_trans hsh hh⟩
  · exact absurd (overlap_of_common hw hh) hno

/-! ## Hypothesis: one path, one spelling

`no_clash_disjoint` speaks about component strings. The file system decides which strings name
the same file. On a case-insensitive file system (APFS and HFS+ defaults on macOS, NTFS on
Windows) `Pkg` and `pkg` are one directory, but `scope.Overlap` compares bytes. -/

/-- Covers after a component fold `f` (for example ASCII lower case). -/
def CoversBy (f : String → String) (pre p : Path) : Prop := pre.map f <+: p.map f

/-- Counterexample: byte comparison reports no overlap for `Pkg` and `pkg/x.go`, yet on a
case-insensitive file system both claims cover the file `pkg/x.go`. -/
theorem case_fold_breaks_disjointness :
    ¬ Overlap ["Pkg"] ["pkg", "x.go"] ∧
    CoversBy String.toLower ["Pkg"] ["pkg", "x.go"] ∧
    CoversBy String.toLower ["pkg", "x.go"] ["pkg", "x.go"] := by
  refine ⟨?_, ?_, ?_⟩
  · unfold Overlap Covers
    simp
  · unfold CoversBy; decide +kernel
  · unfold CoversBy; exact List.prefix_refl _

/-- `scope.Clashes` with the fold `f` in its overlap test (`scope.overlapFolded`, `f` = lower case).
Shared exemptions stay exact, which only adds clashes. -/
def NoClashBy (f : String → String) (shared : List Path) (w hp : Path) : Prop :=
  Allowed w shared ∨ Allowed hp shared ∨ ¬ (CoversBy f w hp ∨ CoversBy f hp w)

/-- `scope.AllowedFold(p, list)` for the fold `f` (lower case). -/
def AllowedBy (f : String → String) (p : Path) (l : List Path) : Prop := ∃ s ∈ l, CoversBy f s p

/-- `AllowedFold` refuses every path that `Allowed` covers. -/
theorem allowed_implies_by (f : String → String) {p : Path} {l : List Path} (h : Allowed p l) :
    AllowedBy f p l :=
  let ⟨s, hs, hp⟩ := h
  ⟨s, hs, List.IsPrefix.map f hp⟩

/-- Soundness of the folded clash test: when it reports no clash, every path that both claims
cover under the fold is shared under the fold. With `f = id` this is `no_clash_disjoint`. -/
theorem no_clash_disjoint_by (f : String → String) {shared : List Path} {w hp p : Path}
    (h : NoClashBy f shared w hp) (hw : CoversBy f w p) (hh : CoversBy f hp p) :
    ∃ s ∈ shared, CoversBy f s p := by
  unfold CoversBy at *
  rcases h with ⟨s, hs, hsw⟩ | ⟨s, hs, hsh⟩ | hno
  · exact ⟨s, hs, (hsw.map f).trans hw⟩
  · exact ⟨s, hs, (hsh.map f).trans hh⟩
  · exact absurd (List.prefix_or_prefix_of_prefix hw hh) hno

/-- Folding only adds clashes: an exact overlap is still a folded overlap. -/
theorem overlap_implies_folded (f : String → String) {a b : Path} (h : Overlap a b) :
    CoversBy f a b ∨ CoversBy f b a := by
  unfold Overlap Covers at h
  unfold CoversBy
  rcases h with h | h
  · exact Or.inl (h.map f)
  · exact Or.inr (h.map f)

/-- The folded test refuses the pair that `case_fold_breaks_disjointness` lets through. -/
theorem folded_refuses_case_pair :
    ¬ NoClashBy String.toLower [] ["Pkg"] ["pkg", "x.go"] := by
  unfold NoClashBy Allowed CoversBy
  simp only [List.not_mem_nil, false_and, exists_false, false_or, not_not]
  left; decide +kernel

end Collab.Scope
