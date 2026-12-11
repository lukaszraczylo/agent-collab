import Mathlib

/-!
# Ratchet

Model of `newLines` in `internal/leftover/ratchet.go`. A key is an output line after `lines`
(trimmed, blank lines dropped) and `dropPositions`. `base k` is the count of `k` in the base
output (`countLines`). The loop walks the head output and emits a key at the occurrence where its
running count `seen` first exceeds `base`.

Omitted: the text of the finding (the head line as printed), the regular expression of
`dropPositions`, and the command runs.
-/

namespace Collab.Ratchet

variable {K : Type*} [DecidableEq K]

/-- The loop of `newLines`, from the running counts `seen`. -/
def emit (base : K → ℕ) : List K → (K → ℕ) → List K
  | [], _ => []
  | k :: ks, seen =>
    let seen' := Function.update seen k (seen k + 1)
    (if seen' k = base k + 1 then [k] else []) ++ emit base ks seen'

/-- Exact count: from the running counts `seen`, a key is emitted once when its count crosses
`base` within the remaining lines, and never otherwise. -/
theorem count_emit (base : K → ℕ) (l : List K) (seen : K → ℕ) (k : K) :
    (emit base l seen).count k =
      if seen k ≤ base k ∧ base k < seen k + l.count k then 1 else 0 := by
  induction l generalizing seen with
  | nil => simp [emit]
  | cons a ks ih =>
    simp only [emit, List.count_append, ih]
    by_cases hak : a = k
    · subst hak
      simp only [Function.update_self, List.count_cons_self]
      split_ifs <;> simp_all <;> omega
    · have hne : k ≠ a := fun h => hak h.symm
      simp only [Function.update_of_ne hne, List.count_cons, beq_iff_eq, hak, ite_false]
      split_ifs <;> simp_all <;> omega

/-- `newLines` starts with no line seen. -/
def newLines (base : K → ℕ) (head : List K) : List K := emit base head (fun _ => 0)

/-- The ratchet reports a key exactly once when the head prints it more often than the base, and
never otherwise. Moving a finding (other line number) changes nothing, because keys carry no
position. -/
theorem newLines_count (base : K → ℕ) (head : List K) (k : K) :
    (newLines base head).count k = if base k < head.count k then 1 else 0 := by
  unfold newLines
  rw [count_emit]
  simp

/-- The ratchet passes exactly when no key gained an occurrence. -/
theorem newLines_nil_iff (base : K → ℕ) (head : List K) :
    newLines base head = [] ↔ ∀ k, head.count k ≤ base k := by
  constructor
  · intro h k
    have hc := newLines_count base head k
    rw [h] at hc
    simpa using hc
  · intro h
    apply List.eq_nil_iff_forall_not_mem.mpr
    intro k hk
    have hc := newLines_count base head k
    have hpos : 0 < (newLines base head).count k := List.count_pos_iff.mpr hk
    split_ifs at hc with hlt
    · exact absurd (h k) (by omega)
    · omega

end Collab.Ratchet
