# collab

`collab` coordinates parallel coding agents in one git clone. Each task claims path prefixes and works in its own worktree on the branch `agent/<id>`. A serial merge queue then lands the queued tasks on the base branch, one at a time.

Git alone does not stop agents from editing the same files, reverting landed work, or merging a change that breaks the base. `collab` adds a claim at start, a conflict check while agents work, and a set of checks at landing. It only acts in a repository that has a `.collab.yaml` file.

## Install

Build the binary and copy it to a directory on your `PATH`.

```sh
make build
cp bin/collab ~/.local/bin/
collab version
```

`make build` needs Go and git 2.38 or later. It sets the version from `git describe`.

## Enable collab in a repository

Commit a `.collab.yaml` file to the base branch. A repository without the file sees no change in behaviour.

```yaml
base: main                      # branch that tasks land on; default main
gates: ["make check"]           # commands that must pass on the rebased tree
shared: ["CHANGELOG.md"]        # paths that several scopes can touch
generated:                      # paths that a command rewrites, never merged by hand
  - path: go.sum
    regenerate: "go mod tidy"
ratchet: ["deadcode ./..."]     # a new output line fails the landing
keep: ["node_modules/"]         # path prefixes whose ignored files survive worktree removal
```

`start` fixes the base branch for the task and records it. All live tasks share one base. While any task is live, `start` uses that base. Otherwise it reads `base` from the `.collab.yaml` in the checkout where you run it. The base branch must exist locally, must not be an `agent/` branch, and its own `.collab.yaml` must name it as `base`. `submit`, `sync` and the hooks read the config from the recorded base branch. They never read the copy in a task worktree, so a task cannot widen its own scope.

When `land` removes the worktree of a landed task, it moves the ignored files under the `keep` prefixes to `<git common dir>/collab/kept/<id>/`.

## Run a task

1. Start the task. The command prints the worktree path alone, so you can change into it.

   ```sh
   cd "$(collab start fix-login --scope internal/login --scope docs/login.md)"
   ```

2. Edit and commit inside the worktree with plain git. Commit only paths inside the scope.
3. Rebase onto the base branch when other tasks have landed.

   ```sh
   collab sync
   ```

   If `sync` reports conflicts, read the base commits it lists. Edit each file to keep the intent of both sides. Then run `git add <file>` and `git rebase --continue`.
4. Queue the task. The worktree must be clean.

   ```sh
   collab submit
   ```

5. Land the queue from the base checkout. Add `--wait` to wait for another `land` run.

   ```sh
   collab land
   ```

6. Check the state at any time.

   ```sh
   collab status
   collab radar
   collab doctor
   ```

To release a task without landing it, run `collab abandon <id>`. The worktree and branch stay until you remove them. `collab doctor` prints the command for each leftover and never runs it.

## Commands

| Command | Purpose |
|---|---|
| `start <id> --scope <prefix>... [--owner <name>]` | Claim a scope and create the worktree. The owner defaults to `$COLLAB_OWNER`, then `$USER`. |
| `submit [<id>] [--supersedes <sha>:<path>... --reason <text>]` | Queue the task. `--reason` is required with `--supersedes`. |
| `sync [<id>]` | Rebase onto the base branch. |
| `abandon <id>` | Release the scope of a task. A queued task cannot be abandoned while `land` runs; run the command again when it finishes. |
| `land [--wait]` | Land every queued task. |
| `status [--json] [--all]` | List live tasks with their base branch, and the queue. `--all` adds landed and abandoned tasks. |
| `radar [--quiet]` | List conflicts between live tasks, and tasks that fell behind. |
| `doctor` | List leftover worktrees, branches and directories. |
| `check-write <path>` | Editor hook. Denies a write outside the task scope. |
| `check-commit` | Git `pre-commit` hook. Denies a commit outside the task scope. |
| `hook pre-write` | Claude Code `PreToolUse` hook. Reads the hook JSON on stdin. |
| `version` | Print the version. |

The hook commands `check-write`, `check-commit`, `hook pre-write` and `radar --quiet` fail open. On an internal error they print a one-line warning and exit 0, so a tool problem never blocks an editor or a commit. All other commands fail closed.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | Success. |
| 1 | Error. The message on stderr starts with `collab: `. |
| 2 | A hook check denied the change. |
| 3 | `land` conflicted, rejected or bounced at least one task, `sync` has conflicts, or `doctor` has findings. |

## What each landing check catches

