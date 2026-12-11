import Mathlib

/-!
# Landing protocol under crashes

Model of one landing in `internal/queue/queue.go` (`land`, `finishLanding`, `markLanded`) and
`internal/queue/finish.go` (`fastForward`, `cleanup`, `recoverLanding`, `openIntent`), for one
queued task whose checks pass. A crash can stop the process after any step. The next `collab land`
run then starts from the stored state.

Omitted: the checks and gates (they pass), other tasks, a base that other writers move, and the
journal entries of other tasks. The land lock (`registry.LandLock`) makes runs serial.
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
and moves it only from the submitted commit. -/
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

/-- The plan before `finishLanded`: a landed task was never looked at again. -/
def planOld (w : World) : List Step :=
  match w.state with
  | .queued => if w.intent && !w.closed && w.onBase then .mark :: finish else landing
  | .landed => []

/-- Counterexample: a crash after `markLanded` left the worktree, the branch and an open intent
for good. -/
theorem old_plan_leaves_leftovers : run (crashed 3) (planOld (crashed 3)) ≠ done := by
  decide

/-- `cleanup` before the fix did nothing unless the branch still pointed at the submitted commit;
`finishLanding` still wrote the landed entry. -/
def cleanupOld (w : World) : World :=
  if w.ref = .submitted then run w finish else { w with closed := true }

/-- Counterexample: after a crash between `update-ref` and `branch -d`, a second cleanup keeps the
branch for good. -/
theorem old_cleanup_keeps_moved_branch :
    (cleanupOld (run (crashed 3) [.rmWorktree, .moveRef])).ref = .head := by
  decide

/-- The fixed cleanup finishes from the same state. -/
theorem cleanup_after_moved_branch :
    run (run (crashed 3) [.rmWorktree, .moveRef]) finish = done := by
  decide

end Collab.Landing
