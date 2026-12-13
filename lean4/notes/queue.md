# Queue changes and the Lean models

This note records which cited Go files changed on branch `agent/queue` and how each Lean model covers the change.

## Models that changed

- `Collab/Guard.lean` adds `guardBase`, the older of the stored task base and the merge base. `window_widens` proves that the window can only grow. The Go code is `internal/queue/guardbase.go`.
- `Collab/Landing.lean` changes the `unsubmit` guard in `Queue`. `unsubmit` refuses only the task that is landing right now. `unsubmit_keeps_landing` and `unsubmits_keep_landing` now need `cur = some j`. `lands_at_most_once` still holds without change.

## Reviewed, model unchanged

- `internal/green/green.go` adds `Store.MissReason`. It reads the directory after a miss and writes nothing. `reuse_sound` and `record_sound` do not depend on it.
- `internal/queue/verify.go` adds timing, the reason class and the `would_reuse_why` field. `gatesOrReuse` still returns before any record lookup when `reuse_green` is off, so `off_no_io` holds. The reuse decision is the same.
- `internal/queue/finish.go` reads the journal with the skipped-line count. `openIntent` still closes an intent with a `landed` entry only, for the intent of the same submission. The new `foreign` result stops recovery for an intent of another submission, so `recover_complete` covers every state it covered before. Recovery from a foreign intent is a case the crash model leaves out.
- `internal/queue/queue.go` lands the head of the queue and lists the queue again after each task. The `Queue` model already lets `submit` and `unsubmit` happen between any two actions. A held task (protected paths) stays `queued` and is not a new phase: it behaves as a `landOne` that settles with no change.
- `internal/task/unsubmit.go` and `internal/task/queuemove.go` read the landing marker. `queue move` rewrites `QueuedAt` only. The model has no queue order, so the move needs no action. It never changes a phase or the base.

## Not modelled

- Log and artifact retention in `internal/queue/retention.go`. It removes files that no model reads.
- The journal timing fields.
