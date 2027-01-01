import Mathlib

/-!
# Landing protocol under crashes

Model of one landing in `internal/queue/queue.go` (`land`, `finishLanding`, `markLanded`) and
`internal/queue/finish.go` (`fastForward`, `cleanup`, `recoverLanding`, `openIntent`), for one
queued task whose checks pass. A crash can stop the process after any step. The next `collab land`
run then starts from the stored state.

Omitted: the checks and gates (they pass), other tasks, a base that other writers move, and the
journal entries of other tasks. The land lock (`registry.LandLock`) makes runs serial. No other
worktree uses, rebases or bisects the task branch: `BranchInUse` otherwise keeps it, with a note, and
`done` is not reached.

`Queue` (end of file) models the run over many tasks: `unsubmit`, an explicit id order (`collab land <id>...`)
and the gate timeout. `collab queue move` rewrites `QueuedAt` only and refuses the landing task like `unsubmit`;
the model carries no queue order, so it needs no action of its own. It omits the crash points above, the rebase and conflict detail, and
tasks submitted during a run (they only add `begin`/`ff` steps for new ids).
-/

namespace Collab.Landing

inductive TaskState | queued | landed
  deriving DecidableEq, Repr

/-- Where the task branch `agent/<id>` points. -/
inductive Ref | submitted | head | gone
  deriving DecidableEq, Repr

structure World where
  state : TaskState
  onBase : Bool    -- the base reached the landed head
  ffs : ℕ          -- fast-forwards made
  intent : Bool    -- the journal holds a landing intent of this submission
  closed : Bool    -- a landed entry follows the intent
  worktree : Bool  -- the task worktree exists
  ref : Ref
  deriving DecidableEq, Repr

def init : World := ⟨.queued, false, 0, false, false, true, .submitted⟩

def done : World := ⟨.landed, true, 1, true, true, false, .gone⟩

inductive Step | intent | ff | mark | rmWorktree | moveRef | delBranch | journal
  deriving DecidableEq, Repr

/-- One step. `cleanup` resolves the branch first; it skips the branch steps once the branch is gone,
and moves it only from the submitted commit. `delBranch` is `DeleteBranch`, which deletes the ref only
at the head. -/
def step (w : World) : Step → World
  | .intent => { w with intent := true, closed := false }
  | .ff => if w.onBase then w else { w with onBase := true, ffs := w.ffs + 1 }
  | .mark => { w with state := .landed }
  | .rmWorktree => { w with worktree := false }
  | .moveRef => if w.ref = .submitted then { w with ref := .head } else w
  | .delBranch => if w.ref = .gone then w else { w with ref := .gone }
  | .journal => { w with closed := true }

def run (w : World) (l : List Step) : World := l.foldl step w

/-- `land` then `finishLanding`. -/
def landing : List Step := [.intent, .ff, .mark, .rmWorktree, .moveRef, .delBranch, .journal]

/-- `cleanup` and the landed journal entry, the tail of `finishLanding`. -/
def finish : List Step := [.rmWorktree, .moveRef, .delBranch, .journal]

/-- What the next run does (`landOne` with `recoverLanding`, and `finishLanded` for a landed task
whose intent no landed entry closes). -/
def plan (w : World) : List Step :=
  match w.state with
  | .queued => if w.intent && !w.closed && w.onBase then .mark :: finish else landing
  | .landed => if w.intent && !w.closed then finish else []

/-- The state after a crash that followed the first `n` steps of a landing. -/
def crashed (n : ℕ) : World := run init (landing.take n)

/-- Safety at every crash point: a landed task is on the base, and the base moved at most once. -/
theorem crash_safe : ∀ n : Fin 8,
    ((crashed n).state = .landed → (crashed n).onBase) ∧ (crashed n).ffs ≤ 1 := by
  decide

/-- One uninterrupted run after any crash finishes the landing: the task is landed, the base
moved exactly once, the journal is closed, and the worktree and branch are gone. -/
theorem recover_complete : ∀ n : Fin 8, run (crashed n) (plan (crashed n)) = done := by
  decide

/-- Crashes during recovery: every state a recovery run passes through is again a crash state
of the first landing, so `recover_complete` applies to it. By induction any sequence of crashes
followed by one complete run ends in `done`. -/
theorem recover_closed : ∀ n m : Fin 8,
    ∃ k : Fin 8, run (crashed n) ((plan (crashed n)).take m) = crashed k := by
  decide

