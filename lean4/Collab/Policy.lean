import Collab.Scope

/-!
# Write and landing policy

Model of `policy.judgeOwn` in `internal/hook/policy.go` (editor and commit hooks of a task worktree)
and of the scope check in `internal/leftover/scope.go` (the queue). Both read the config of the base
branch at the time of the check. `collab start` (`internal/task/start.go`) refused overlaps against the
`shared` list of the base config at the time of the start.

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

end Collab.Policy
