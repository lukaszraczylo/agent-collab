# Lean findings

The Lean models in `lean4/Collab` describe the code at the commit that changed them. Build them with `make lean`. This file records what the models found.

All results are proved about the models, not about the Go code. Each model names what it omits in its header.

## Scope claims (`Collab/Scope.lean`)

- `no_clash_disjoint`: when `scope.Clashes` reports no clash, every path that two live claims both cover is a shared path.
- Found: the theorem needs "one path, one spelling". A case-insensitive file system (the macOS default) breaks that hypothesis. `case_fold_breaks_disjointness` shows that `Pkg` and `pkg/x.go` did not clash, but both claims cover `pkg/x.go` on such a file system.
- Fix: `scope.Clashes` compares lower-cased prefixes. `no_clash_disjoint_by` proves the folded test sound for any per-component fold. `overlap_implies_folded` shows that the fold only adds clashes.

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

## Checked and found sound

- The queue fast-forward (`queue.fastForward`): `merge --ff-only` can only move the base to the tested head, and the gates fail a run that leaves tracked files changed. No model was needed beyond reading the code.
- The guard reads the config from the base tip, so a task cannot add its own paths to `generated` to skip the guard.

## Known limits that remain

- The clash test folds case with `strings.ToLower`. It does not apply Unicode normalisation (APFS treats NFC and NFD names as one).
- A restored line that the tip still holds elsewhere in the file, or a line without a letter or digit, is not flagged.
- The worktree hook does not see a command inside `bash -c`, `eval`, a script file or a shell variable.