/-- A plan without `finishLanded`: it never looks at a landed task again. -/
def planOld (w : World) : List Step :=
  match w.state with
  | .queued => if w.intent && !w.closed && w.onBase then .mark :: finish else landing
  | .landed => []

/-- Counterexample: a crash after `markLanded` left the worktree, the branch and an open intent
for good. -/
theorem old_plan_leaves_leftovers : run (crashed 3) (planOld (crashed 3)) ≠ done := by
  decide

/-- A cleanup that acts only while the branch points at the submitted commit; the landed entry is
still written. -/
def cleanupOld (w : World) : World :=
  if w.ref = .submitted then run w finish else { w with closed := true }

/-- Counterexample: after a crash between the move of the branch and its deletion, a second cleanup
keeps the branch for good. -/
theorem old_cleanup_keeps_moved_branch :
    (cleanupOld (run (crashed 3) [.rmWorktree, .moveRef])).ref = .head := by
  decide

/-- `cleanup` finishes from the same state. -/
theorem cleanup_after_moved_branch :
    run (run (crashed 3) [.rmWorktree, .moveRef]) finish = done := by
  decide

namespace Queue

/-- The phases of one task in a land run. `landing` is the phase that `collab/landing.json` records
(`marker.phase` in `internal/queue/current.go`); `rejected` stands for every settlement that rejects the
task (rejected, conflict, including `checkMerges` in `internal/queue/rebase.go`). A hold keeps it `queued`. -/
inductive Phase | active | queued | landing | landed | rejected
  deriving DecidableEq, Repr

/-- The queue state. `cur` is the task of the landing in progress, which holds the land lock
(`Land` in `internal/queue/queue.go`). `base` lists the landed ids in landing order. -/
structure Sys where
  phase : ℕ → Phase
  cur : Option ℕ
  base : List ℕ

/-- The actions: `submit` and `unsubmit` (`internal/task/unsubmit.go`, `internal/task/submit.go`) come from
workers, the others from `landOne` in `internal/queue/queue.go`. `timeout` is a gate or regenerate
command that ran past `gate_timeout` (`runGate` in `internal/queue/verify.go`). `reject` covers a
command that a signal kills, and a check that cannot run, such as a ratchet command past `gate_timeout`
(`runChecks`). `hold` is a landing that leaves the task queued
(`holdBlocked` in `internal/queue/finish.go`, `holdProtected` in `internal/queue/protected.go`). -/
inductive Act
  | submit (i : ℕ) | unsubmit (i : ℕ) | begin (i : ℕ) | ff (i : ℕ) | reject (i : ℕ) | timeout (i : ℕ) | hold (i : ℕ)

/-- Set the phase of one task. -/
def setPhase (s : Sys) (i : ℕ) (p : Phase) : ℕ → Phase := Function.update s.phase i p

/-- A landing that a gate, a check or a timeout rejects: the task leaves `landing`, the base does not move. -/
def settleRejected (s : Sys) (i : ℕ) : Sys :=
  if s.phase i = .landing ∧ s.cur = some i then
    { s with phase := setPhase s i .rejected, cur := none } else s

/-- One action. A guard that fails leaves the state as it was. `unsubmit` refuses only the task that
is landing right now (`Unsubmit` reads the landing marker, `internal/task/queuemove.go`); other queued
tasks can leave the queue while a run works, because `Land` lists the queue again after each task. -/
def step (s : Sys) : Act → Sys
  | .submit i =>
      if s.phase i = .active ∨ s.phase i = .rejected then { s with phase := setPhase s i .queued } else s
  | .unsubmit i =>
      if s.phase i = .queued ∧ s.cur ≠ some i then { s with phase := setPhase s i .active } else s
  | .begin i =>
      if s.phase i = .queued ∧ s.cur = none then
        { s with phase := setPhase s i .landing, cur := some i } else s
  | .ff i =>
      if s.phase i = .landing ∧ s.cur = some i then
        { phase := setPhase s i .landed, cur := none, base := s.base ++ [i] } else s
  | .reject i => settleRejected s i
  | .timeout i => settleRejected s i
  | .hold i =>
      if s.phase i = .landing ∧ s.cur = some i then
        { s with phase := setPhase s i .queued, cur := none } else s

/-- A run of actions. -/
def run (s : Sys) (l : List Act) : Sys := l.foldl step s