`land` rebases each task onto the base tip in a temporary worktree. It then runs these checks in order. A failed check sets the task to `rejected` and leaves the base unchanged.

| Check | Catches | Known limit |
|---|---|---|
| `scope` | A changed, added or deleted path outside the scope, the `shared` paths and the `generated` paths. A rename counts both paths. | None known. |
| `conflict-markers` | An added line that starts with `<<<<<<< ` or `>>>>>>> `. The finding names the first one in each file. | It ignores `=======` and every line that the task did not add. |
| `revert-guard` | A task that removes or changes lines that other tasks landed after it started, or that brings back a file they deleted. See below. | It does not catch a revert that keeps every landed line. |
| `ratchet` | A new output line from a `ratchet` command, compared with the base tip. See below. | It ignores the exit code of the command. |
| `gates` | A failure of the combined tree, for example a renamed symbol that another task still uses. The first failing gate rejects the task. | Only as strong as the gate commands. |

A textual conflict during the rebase sets the task to `conflict`. Run `collab sync`, resolve the files, and submit again.

### Revert guard

The guard compares the task with the base tip. The window is the set of commits that landed after the task started. The guard does nothing when the base has not moved. It skips `generated` paths.

- A line hit: the guard blames every line that the task removes or changes, at the base tip. A line from a window commit is a hit. It reports one finding for each commit and file.
- A resurrected file: the task adds a path, or renames a file onto a path, that a window commit deleted. A deletion made by a merge commit counts when it differs from the first parent.
- A binary file or a submodule link: a change or removal is a hit when a window commit touched the path. A file is binary when a changed line holds a NUL byte, whatever the attributes say.
- A pure rename has no lines to blame, so only the resurrected-file test applies to the new path. A rename with edits is blamed at the old path, and the finding names the old path.
- Diffs read git attributes from the base tip and force text. A `.gitattributes` file in the task cannot hide lines.
- `blame.ignoreRevsFile` is not honoured. A window commit that the file lists still counts.

To remove landed lines on purpose, pass a waiver to `submit`.

```sh
collab submit --supersedes 3f9a1c2:internal/login/auth.go --reason "replaced by the token flow"
```

A waiver matches a finding when all of these hold:

- The path equals the path of the finding. For a rename with edits, use the old path.
- The commit prefix has at least 7 hexadecimal characters. Case does not matter.
- The prefix starts the commit of the finding and matches exactly one window commit. An ambiguous prefix waives nothing, and the finding lists the commits that match.

`land` writes a `waived` event to the journal for each waived finding.

### Ratchet

The check runs each `ratchet` command on the base tip and on the task, in two worktrees. It reports each output line that occurs more often in the task output than in the base output.

- It compares lines as a multiset. Blank lines and surrounding spaces do not count.
- It drops the line number and the column number that follow a file name with an extension, so an edit above a finding does not make it new.
- It replaces the worktree root path with `$WORKTREE` in both outputs before the comparison. The command can print absolute paths.
- It caches the base output in `<git common dir>/collab/ratchet/cache/`, one file for each base tip and command. When it writes a new cache file, it deletes the cache files of other tips that are older than 7 days.
- A base run that an interrupt or a signal stops is not cached. The check fails instead.

### Queue behaviour

- A regenerate command, a check, or a gate that moves `HEAD` or leaves tracked files changed rejects the task. Untracked files do not count. A regenerate command can change files under its own `path`. `land` commits them as `chore: regenerate <path>`.
- A check that cannot run rejects that one task. `land` continues with the next task. A cancelled run stops `land`.
- If the task branch moves after `submit`, `land` bounces the task. The task returns to `active` with the detail `changed after submit; submit again`. If the branch moves while `land` runs, the landing stands. `land` keeps the worktree and the branch and records a note in the task detail.
- After a landing, `land` moves the ignored files that a `keep` prefix covers to `<git common dir>/collab/kept/<id>/`. It records the directory in the `kept` field of the `landed` journal event. If the move fails, `land` keeps the worktree and the branch.

## Where state lives

State lives under `<git common dir>/collab/`. Every worktree of the clone shares it, and git does not track it.

- `tasks/<id>.json` holds one record per task.
- `journal.jsonl` holds one line per event: started, submitted, abandoned, landed, conflict, rejected, bounced, waived.
- `registry.lock` and `land.lock` serialise writers and landings.
- `land/` and `ratchet/` hold temporary worktrees and the ratchet cache.
- `kept/<id>/` holds the ignored files that `keep` saved.

`land` never pushes.
