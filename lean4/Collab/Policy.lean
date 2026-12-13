import Collab.Scope

/-!
# Write and landing policy

Model of `policy.judgeOwn` in `internal/hook/policy.go` (editor and commit hooks of a task worktree)
and of the scope check in `internal/leftover/scope.go` (the queue). Both read the config of the base
branch at the time of the check. `collab start` (`internal/task/start.go`) refused overlaps against the
`shared` list of the base config at the time of the start.

`collab scope add` and `collab scope rm` (`task.Amend` in `internal/task/amend.go`) change the scope of one
live task under the registry lock, with the clash test of `task.Start` (`checkFree`).

`collab start --allow-protected` and `collab scope add --allow-protected` set `AllowProtected` on the task, and
`scope add` refuses a prefix that overlaps a protected path while the task is not approved (`task.Amend`,
`requireApproved`). The approval alone changes no scope.

Omitted: the base checkout and other branches (`policy.judgeOther`), ignored files and the `.git`
directory.
-/

namespace Collab.Policy

open Collab.Scope

structure Config where
  shared : List Path
  generated : List Path

/-- A path every task may change. -/
def Common (c : Config) (p : Path) : Prop := Allowed p c.shared ∨ Allowed p c.generated

/-- A path of another live task: it lies under one of its prefixes. -/
def HeldByOther (others : List (List Path)) (p : Path) : Prop := ∃ s ∈ others, Allowed p s

/-- The rule before the fix, in the hook and the queue: the own scope, a shared path or a
generated path. -/
def allowedOld (c : Config) (own : List Path) (p : Path) : Prop := Allowed p own ∨ Common c p

/-- Counterexample: both tasks started while `docs` was shared, so `collab start` saw no clash. A
later landing removed `docs` from `shared`. Now both tasks may change `docs/a.md`. -/
theorem shared_drift_breaks_exclusion :
    let start : Config := ⟨[["docs"]], []⟩
    let now : Config := ⟨[], []⟩
    NoClashBy id start.shared ["docs"] ["docs", "a.md"] ∧
    allowedOld now [["docs"]] ["docs", "a.md"] ∧
    allowedOld now [["docs", "a.md"]] ["docs", "a.md"] ∧
    ¬ Common now ["docs", "a.md"] := by
  refine ⟨Or.inl ⟨["docs"], by simp, List.prefix_refl _⟩, ?_, ?_, ?_⟩
  · exact Or.inl ⟨["docs"], by simp, by simp [Covers]⟩
  · exact Or.inl ⟨["docs", "a.md"], by simp, List.prefix_refl _⟩
  · simp [Common, Allowed]

/-- The rule after the fix (`policy.judgeOwn`, `leftover.scopeCheck`): a path that another live task
also holds must be common under the current config. -/
def allowed (c : Config) (own : List Path) (others : List (List Path)) (p : Path) : Prop :=
  allowedOld c own p ∧ (HeldByOther others p → Common c p)

/-- Exclusion holds for any config history: what one task may change and another live task holds is
common under the config of the check. -/
theorem exclusive (c : Config) (own : List Path) (others : List (List Path)) (p : Path)
    (h : allowed c own others p) (held : HeldByOther others p) : Common c p :=
  h.2 held

/-- The fix only refuses paths that the old rule let through because of a drifted claim: with the
start-time config still in force, `collab start` guarantees that no path changes its answer. -/
theorem allowed_eq_old_without_drift (c : Config) (own : List Path) (others : List (List Path))
    (hstart : ∀ s ∈ others, ∀ w ∈ own, ∀ hp ∈ s, NoClashBy id c.shared w hp) (p : Path) :
    allowed c own others p ↔ allowedOld c own p := by
  constructor
  · exact fun h => h.1
  · intro h
    refine ⟨h, fun ⟨s, hs, hp⟩ => ?_⟩
    rcases h with ⟨w, hw, hwp⟩ | hc
    · obtain ⟨q, hq, hqp⟩ := hp
      obtain ⟨t, ht, htp⟩ := no_clash_disjoint_by id (hstart s hs w hw q hq)
        (by simpa [CoversBy, Covers] using hwp) (by simpa [CoversBy, Covers] using hqp)
      exact Or.inl ⟨t, ht, by simpa [CoversBy, Covers] using htp⟩
    · exact hc

