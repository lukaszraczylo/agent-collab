import Mathlib

/-!
# Revert guard

Model of `internal/guard/guard.go`. Commits form a preorder `≤` ("is an ancestor of").
The window of a task is `guard.window`: the commits in `git log BaseSHA..BaseTip`, which are the
ancestors of the tip that are not ancestors of `BaseSHA`. The landing passes `check.Input.BaseSHA`
from `guardBase` (`internal/queue/guardbase.go`), not the stored task base alone.

Line model: the lines of one file are a `Finset` of line texts. Omitted: line order, duplicate
lines, renames, binary files and submodules.
-/

namespace Collab.Guard

section Window

variable {C : Type*} [Preorder C]

/-- `guard.window`: commits in `base..tip`. -/
def InWindow (base tip c : C) : Prop := c ≤ tip ∧ ¬ c ≤ base

/-- `lander.guardBase`: the older of the stored base and the merge base `m` of the branch and the base
tip. The stored base counts only when it is an ancestor of `m`; otherwise the merge base stands. -/
noncomputable def guardBase (stored m : C) : C := by
  classical exact if stored ≤ m then stored else m

theorem guardBase_le (s m : C) : guardBase s m ≤ m := by
  unfold guardBase
  split_ifs with h
  · exact h
  · exact le_rfl

theorem guardBase_of_le {s m : C} (h : s ≤ m) : guardBase s m = s := by
  unfold guardBase
  simp [h]

theorem guardBase_of_not_le {s m : C} (h : ¬ s ≤ m) : guardBase s m = m := by
  unfold guardBase
  simp [h]

/-- Recomputing the base only widens the window: every commit that the merge-base window holds is in
the window of `guardBase`, whatever the stored base says. A task cannot narrow its window by storing
a newer base. -/
theorem window_widens {s m tip c : C} (h : InWindow m tip c) : InWindow (guardBase s m) tip c :=
  ⟨h.1, fun hc => h.2 (le_trans hc (guardBase_le s m))⟩

/-- When the stored base is the older one, the window is the stored window. -/
theorem window_of_older_stored {s m tip c : C} (hs : s ≤ m) :
    InWindow (guardBase s m) tip c ↔ InWindow s tip c := by
  rw [guardBase_of_le hs]

/-- The window is closed under descendants below the tip: a commit built on a window commit is
in the window too. -/
theorem window_up_closed {base tip c d : C} (hc : InWindow base tip c) (hcd : c ≤ d)
    (hd : d ≤ tip) : InWindow base tip d :=
  ⟨hd, fun hdb => hc.2 (le_trans hcd hdb)⟩

/-- Line hits (`guard.blameHits`). `git blame` at the tip names, for a line, the last commit that
changed it, which descends from the commit that introduced the line. So the guard flags the removal
of every line introduced in the window. -/
theorem blame_hit_complete {base tip intro blamed : C}
    (hintro : InWindow base tip intro) (hblame : intro ≤ blamed) (htip : blamed ≤ tip) :
    InWindow base tip blamed :=
  window_up_closed hintro hblame htip

end Window

section Lines

/-- One file at the task start (`base`), at the base tip (`tip`) and at the rebased task head (`head`). -/
structure FileState where
  base : Finset String
  tip : Finset String
  head : Finset String

/-- Lines that the window added. -/
def windowAdded (s : FileState) : Finset String := s.tip \ s.base

/-- Lines that the window removed. -/
def windowRemoved (s : FileState) : Finset String := s.base \ s.tip

/-- The task undoes landed work: it drops a line the window added, or keeps a line the window removed. -/
def Reverts (s : FileState) : Prop :=
  (∃ l ∈ windowAdded s, l ∉ s.head) ∨ (∃ l ∈ windowRemoved s, l ∈ s.head)

/-- The guard before this model: a hit only for a removed tip line from the window (`blameHits`). -/
def flagsRemoved (s : FileState) : Prop := ∃ l ∈ windowAdded s, l ∉ s.head

/-- Counterexample: the window removed `legacy()`, the task kept it from its old base. The task
reverts landed work and the line-removal guard reports nothing. -/
theorem removed_only_misses_restore :
    let s : FileState := ⟨{"a", "legacy()"}, {"a"}, {"a", "legacy()"}⟩
    Reverts s ∧ ¬ flagsRemoved s := by
  refine ⟨Or.inr ⟨"legacy()", by decide +kernel, by decide +kernel⟩, ?_⟩
  unfold flagsRemoved windowAdded
  decide +kernel

/-- A line that carries no letter or digit (`}`, blank) is too common to judge (`guard.judgeable`).
The model tests ASCII letters and digits; the code tests Unicode ones. No theorem depends on the choice. -/
def Trivial (l : String) : Prop := ∀ c ∈ l.toList, ¬ c.isAlphanum

/-- The repair (`guard.restoredHits`): a task line is a restore hit when the task adds it, the
start of the task had it, the tip does not, and it is not trivial. -/
def RestoreHit (s : FileState) (l : String) : Prop :=
  l ∈ s.head ∧ l ∉ s.tip ∧ l ∈ s.base ∧ ¬ Trivial l

/-- Completeness: every kept line that the window removed is a hit, unless it is trivial. -/
theorem restore_complete {s : FileState} {l : String} (hl : l ∈ windowRemoved s) (hh : l ∈ s.head)
    (hnt : ¬ Trivial l) : RestoreHit s l := by
  unfold windowRemoved at hl
  rw [Finset.mem_sdiff] at hl
  exact ⟨hh, hl.2, hl.1, hnt⟩

/-- Precision: a hit is always a reverted removal. A line that is still at the tip is never a hit,
so a common line such as `return err` cannot trigger while the tip keeps a copy. -/
theorem restore_sound {s : FileState} {l : String} (h : RestoreHit s l) :
    l ∈ windowRemoved s ∧ l ∈ s.head := by
  unfold windowRemoved
  exact ⟨Finset.mem_sdiff.mpr ⟨h.2.2.1, h.2.1⟩, h.1⟩

/-- Both checks together flag every revert of a non-trivial line. -/
theorem guard_complete {s : FileState} (hr : Reverts s)
    (hnt : ∀ l ∈ windowRemoved s, ¬ Trivial l) :
    flagsRemoved s ∨ ∃ l, RestoreHit s l := by
  rcases hr with h | ⟨l, hl, hh⟩
  · exact Or.inl h
  · exact Or.inr ⟨l, restore_complete hl hh (hnt l hl)⟩

end Lines

end Collab.Guard