/-- A task is on the base exactly once when it is landed, and not at all otherwise. -/
def Inv (s : Sys) : Prop := ∀ i, s.base.count i = if s.phase i = .landed then 1 else 0

/-- Moving one task between non-landed phases keeps the invariant. -/
theorem inv_retag {s : Sys} (h : Inv s) {i : ℕ} {p : Phase} (h1 : s.phase i ≠ .landed) (h2 : p ≠ .landed)
    (cur : Option ℕ) : Inv { s with phase := setPhase s i p, cur := cur } := by
  intro j
  by_cases hj : j = i
  · subst hj
    have := h j
    simp [setPhase, h1, h2] at this ⊢
    exact this
  · simpa [setPhase, Function.update_of_ne hj] using h j

/-- A fast-forward adds the landing task to the base once. -/
theorem inv_ff {s : Sys} (h : Inv s) {i : ℕ} (h1 : s.phase i ≠ .landed) :
    Inv { phase := setPhase s i .landed, cur := none, base := s.base ++ [i] } := by
  intro j
  by_cases hj : j = i
  · subst hj
    have := h j
    simp [setPhase, h1, List.count_append] at this ⊢
    exact this
  · have := h j
    simp [setPhase, Function.update_of_ne hj, List.count_append, Ne.symm hj] at this ⊢
    exact this

/-- Every action keeps the invariant. -/
theorem step_inv {s : Sys} (h : Inv s) (a : Act) : Inv (step s a) := by
  cases a with
  | submit i =>
    simp only [step]; split_ifs with hc
    · exact inv_retag h (by rcases hc with hc | hc <;> simp [hc]) (by simp) s.cur
    · exact h
  | unsubmit i =>
    simp only [step]; split_ifs with hc
    · exact inv_retag h (by simp [hc.1]) (by simp) s.cur
    · exact h
  | begin i =>
    simp only [step]; split_ifs with hc
    · exact inv_retag h (by simp [hc.1]) (by simp) _
    · exact h
  | ff i =>
    simp only [step]; split_ifs with hc
    · exact inv_ff h (by simp [hc.1])
    · exact h
  | reject i =>
    simp only [step, settleRejected]; split_ifs with hc
    · exact inv_retag h (by simp [hc.1]) (by simp) _
    · exact h
  | timeout i =>
    simp only [step, settleRejected]; split_ifs with hc
    · exact inv_retag h (by simp [hc.1]) (by simp) _
    · exact h
  | hold i =>
    simp only [step]; split_ifs with hc
    · exact inv_retag h (by simp [hc.1]) (by simp) _
    · exact h

/-- Any run of actions keeps the invariant. -/
theorem run_inv {s : Sys} (h : Inv s) (l : List Act) : Inv (run s l) := by
  induction l generalizing s with
  | nil => exact h
  | cons a l ih => exact ih (step_inv h a)

/-- Each task lands at most once, from any state that satisfies the invariant, whatever the
submits, unsubmits, rejections and timeouts in between. -/
theorem lands_at_most_once {s : Sys} (h : Inv s) (l : List Act) (i : ℕ) :
    (run s l).base.count i ≤ 1 := by
  have := run_inv h l i
  split_ifs at this <;> omega

/-- Unsubmit never removes the task whose landing is in progress. -/
theorem unsubmit_keeps_landing (s : Sys) (i j : ℕ) (hj : s.phase j = .landing) (hcur : s.cur = some j) :
    (step s (.unsubmit i)).phase j = .landing ∧ (step s (.unsubmit i)).cur = s.cur := by
  simp only [step]
  split_ifs with hc
  · refine ⟨?_, rfl⟩
    have hne : j ≠ i := by
      rintro rfl
      exact hc.2 hcur
    simp [setPhase, Function.update_of_ne hne, hj]
  · exact ⟨hj, rfl⟩

/-- Unsubmit changes nothing for the task that is landing right now. -/
theorem unsubmit_refused_for_landing_task (s : Sys) (i : ℕ) (h : s.cur = some i) :
    step s (.unsubmit i) = s := by
  simp [step, h]

/-- While a run works on `j`, another queued task can leave the queue. -/
theorem unsubmit_other_during_landing (s : Sys) (i j : ℕ) (hcur : s.cur = some j) (hij : i ≠ j)
    (hq : s.phase i = .queued) : (step s (.unsubmit i)).phase i = .active := by
  have : s.cur ≠ some i := by
    rw [hcur]
    intro h
    exact hij (Option.some.inj h).symm
  simp [step, hq, this, setPhase]

