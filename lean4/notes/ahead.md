# Automatic verify-ahead review notes

Reviewed for `lean4/scripts/check_currency.sh`: Go files that the Lean models cite and that this task changed.

## internal/queue/queue.go

Two changes touch `Collab.Green` and `Collab.Landing`.

- `prepare` calls `settleAhead` and `startAhead` right before `gatesOrReuse`. Neither call changes the key, the record lookup or the landing decision. `settleAhead` can only wait, so the landing starts its gates later, or cancel a run.
- `Land` cancels the ahead run after any outcome that is not `landed`, on error, and on exit. The cancel touches no task state and no journal entry of a landing. The state machine of `Landing.lean` is unchanged.

`Options` gains `OnAhead` and `Load`, and `lander` gains `ahead` and `seen`. These are not part of the model.

## internal/queue/verify.go

`VerifyAhead` now reads the marker and then calls `verifyAheadOn(ctx, o, head)`, the old body with the head as a parameter. The key is still `(tree, head, gates)`, so `aheadKey` still describes it. `VerifyOptions.SkipRecorded` makes `verifyAt` return before any check or gate when a record of the key exists. It writes nothing, so `verify` in `Green.lean` does not apply to that path and `Inv` holds.

## internal/queue/ahead.go

New file, cited by `Green.lean`. The model is the new section "Automatic verify-ahead".

- `aheadRun` models `finish`: only a green run writes a record, because only `verifyAt` calls `writeGreen`. A red or cancelled run leaves the store unchanged (`aheadRun_no_record`) and `Inv` holds (`aheadRun_inv`).
- `ahead_reusable_only_if_landed` proves the main property. Every record of the run has the predicted head as base tip. If the landing ahead failed, the base stays at `before`, which differs from the head. A landing in mode `on` then cannot match a record, so the cancel on failure never yields a reusable record.
- `ahead_reusable_when_landed` is the other direction: after the fast-forward the next landing computes exactly the ahead key.

Not modelled: the load limit, the one-run cap, the wait bound, and the journal events. They decide whether a run starts or how long a landing waits, and never which key a record has.
