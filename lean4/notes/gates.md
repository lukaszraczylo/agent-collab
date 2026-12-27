# Extra gates and the Lean models

This note records which cited Go files changed for extra gates. No model changed.

## Reviewed, model unchanged

- `internal/queue/verify.go` builds the gate list from the config, the task and the changed paths. `Green.Key.gates` is the hash of the gate list that runs, and `greenKey` still hashes that list. Thus `reuse_sound`, `record_sound` and `ahead_unmatched_when_landing_fails` hold.
- `gatesOrReuse` still returns before any record lookup when `reuse_green` is off, so `off_no_io` holds. The new `git diff` reads no record. An unknown gate name rejects the task before any lookup.
- `internal/queue/ahead.go` changes only when a verify-ahead run starts. `ahead_reusable_only_if_landed` does not depend on that condition.
- `internal/task/submit.go` builds the same gate list for `require_green`. A list that differs gives another key, so `submit` refuses an older record.
- `internal/task/start.go` stores the requested gate names. It does not change which scope a task claims.
