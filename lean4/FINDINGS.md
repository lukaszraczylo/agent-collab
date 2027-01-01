# Lean findings

The Lean models in `lean4/Collab` describe the code at the commit that changed them. Build them with `make lean`. This file records what the models found.

All results are proved about the models, not about the Go code. Each model names what it omits in its header.

## Scope claims (`Collab/Scope.lean`)

- `no_clash_disjoint`: when `scope.Clashes` reports no clash, every path that two live claims both cover is a shared path.
- Found: the theorem needs "one path, one spelling". A case-insensitive file system (the macOS default) breaks that hypothesis. `case_fold_breaks_disjointness` shows that `Pkg` and `pkg/x.go` did not clash, but both claims cover `pkg/x.go` on such a file system.
- Fix: `scope.Clashes` compares lower-cased prefixes. `no_clash_disjoint_by` proves the folded test sound for any per-component fold. `overlap_implies_folded` shows that the fold only adds clashes.

## Open findings (the Go code does not meet these)

None. The known limits are at the end of this file.

## Fixed findings

- The queue hold for protected paths (`internal/queue/protected.go`, `holdProtected`) matches in any letter case, as the hook does (`Policy.queue_hold_catches_case_variant`).
- Queue holder test: `leftover.heldByOther` compared bytes, the hook did not. Both use `scope.AllowedFold` now (`Policy.queue_refuses_case_variant`).
- A case variant of a shared path that another task claims is still refused (`Policy.fold_refuses_without_drift`), because the shared test is exact. The reason said that the shared paths changed. `leftover.OverlapCause` now names the spelling, and `refusal_without_drift_is_spelling` proves that without drift such a refusal always matches a shared entry after the fold. `allowed_eq_old_without_drift` keeps its hypothesis `spelled`.
- The comment rule hid ``echo `true # note`; git worktree add ../x`` and `echo ${v:- #}; git worktree add ../x` (`Shell.backquote_comment_detected`, `Shell.parameter_hash_detected`).
- `WorktreeAddDirs` looked for `worktree` in the raw text, so a continuation or quotes inside that word passed. The raw-text test is gone (`Shell.split_word_detected`). The model omits quotes.
- The lexer kept no operator, so `false && D=/nonrepo` and `(D=/nonrepo)` counted as assignments that ran. `shellCommands` now marks each command as certain or not, and `shellVars` expands only a certain assignment. Theorem `Shell.operators_are_lost` is replaced by `Shell.operators_are_kept` and one `*_untrusted` theorem for each case. A command after a compound keyword is never certain, also after the construct ends.
- A `cd` that did not run in the current shell moved the judged directory. A `cd` in a subshell or substitution now ends with it. A `cd` that may not run adds its target and keeps the old directory for the commands outside its `&&` chain, and the hook refuses when one of them uses collab. The model omits `cd`.
- `shellVars` kept the first value after `while read D` and `D+=/b`.
- `echo ${v:-<<x}` started a heredoc and hid the lines after it (`Shell.parameter_heredoc_operator_detected`).

## Revert guard (`Collab/Guard.lean`)

- `window_up_closed` and `blame_hit_complete`: a line introduced by a window commit is blamed to a window commit, so the guard flags every removal of such a line.
- Found: `removed_only_misses_restore`. A window commit removes `legacy()`, and the task keeps the line from its old base. The task reverts landed work, and the line-removal test reported nothing. This is the usual result when a resolver keeps its own side of a conflict.
- Fix: `guard.restoredHits` flags a line that the task adds, that the task start held and that the base tip does not hold. `restore_complete` proves that it flags every such line with a letter or a digit. `restore_sound` proves that a line which the tip still holds is never flagged. `guard_complete` combines both tests.

## Worktree hook (`Collab/Shell.lean`)

Found four commands that bash runs as `git worktree add` but the detector passed:

