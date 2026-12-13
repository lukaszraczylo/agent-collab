import Mathlib

/-!
# Green records and verify-ahead

Model of `internal/green/green.go` (`Store.Has`, `Store.Write`, `Key`) and of the landing decision in
`internal/queue/queue.go` (`prepare`) and `internal/queue/verify.go` (`gatesOrReuse`, `writeGreen`, `greenKey`,
`Verify`, `VerifyAhead`). A record is a file named by a key `(tree, baseTip, gates)`, written only after
the gates passed on that key. `Verify` runs them in a clean detached checkout of HEAD, so ignored files of
the task worktree cannot make a gate pass that the committed tree would fail. `collab land` reuses a record only on exact key equality.

Omitted: the checks, regeneration, the file system (a record is a set member), crashes, and the age
prune (`Store.Prune` only removes members, so a pruned record can only cost a gate run; `gatesOrReuse` prunes
only when the mode is not `off`, which `off_no_io` covers by leaving the store unchanged), and the
failure to write a record in `collab land` (a record that is not written only costs a later gate run).
Lean theorem names are cited from the Go comments.
-/

namespace Collab.Green

/-- `green.Key`: the tree the gates ran on, the base tip it was built on, and the hash of the gate list. -/
structure Key where
  tree : ℕ
  baseTip : ℕ
  gates : ℕ
  deriving DecidableEq, Repr

/-- `config.ReuseMode`. -/
inductive Mode | off | shadow | on
  deriving DecidableEq, Repr

/-- `passed` is a ghost log of every gate run that exited 0. `store` is the record directory.
`reads` counts `Store.Has` calls and `writes` counts `Store.Write` calls. `landed` holds the key of each
landing, with `true` when the gates were reused (journal field `gates=reused`). -/
structure World where
  passed : List Key
  store : List Key
  reads : ℕ
  writes : ℕ
  landed : List (Key × Bool)

def empty : World := ⟨[], [], 0, 0, []⟩

/-- `collab verify` and `collab verify --ahead`: the gates passed on `k`, then `writeGreen` writes the
record. The write happens in every mode. -/
def verify (w : World) (k : Key) : World :=
  { w with passed := k :: w.passed, store := k :: w.store, writes := w.writes + 1 }

/-- `gatesOrReuse`: only mode `on` skips the gates, and only on a record with the exact key. -/
def reuses (m : Mode) (w : World) (k : Key) : Bool := m == .on && decide (k ∈ w.store)

/-- One landing of key `k` in mode `m`. `pass` says whether the gates exit 0 when they run.
Mode `off` neither reads nor writes. Modes `shadow` and `on` read once (`Store.Has`); after a passing
gate run they write a record. A reused landing runs no gates. -/
def land (m : Mode) (w : World) (k : Key) (pass : Bool) : World :=
  if reuses m w k then
    { w with reads := w.reads + 1, landed := (k, true) :: w.landed }
  else
    let r := if m == .off then w.reads else w.reads + 1
    if pass then
      let w' := { w with passed := k :: w.passed, reads := r, landed := (k, false) :: w.landed }
      if m == .off then w' else { w' with store := k :: w.store, writes := w.writes + 1 }
    else { w with reads := r }

inductive Reach : World → Prop
  | init : Reach empty
  | verify {w : World} (k : Key) : Reach w → Reach (verify w k)
  | land {w : World} (m : Mode) (k : Key) (p : Bool) : Reach w → Reach (land m w k p)

/-- Every record was written after a passing gate run on its key, and every reused landing has such
a record. -/
def Inv (w : World) : Prop :=
  (∀ k ∈ w.store, k ∈ w.passed) ∧ (∀ a b, (a, b) ∈ w.landed → a ∈ w.passed)

theorem inv_empty : Inv empty := by simp [Inv, empty]

theorem inv_verify {w : World} (k : Key) (h : Inv w) : Inv (verify w k) := by
  obtain ⟨hs, hl⟩ := h
  refine ⟨?_, ?_⟩
  · intro x hx
    simp only [verify, List.mem_cons] at hx ⊢
    rcases hx with rfl | hx
    · exact Or.inl rfl
    · exact Or.inr (hs x hx)
  · intro a b hab
    simp only [verify, List.mem_cons]
    exact Or.inr (hl a b hab)

