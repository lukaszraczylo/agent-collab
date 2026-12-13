# Worker UX review notes

Reviewed for `lean4/scripts/check_currency.sh`: Go files that `Policy.lean` or `Landing.lean` cite and that this task changed.

## internal/task/start.go

`StartInput.AllowProtected` is copied to the task record and journalled as `protect-approved` after the task exists. The scope, the clash test (`checkFree`) and the base are unchanged. `Collab.Policy` and `Collab.Scope` still describe `Start`.

## internal/task/amend.go

Two changes, both modelled in `Collab/Policy.lean`.

- A new prefix that overlaps a protected path is refused while the task is not approved. This only adds a refusal before the old code runs. `amend_add_disjoint` and `amend_add_shared_only` keep their hypotheses, so they hold as before. `ProtectOk` and `protect_guard_sound` state the new guard.
- An approve-only call (no add, no remove) can reach a queued task. It stores `AllowProtected` and keeps `Scope`, `SubmittedSHA` and the state. `amend_approve_disjoint` shows that the claims stay clash free. The queue reads the scope of a queued task from its snapshot, which an approval does not touch, so the reason for refusing other amends of a queued task still holds.

## internal/task/submit.go

Only the text of the `ErrOutOfScope` error changed (it names `collab scope add <id> <prefix>`). `requirePathsAllowed` decides with the same test as before: `scope.Allowed(p, scope, shared, generated)`. No state, journal event or order of checks changed, so the `Landing.lean` model of submit and the queue snapshot still holds. I did not edit `Landing.lean`.

## internal/task/abandon.go

Not changed by this task. It is cited by `Landing.lean` and needs no review note.

## internal/task/adopt.go, retry.go, intake.go

Not cited by the Lean models. `adopt --fetch` and `intake --adopt` end in `Adopt`, which creates the same active task record as `Start`. `Collab.Policy` applies to the result without change. `retry` calls `Sync` and `Submit` in order and adds no state transition.