| Command | Cause |
|---|---|
| `git worktree \` newline `add ../x` | The lexer kept the newline of a line continuation in the word. |
| `env GIT_TRACE=1 git worktree add ../x` | `env` was not known as a wrapper. |
| `nohup git worktree add ../x` | `nohup` was not known as a wrapper. |
| ``echo `git worktree add ../x` `` | The backquote stuck to the first word. |

Fix: the lexer drops a backslash-newline and splits at a backquote. After `env`, `nice`, `nohup`, `sudo`, `timeout`, `gtimeout` or `xargs`, the command starts at the first `git` word. The theorems `*_detected` prove that the model now detects each command, and `detach_allowed` and `wrapped_other_program_allowed` prove two allowed cases.

Later rules (comments, `if`/`elif`/`while`/`until`, a full path to `git` or a wrapper) are in the model, with one theorem each.

- `operands_add_branch`, `option_value_is_no_detach`: the model reads the flags of `worktree add` as `addsBranchTree` does. The value of `--reason` or `-b` is not a detach flag. No bug found.

Found: bash runs these as `git worktree add`, and the detector passed them.

| Command | Cause |
|---|---|
| `2>/dev/null git worktree add ../x`, `>log git …` | The redirection stayed a word before `git`. |
| `<in git worktree add ../x` | The target of `<` stayed a word. |
| `&>log git …`, `git 2>&1 worktree add` | The `&` of the operator split the command. |
| `git worktree add <--detach ../x` | The target read as a flag. |
| `setsid`, `stdbuf`, `ionice`, `caffeinate`, `builtin command`, `command -p`, `time -p`, `coproc`, `find -exec` before `git` | The prefix was unknown. |

Fix: the lexer drops each redirection operator, its descriptor and its target (`unstripped_redirection_is_missed`, `leading_redirection_detected`, `both_outputs_detected`, `duplication_detected`, `inner_redirection_detected`, `target_is_no_word`). `commandWords` knows the prefixes (`new_wrappers_detected`, `builtin_and_option_leads_detected`, `coproc_detected`, `find_exec_detected`). `shellVars` still trusts no assignment with a redirection. Open: see the known limits and `second_exec_is_missed`. No later step strips redirections: `operands` and `collabCalls` read the words as the lexer gives them.

## Ratchet (`Collab/Ratchet.lean`)

- `newLines_count`: the ratchet reports a line exactly once when the head output holds it more often than the base output, and never otherwise. `newLines_nil_iff` gives the pass condition.
- Found: the theorem assumes keys without positions. `dropPositions` removed positions only after a file name with an extension, so a finding in `Makefile:12` that moved to line 14 counted as new.
- Fix: positions are dropped after any file name.

## Landing under crashes (`Collab/Landing.lean`)

- `crash_safe`: at every crash point, a landed task is on the base, and the base moved at most once.
- Found: `old_plan_leaves_leftovers`. A crash after `markLanded` and before the `landed` entry left the worktree, the branch and an open intent for good, because the next run looked only at queued tasks. `old_cleanup_keeps_moved_branch`: a crash between the move of the branch and its deletion made every later cleanup keep the branch.
- Fix: `collab land` first finishes each landed task whose intent has no `landed` entry (`finishLanded`). `cleanup` continues when the branch already points at the head or is gone. `recover_complete` proves that one complete run after a crash at any step ends with the task landed, the base moved once, the journal closed, and no worktree or branch. `recover_closed` proves that a crash during recovery leads to a state that `recover_complete` covers, so any sequence of crashes ends the same way.

## Write and landing policy (`Collab/Policy.lean`)

- Found: `shared_drift_breaks_exclusion`. `collab start` checks overlaps against the `shared` list at the start. When a later landing removes a path from `shared`, two live tasks can both hold it, and the hooks and the queue let both change it.
- Fix: the task hooks and the queue scope check refuse a path that another live task holds, unless the current config makes it shared or generated. `exclusive` proves the exclusion for any config history. `allowed_eq_old_without_drift` proves that nothing changes while the start-time `shared` list is in force.

## Scope amend (`Collab/Policy.lean`)

Model of `collab scope add` and `collab scope rm` (`task.Amend`). No bug found. The theorems record what the amend rules keep.

- `amend_add_disjoint`: an add keeps the live claims pairwise clash free, when each new prefix is already covered or clash free against every other live claim. `noClashBy_of_covered` is the lemma that lets `Amend` skip the clash test for a covered prefix.
- `amend_add_shared_only`: after an add, a path that two live tasks both cover is a shared path.
- `amend_rm_disjoint`: a removal keeps the claims clash free.
- `amend_rm_covers_no_changed`, `amend_rm_keeps_changed`: `RemovalSafe` models the refusal to remove a prefix that covers a changed path. After a safe removal, every changed path that was in scope stays in scope.
- `amend_rm_nonempty`: when a prefix stays, the scope is not empty.

## Queue control (`Collab/Landing.lean`, namespace `Queue`)

Model of `unsubmit`, `collab land <id>...` and `gate_timeout` over many tasks. It omits the crash points, the rebase detail and tasks submitted during a run. No bug found.

- `step_inv`, `run_inv`: every action keeps the invariant that a task is on the base once when it is landed, and not at all otherwise.
- `lands_at_most_once`: whatever the submits, unsubmits, rejections and timeouts, a task lands at most once.
- `unsubmit_keeps_landing`, `unsubmit_refused_while_landing`, `unsubmits_keep_landing`: an unsubmit never removes the task in landing, and changes nothing while a run holds the land lock.
- `land_ids_order`: `collab land a b` adds exactly the named tasks to the base in that order, frees the lock and leaves every other task as it was.
- `timeout_not_landed`, `timeout_keeps_base`, `timeout_is_reject`: a gate or regenerate timeout settles the task as rejected, never moves the base and frees the lock, so the run continues.

## Green records (`Collab/Green.lean`)

Model of the record store, `collab verify`, `collab verify --ahead` and the reuse decision of `land`. No bug found.

- `reuse_sound`, `record_sound`: a landing that skipped the gates, and every record in the store, has a key that a gate run passed. The landed tree passed the same gates on the same base tip.
- `reuse_needs_exact_key`, `reuse_other_key`: a landing skips the gates only in mode `on`, and only on a record with exactly its own tree, base tip and gate hash.
- `off_no_io`, `off_never_reuses`: mode `off` reads and writes nothing, and never journals `gates=reused`.
- `shadow_runs_gates`: mode `shadow` always runs the gates.
- `ahead_matches_only_at_head`, `ahead_unmatched_when_landing_fails`, `ahead_matches_after_fast_forward`: a verify-ahead record matches a landing only when the base tip equals the head of the landing in progress. If that landing fails, the base tip stays put and no landing computes the key.
- `ahead_reuse_sound`: a reuse after verify-ahead is sound.

The model omits the checks, regeneration, the file system, crashes and the age prune. A prune only removes records, so it can cost a gate run and nothing else. The theorems say nothing about a gate that reads state outside the tree. Such a gate can fail on a tree that passed before, which is why `reuse_green: shadow` comes first.

## Adopt (`task.Adopt`)

No new model and no new claim. `collab adopt` ends in the same task record that `collab start` makes. Scope clash, the scope check and the queue rules in `Collab/Scope.lean`, `Collab/Policy.lean` and `Collab/Landing.lean` apply to an adopted task without change. The only difference is the base commit, which is the merge base of the branch and the base branch.

## Checked and found sound

- Submit and abandon cannot change a task while `collab land` lands it: `submit` refuses a queued task, and `abandon` refuses a queued task while the land lock is held. So `markLanded` never overrides another submission in practice.
- The queue fast-forward (`queue.fastForward`): `merge --ff-only` can only move the base to the tested head, and the gates fail a run that leaves tracked files changed. No model was needed beyond reading the code.
- `prepare` gained `checkMerges` (a rejection) and `holdBlocked` (the task stays queued), both before the gates. `Queue.hold` models a hold, and `hold_keeps_queued` and `step_inv` cover it. The green model omits the checks, so it did not change. The merge tests (`checkMerges`, `requireReplayable`) have no model and no claim.
- The guard reads the config from the base tip, so a task cannot add its own paths to `generated` to skip the guard.
- Tree locks (`internal/treelock`) are outside every model. They change only which throwaway trees `collab doctor` reports.

## Known limits that remain

- The clash test folds case with `strings.ToLower`. It does not apply Unicode normalisation (APFS treats NFC and NFD names as one).
- A restored line that the tip still holds elsewhere in the file, or a line without a letter or digit, is not flagged.
- The worktree hook does not see a command inside `bash -c`, `env -S`, `eval`, a script file or a shell variable.
- The worktree hook misses a word that an expansion builds, an unquoted substitution between words, `command --`, `exec -a`, a second `find -exec` that runs git, and every wrapper that it does not name.
- The worktree hook is not a shell. These can give it a wrong directory or value:
  - A `cd` whose redirection fails does not run, but the hook moves.
  - The order of the `pushd` stack: after `popd` the hook keeps every directory that a `pushd` left.
  - A change of a variable by `eval`, `source`, `printf -v`, `mapfile`, `getopts`, `select`, `declare -n` or arithmetic.
  - More than 16 possible directories: the hook keeps 16, first those where the guard is on.