/-- A landing keeps `Inv`: it extends the passed log before it writes a record or a landed entry. -/
theorem inv_land {w : World} (m : Mode) (k : Key) (p : Bool) (h : Inv w) : Inv (land m w k p) := by
  obtain ⟨hs, hl⟩ := h
  have hk : reuses m w k = true → k ∈ w.store := by
    intro h1
    simp only [reuses, Bool.and_eq_true, decide_eq_true_eq] at h1
    exact h1.2
  have push : ∀ x, x ∈ w.passed → x ∈ k :: w.passed := fun x hx => List.mem_cons_of_mem k hx
  unfold land
  by_cases h1 : reuses m w k = true
  · simp only [h1, ite_true]
    refine ⟨hs, ?_⟩
    intro a b hab
    simp only [List.mem_cons, Prod.mk.injEq] at hab
    rcases hab with ⟨rfl, _⟩ | hab
    · exact hs _ (hk h1)
    · exact hl a b hab
  · simp only [h1, Bool.false_eq_true, ite_false]
    cases p
    · exact ⟨hs, hl⟩
    · by_cases hm : (m == .off) = true
      · simp only [hm, ite_true]
        refine ⟨fun x hx => push x (hs x hx), ?_⟩
        intro a b hab
        simp only [List.mem_cons, Prod.mk.injEq] at hab
        rcases hab with ⟨rfl, _⟩ | hab
        · exact List.mem_cons_self
        · exact push a (hl a b hab)
      · simp only [hm, Bool.false_eq_true, ite_false, ite_true]
        refine ⟨?_, ?_⟩
        · intro x hx
          simp only [List.mem_cons] at hx
          rcases hx with rfl | hx
          · exact List.mem_cons_self
          · exact push x (hs x hx)
        · intro a b hab
          simp only [List.mem_cons, Prod.mk.injEq] at hab
          rcases hab with ⟨rfl, _⟩ | hab
          · exact List.mem_cons_self
          · exact push a (hl a b hab)

theorem reach_inv {w : World} (h : Reach w) : Inv w := by
  induction h with
  | init => exact inv_empty
  | verify k _ ih => exact inv_verify k ih
  | land m k p _ ih => exact inv_land m k p ih

/-- (a) Reuse is sound: a landing that skipped the gates (`gates=reused`) has a key that a gate run
passed, so the landed tree passed the same gates on the same base tip. -/
theorem reuse_sound {w : World} (h : Reach w) {k : Key} (hk : (k, true) ∈ w.landed) :
    k ∈ w.passed := (reach_inv h).2 k true hk

/-- A record in the store has the same guarantee. -/
theorem record_sound {w : World} (h : Reach w) {k : Key} (hk : k ∈ w.store) : k ∈ w.passed :=
  (reach_inv h).1 k hk

/-- A landing that skips the gates must have read a record with exactly its own key. -/
theorem reuse_needs_exact_key (m : Mode) (w : World) (k : Key)
    (h : reuses m w k = true) : m = .on ∧ k ∈ w.store := by
  cases m <;> simp_all [reuses]