/-- A series of unsubmits keeps the landing task. -/
theorem unsubmits_keep_landing (s : Sys) (j : ℕ) (hj : s.phase j = .landing) (hcur : s.cur = some j)
    (l : List ℕ) : (run s (l.map .unsubmit)).phase j = .landing := by
  induction l generalizing s with
  | nil => exact hj
  | cons i l ih =>
    obtain ⟨h1, h2⟩ := unsubmit_keeps_landing s i j hj hcur
    exact ih _ h1 (h2.trans hcur)

/-- A gate timeout settles the task as rejected, never landed, and leaves the base where it was.
The run goes on: nothing holds the lock afterwards. -/
theorem timeout_not_landed (s : Sys) (i : ℕ) (h : s.phase i = .landing ∧ s.cur = some i) :
    (step s (.timeout i)).base = s.base ∧ (step s (.timeout i)).phase i = .rejected ∧
      (step s (.timeout i)).cur = none := by
  simp [step, settleRejected, h, setPhase]

/-- A timeout is a rejection, so every theorem about rejections covers it. -/
theorem timeout_is_reject (s : Sys) (i : ℕ) : step s (.timeout i) = step s (.reject i) := rfl

/-- A timeout never moves the base, whatever the state. -/
theorem timeout_keeps_base (s : Sys) (i : ℕ) : (step s (.timeout i)).base = s.base := by
  simp only [step, settleRejected]
  split_ifs <;> rfl

/-- A hold keeps the task queued, never moves the base and frees the lock, so the run goes on. -/
theorem hold_keeps_queued (s : Sys) (i : ℕ) (h : s.phase i = .landing ∧ s.cur = some i) :
    (step s (.hold i)).base = s.base ∧ (step s (.hold i)).phase i = .queued ∧
      (step s (.hold i)).cur = none := by
  simp [step, h, setPhase]

/-- Landing one task: `begin` then `ff`. -/
def landOne (s : Sys) (i : ℕ) : Sys := step (step s (.begin i)) (.ff i)

/-- Landing named ids in the given order. -/
def landIds (s : Sys) (ids : List ℕ) : Sys := ids.foldl landOne s

theorem landOne_queued (s : Sys) (i : ℕ) (hq : s.phase i = .queued) (hc : s.cur = none) :
    landOne s i = { phase := Function.update s.phase i .landed, cur := none, base := s.base ++ [i] } := by
  simp [landOne, step, setPhase, hq, hc]

/-- `collab land a b`: the base gains exactly the named tasks in that order, the lock is free
afterwards, and every other task keeps its phase. -/
theorem land_ids_order (ids : List ℕ) (hn : ids.Nodup) :
    ∀ s : Sys, s.cur = none → (∀ i ∈ ids, s.phase i = .queued) →
      (landIds s ids).base = s.base ++ ids ∧ (landIds s ids).cur = none ∧
        ∀ j, j ∉ ids → (landIds s ids).phase j = s.phase j := by
  induction ids with
  | nil => intro s hc _; simp [landIds, hc]
  | cons i ids ih =>
    intro s hc hq
    have hi : s.phase i = .queued := hq i (by simp)
    have hn' := List.nodup_cons.mp hn
    have hs := landOne_queued s i hi hc
    have hq' : ∀ k ∈ ids, (landOne s i).phase k = .queued := by
      intro k hk
      have hki : k ≠ i := fun e => hn'.1 (e ▸ hk)
      rw [hs]
      simpa [Function.update_of_ne hki] using hq k (by simp [hk])
    obtain ⟨h1, h2, h3⟩ := ih hn'.2 (landOne s i) (by rw [hs]) hq'
    refine ⟨?_, ?_, ?_⟩
    · simp only [landIds, List.foldl_cons] at h1 ⊢
      rw [h1, hs]; simp
    · simpa [landIds] using h2
    · intro j hj
      have hji : j ≠ i := fun e => hj (by simp [e])
      have := h3 j (fun hm => hj (by simp [hm]))
      simp only [landIds, List.foldl_cons] at this ⊢
      rw [this, hs]
      simp [Function.update_of_ne hji]

end Queue

end Collab.Landing