/-! ## Amending a scope

`task.Amend` in `internal/task/amend.go`. The registry holds the live scopes. The model puts the
amended task first and the scopes of the other live tasks in `others`. -/

/-- Two claim lists never clash (`scope.Clashes` finds nothing for a wanted list against a held
list). -/
def Compatible (f : String → String) (shared : List Path) (a b : List Path) : Prop :=
  ∀ w ∈ a, ∀ h ∈ b, NoClashBy f shared w h

/-- The live claims are pairwise clash free outside `shared`: the invariant that `collab start`
(`checkFree`) keeps. `f` is the fold of `scope.overlapFolded`. -/
def Disjoint (f : String → String) (shared : List Path) (claims : List (List Path)) : Prop :=
  claims.Pairwise (Compatible f shared)

/-- A prefix under a prefix that is clash free against `h` is clash free against `h`, so adding a
prefix that the task already covers needs no clash check (`Amend` skips it). -/
theorem noClashBy_of_covered (f : String → String) {shared : List Path} {c w h : Path}
    (hc : Covers c w) (hn : NoClashBy f shared c h) : NoClashBy f shared w h := by
  unfold NoClashBy CoversBy at *
  rcases hn with ⟨s, hs, hsc⟩ | hh | hno
  · exact Or.inl ⟨s, hs, covers_trans hsc hc⟩
  · exact Or.inr (Or.inl hh)
  · refine Or.inr (Or.inr fun hov => hno ?_)
    have hc' : c.map f <+: w.map f := hc.map f
    rcases hov with h1 | h2
    · exact Or.inl (hc'.trans h1)
    · rcases List.prefix_or_prefix_of_prefix h2 hc' with h3 | h3
      · exact Or.inr h3
      · exact Or.inl h3

/-- `Amend` for `scope add`: each requested prefix is already covered by the task or is clash free
against every other live claim (`checkFree` on `registry.Claims` without the task). The new scope
keeps the claims pairwise clash free. -/
theorem amend_add_disjoint (f : String → String) (shared : List Path) (own add : List Path)
    (others : List (List Path)) (pre : Disjoint f shared (own :: others))
    (free : ∀ w ∈ add, Allowed w own ∨ ∀ b ∈ others, ∀ h ∈ b, NoClashBy f shared w h) :
    Disjoint f shared ((own ++ add) :: others) := by
  unfold Disjoint at *
  rw [List.pairwise_cons] at pre ⊢
  refine ⟨fun b hb w hw h hh => ?_, pre.2⟩
  rcases List.mem_append.1 hw with hw | hw
  · exact pre.1 b hb w hw h hh
  · rcases free w hw with ⟨c, hc, hcw⟩ | hf
    · exact noClashBy_of_covered f hcw (pre.1 b hb c hc h hh)
    · exact hf b hb h hh

/-- After an add, a path that the amended task and another live task both cover is a shared path:
the exclusion of `collab start` survives the amend. -/
theorem amend_add_shared_only (f : String → String) (shared : List Path) (own add : List Path)
    (others : List (List Path)) (pre : Disjoint f shared (own :: others))
    (free : ∀ w ∈ add, Allowed w own ∨ ∀ b ∈ others, ∀ h ∈ b, NoClashBy f shared w h)
    {b : List Path} (hb : b ∈ others) {w h p : Path} (hw : w ∈ own ++ add) (hh : h ∈ b)
    (cw : CoversBy f w p) (ch : CoversBy f h p) : ∃ s ∈ shared, CoversBy f s p := by
  have post := amend_add_disjoint f shared own add others pre free
  unfold Disjoint at post
  rw [List.pairwise_cons] at post
  exact no_clash_disjoint_by f (post.1 b hb w hw h hh) cw ch

/-- `Amend` for `scope rm`: the new scope drops the removed prefixes (`removeFrom`). -/
def removeFrom (own rm : List Path) : List Path := own.filter fun s => !rm.contains s

/-- No changed path lies under a removed prefix. `changed` is the committed diff
(`git diff --name-only <base>...agent/<id>`) plus the uncommitted and untracked paths of the
task worktree (`git status --porcelain --untracked-files=all`). -/
def RemovalSafe (changed rm : List Path) : Prop := ∀ r ∈ rm, ∀ p ∈ changed, ¬ Covers r p

/-- Removing prefixes keeps the claims pairwise clash free: fewer prefixes only drop pairs. -/
theorem amend_rm_disjoint (f : String → String) (shared : List Path) (own rm : List Path)
    (others : List (List Path)) (pre : Disjoint f shared (own :: others)) :
    Disjoint f shared (removeFrom own rm :: others) := by
  unfold Disjoint at *
  rw [List.pairwise_cons] at pre ⊢
  exact ⟨fun b hb w hw h hh => pre.1 b hb w (List.mem_filter.1 hw).1 h hh, pre.2⟩

/-- `Amend` refuses to remove a prefix that covers a changed path, so no removed prefix does. -/
theorem amend_rm_covers_no_changed {changed rm : List Path} (safe : RemovalSafe changed rm)
    {r p : Path} (hr : r ∈ rm) (hp : p ∈ changed) : ¬ Covers r p :=
  safe r hr p hp

/-- After a safe removal, every changed path that was in scope is still in scope, so the branch
passes the scope check of `collab submit` and of the queue as before. -/
theorem amend_rm_keeps_changed {changed rm own : List Path} (safe : RemovalSafe changed rm)
    {p : Path} (hp : p ∈ changed) (h : Allowed p own) : Allowed p (removeFrom own rm) := by
  obtain ⟨s, hs, hsp⟩ := h
  have hn : s ∉ rm := fun hmem => safe s hmem p hp hsp
  exact ⟨s, List.mem_filter.2 ⟨hs, by simpa using hn⟩, hsp⟩

/-- `Amend` refuses to remove the last prefix: when it keeps at least one, the scope is not empty. -/
theorem amend_rm_nonempty {own rm : List Path} (keep : ∃ s ∈ own, s ∉ rm) :
    removeFrom own rm ≠ [] := by
  obtain ⟨s, hs, hn⟩ := keep
  intro h
  have : s ∈ removeFrom own rm := List.mem_filter.2 ⟨hs, by simpa using hn⟩
  simp [h] at this

/-! ## Protected paths and approval

`task.Amend` with `AllowProtected`. `prot` is `Config.ProtectedPaths()` of the base config (the config
file and the `protect` entries). -/

/-- The guard of `scope add`: an approved task may add any prefix; otherwise no added prefix overlaps a
protected path (`requireApproved`). -/
def ProtectOk (prot : List Path) (approved : Bool) (add : List Path) : Prop :=
  approved = true ∨ ∀ w ∈ add, ∀ q ∈ prot, ¬ Overlap w q

/-- Without approval, a prefix that passes the guard covers no protected path, so the new scope cannot
let the task change one. -/
theorem protect_guard_sound {prot add : List Path} (h : ProtectOk prot false add)
    {w p : Path} (hw : w ∈ add) (hc : Covers w p) : ¬ Allowed p prot := by
  rcases h with h | h
  · exact absurd h (by decide)
  · rintro ⟨q, hq, hqp⟩
    exact h w hw q hq (overlap_of_common hc hqp)

/-- An approve-only call adds no prefix, so the new scope is the old one and the claims stay pairwise
clash free. Approving a queued task is safe for the same reason: the queue reads the same scope. -/
theorem amend_approve_disjoint (f : String → String) (shared : List Path) (own : List Path)
    (others : List (List Path)) (pre : Disjoint f shared (own :: others)) :
    Disjoint f shared ((own ++ ([] : List Path)) :: others) := by
  simpa using pre

end Collab.Policy