/-- Records with a different tree, base tip or gate list never match: reuse needs the exact key. -/
theorem reuse_other_key (w : World) (k' : Key) (hne : ∀ x ∈ w.store, x ≠ k') :
    reuses .on w k' = false := by
  by_contra h
  have := (reuse_needs_exact_key .on w k' (by simpa using h)).2
  exact hne k' this rfl

/-- (c) Mode `off` never reads and never writes: the record store and both counters are unchanged. -/
theorem off_no_io (w : World) (k : Key) (p : Bool) :
    (land .off w k p).store = w.store ∧ (land .off w k p).reads = w.reads ∧
      (land .off w k p).writes = w.writes := by
  cases p <;> simp [land, reuses]

/-- Mode `off` never journals `gates=reused`. -/
theorem off_never_reuses (w : World) (k : Key) (p : Bool) :
    ∀ e ∈ (land .off w k p).landed, e ∈ w.landed ∨ e.2 = false := by
  intro e he
  cases p <;> simp [land, reuses] at he
  · exact Or.inl he
  · rcases he with rfl | he
    · exact Or.inr rfl
    · exact Or.inl he

/-- `shadow` always runs the gates: a landed entry in mode `shadow` is never `reused`. -/
theorem shadow_runs_gates (w : World) (k : Key) (p : Bool) :
    ∀ e ∈ (land .shadow w k p).landed, e ∈ w.landed ∨ e.2 = false := by
  intro e he
  cases p <;> simp [land, reuses] at he
  · exact Or.inl he
  · rcases he with rfl | he
    · exact Or.inr rfl
    · exact Or.inl he

/-! ## Verify-ahead

`landing.json` holds `head`, the rebased head of the task that lands (`marker.setHead` in
`internal/queue/current.go`). `VerifyAhead` rebases the queued task onto that head and writes a record
keyed `(tree, head, gates)`. A later landing computes its key from the base tip it started on
(`prepare`), so the record matches only when the base tip equals that head. -/

/-- The key a landing computes: the tree of the final head, the base tip it started on, the gate hash. -/
def landKey (tree baseTip gates : ℕ) : Key := ⟨tree, baseTip, gates⟩

/-- The key `VerifyAhead` writes. -/
def aheadKey (tree head gates : ℕ) : Key := ⟨tree, head, gates⟩

/-- (b) A verify-ahead record matches a landing only if the landing's base tip is the marker head. -/
theorem ahead_matches_only_at_head {t t' g g' h b : ℕ}
    (hm : landKey t' b g' = aheadKey t h g) : b = h := by
  simp [landKey, aheadKey] at hm
  exact hm.2.1

/-- The base branch tip after the landing ahead: `fastForward` moves it to `head`, a failed landing
(rejected, conflict, crash) leaves it at `before`. -/
def baseAfter (before head : ℕ) (ff : Bool) : ℕ := if ff then head else before

/-- (b) If the landing ahead fails, the base tip stays at `before`. The head is a commit made by that
landing's rebase, so it differs from `before` (the task has commits of its own, `requireCommits`).
Then no later landing key matches the record. -/
theorem ahead_unmatched_when_landing_fails {t t' g g' before head : ℕ}
    (hne : head ≠ before) :
    landKey t' (baseAfter before head false) g' ≠ aheadKey t head g := by
  intro hm
  have := ahead_matches_only_at_head hm
  simp [baseAfter] at this
  exact hne this.symm

/-- (b) The landing ahead fast-forwarded: a landing then starts at exactly `head`, and the record can
match. -/
theorem ahead_matches_after_fast_forward {t g before head : ℕ} :
    landKey t (baseAfter before head true) g = aheadKey t head g := by
  simp [landKey, aheadKey, baseAfter]

/-- Reuse after verify-ahead is sound: when a landing at the marker head reuses a record, the gates
passed on that tree and gate list at that head. -/
theorem ahead_reuse_sound {w : World} (hw : Reach w) {t g h : ℕ}
    (hreuse : reuses .on w (landKey t h g) = true) :
    landKey t h g = aheadKey t h g ∧ aheadKey t h g ∈ w.passed := by
  have hs := (reuse_needs_exact_key .on w _ hreuse).2
  exact ⟨rfl, record_sound hw hs⟩


/-! ## Automatic verify-ahead

`startAhead` (`internal/queue/ahead.go`) starts one background `VerifyAhead` for the next queued task
while the landing task runs its gates, keyed on the head that the landing predicts. The run writes a record
only when it ends green. A cancelled or red run writes nothing. The land process cancels the run when the
landing ahead does not land. -/

/-- How an ahead run ends (`ahead-finished` result). -/
inductive Result | green | red | cancelled
  deriving DecidableEq, Repr

/-- `finish` in `ahead.go`: only a green run reaches `writeGreen`; the other results leave the world as it was. -/
def aheadRun (w : World) (k : Key) : Result → World
  | .green => verify w k
  | .red => w
  | .cancelled => w

/-- A cancelled or red ahead run never changes the record store. -/
theorem aheadRun_no_record (w : World) (k : Key) (r : Result) (h : r ≠ .green) :
    (aheadRun w k r).store = w.store := by
  cases r <;> simp_all [aheadRun]

/-- Every ahead record rests on a passing gate run, as `record_sound` requires. -/
theorem aheadRun_inv {w : World} (k : Key) (r : Result) (h : Inv w) : Inv (aheadRun w k r) := by
  cases r
  · exact inv_verify k h
  · exact h
  · exact h

/-- How the landing ahead ends: it lands (`fastForward` ran), or it fails (rejected, conflict, bounce,
interrupt) and the land process cancels the run. -/
inductive Fate | landed | failed
  deriving DecidableEq, Repr

/-- The base tip that the next landing starts on. -/
def baseAfterFate (before head : ℕ) : Fate → ℕ
  | .landed => head
  | .failed => before

/-- (b) The record of an ahead run is reusable only when the landing ahead landed at exactly the
predicted tip. Every record of the run has the predicted head as base tip (`hstore`), and the head
differs from the tip before the landing (`hne`). A landing that matches a record in mode `on` then
implies `fate = landed`, so a landing ahead that failed never yields a reusable record. -/
theorem ahead_reusable_only_if_landed {w : World} {t g before head : ℕ} {fate : Fate}
    (hne : head ≠ before) (hstore : ∀ x ∈ w.store, x.baseTip = head)
    (hreuse : reuses .on w (landKey t (baseAfterFate before head fate) g) = true) :
    fate = .landed := by
  have hs := (reuse_needs_exact_key .on w _ hreuse).2
  have hb := hstore _ hs
  cases fate
  · rfl
  · simp [landKey, baseAfterFate] at hb
    exact absurd hb.symm hne

/-- The other direction: after the landing ahead landed, the ahead key is the key of the next landing. -/
theorem ahead_reusable_when_landed {t g before head : ℕ} :
    landKey t (baseAfterFate before head .landed) g = aheadKey t head g :=
  ahead_matches_after_fast_forward (before := before)

end Collab.Green
