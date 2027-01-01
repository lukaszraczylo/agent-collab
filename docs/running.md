# Running tasks

This page follows a task from `start` to the base branch. The [command table](reference.md#commands) lists all flags.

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
4. Optional: run the checks and gates now, so a failure shows before you queue. See [Verify a task](#verify-a-task).

   ```sh
   collab verify
   ```

5. Queue the task. `submit` needs a clean worktree with the task branch checked out. The queue order follows the order of `submit`.

   ```sh
   collab submit
   ```

6. Land the queue from the base checkout. Add `--wait` to wait for another `land` run. To land only some tasks, name them. `land` lands them in the order that you give.

   ```sh
   collab land
   collab land fix-billing fix-login
   ```

7. Check the state at any time.

   ```sh
   collab status
   collab radar
   collab doctor
   ```

When `land` returns a task as `rejected` or `conflict`, fix the cause and commit. Then run `collab retry`. It runs `sync`, `verify` and `submit`, and it stops at the first step that fails.

### Verify a task

`collab verify [<id>]` runs the checks and the gates of a landing in the task worktree. When they all pass, it writes a green record for the head and the current base tip. Run it after `sync` and before `submit`. Without an id, it uses the task of the branch that is checked out. `verify` runs the checks and the gates in a throwaway checkout of `HEAD`.

```sh
collab verify
```

```text
collab: fix-login: green at 4d1e0a7c on 0e2e79de
```

- The command refuses a dirty worktree, a rebase in progress and a branch that lacks the base tip. In the last case, run `collab sync` first.
- It reads the gates and the other config from the base branch, as `land` does.
- If a check or gate fails, it prints `<id>: not green` and the detail. It exits 3 and writes no record.
- When `reuse_green` is `off`, it prints a note on stderr: `collab: note: reuse_green is off; collab land will not use this record`.
- It writes a `verified` journal entry with the fields `head`, `base_tip` and `phase`.

The record stays valid only while the base tip is the same. After another task lands, run `collab sync` and `collab verify` again.

`collab verify --ahead [<id>]` verifies a queued or active task against the head of the landing in progress, so you do not wait for that landing to finish. It reads `landing.json`, rebases the task onto the head that the landing made, and runs the checks and gates there. The record uses that head as its base tip. The record matches a later landing only if the landing in progress succeeds and moves the base to that head. If that landing fails, no landing computes the same key, and the record stays unused. The command fails with exit 1 when:

- No landing is in progress.
- The landing has not made its head yet. The head exists after the rebase and the regeneration.
- The task is the one that lands.

It exits 3 and prints `<id>: conflicts with the landing in progress` when the task does not rebase onto that head. The rebase runs in a temporary worktree that the command removes.

### Change the queue

To take a queued task out of the queue, run `collab unsubmit <id>`. The task becomes `active` again. Submit it again to queue it at the back. `unsubmit` works while a `land` run works. Only the task that `land` is landing at that moment is refused. `collab sync` also refuses a queued task, because a rebase moves the branch and `land` bounces a task whose branch moved.

To change the landing order, run `collab queue move <id> first|last|after <other-id>`.

### Change the scope

To widen or narrow the scope of a task that you have not submitted, run `collab scope`:

```sh
collab scope add fix-login internal/session
collab scope rm fix-login internal/session
```

`scope` works on a task in the state `active`, `conflict` or `rejected`. It refuses a queued task, so run `collab unsubmit <id>` first. The hooks read the new scope on their next call.

- `add` refuses a prefix that another live task holds. A prefix under a `shared` path never clashes. A prefix that the task already covers changes nothing.
- `rm` accepts only a prefix that is in the task scope. It refuses a prefix that covers a path that the branch already changes, a path with a staged or unstaged change, or an untracked path in the task worktree. It refuses to remove the last prefix.
- Each change writes a `scope-changed` journal entry with the fields `added`, `removed` and `scope`.

Scope prefixes match whole path components. The prefix `internal/log` covers `internal/log/x.go` but not `internal/login.go`. `start` and `scope add` print a warning when a prefix covers no tracked path but starts the name of one. The warning does not fail the command:

```text
collab: warning: scope prefix "pkg/log" covers no tracked path; prefixes match whole path components, so it does not cover "pkg/login.go"
```

A prefix for a new file or directory gets no warning.

### Release a task

To release a task without landing it, run `collab abandon <id>`. The worktree and branch stay until you remove them. `collab doctor` prints the command for each leftover and never runs it.

To release a task and remove its worktree and branch in one step, run `collab abandon --remove <id>`. The command refuses uncommitted changes and commits that are not on the base branch. It also refuses when the worktree holds ignored files that no `keep` prefix covers. It prints up to 20 of them and the number that remain. Add `--discard` to drop all of these. `--discard` needs `--remove`. The command refuses a task branch that another worktree has checked out, rebases or bisects. It makes every check before it changes anything. It also does this with `--discard`. It refuses commits on a detached `HEAD` that no other branch, tag or remote ref holds, unless you pass `--discard`. When all checks pass, it moves the ignored files under the `keep` prefixes to `<git common dir>/collab/kept/<id>/`, removes the worktree, and deletes the branch. If that directory exists, the files go to `kept/<id>.2/` or a higher number. The command prints the directory that it used.

When `land` removes the worktree of a landed task, it moves the ignored files under the `keep` prefixes to `<git common dir>/collab/kept/<id>/`, or to `kept/<id>.2/` and higher numbers when that directory exists. `land` does not remove a worktree whose `HEAD` is at a commit that did not land. It keeps the worktree and the task branch and records a note.

## Protected paths

A protected path is a path that a task can change only with approval. The gates and `.collab.yaml` judge a task, so a task must not change them on its own. `.collab.yaml` is always protected. The `protect` key adds more paths, for example `deploy/` or `Makefile`.

The coordinator approves a task with one of these commands:

```sh
collab start fix-deploy --scope deploy --allow-protected
collab scope add fix-deploy --allow-protected
```

`scope add <id> --allow-protected` with no prefix only approves. It also works on a queued task. Each approval writes a `protect-approved` journal entry, and `collab status` prints `<id>: allow-protected set`.

Four parts of `collab` enforce the rule:

- In a task worktree, the editor hook and the `pre-commit` hook deny a write or a commit that changes a protected path. The reason reads `protected path <path>: needs coordinator approval: collab scope add <id> --allow-protected`.
- `scope add` refuses a prefix that overlaps a protected path until the task has approval.
- `land` holds a queued task that changes a protected path without approval. The task stays queued, no gate runs, and the run continues with the next task. The outcome is `held`, and `land` journals `protected-held` with the `paths` field.
- When an approved task lands a change to a protected path, `land` journals `protected-landed` with the same field and prints a `protected-landed:` line.

A `held` task needs `collab scope add <id> --allow-protected`. Then run `collab land` again.

## What each landing check catches

`land` rebases each task onto the base tip in a temporary worktree. It then runs these checks in order. A failed check sets the task to `rejected` and leaves the base unchanged.

Before it runs the gates, `land` refuses a base checkout that has tracked changes. It stops with exit 1 and moves nothing. See [The base checkout is dirty](operations.md#the-base-checkout-is-dirty).

An untracked or ignored file in the base checkout can be in the way of a task. An ignored file is in the way when the task adds a path that meets it. `land` then holds that task before the gates. The task stays queued, the run continues with the next task, and `land` exits 3. It journals `base-blocked` with the `paths` field. Move or remove the file, then run `collab land` again.

The rebase does not replay merge commits. `land` rejects a task when a change that only a merge commit holds is lost. Replace the branch commits with plain ones and submit again.

`land` prints each outcome as the task settles, not at the end of the run. It lists the queue again after each task. A task that you submit, move with `collab queue move` or take out with `collab unsubmit` while `land` runs takes effect in the same run. For each gate it prints one line on stderr with the gate command and the log file:

```text
collab: t1: gate 1/1 sleep 3 (log: <git common dir>/collab/logs/t1.log)
```

The log holds the output of every gate of the task, each after a `== gate <n>/<total>: <command> ==` header line. Each landing of the task replaces the log.

| Check | Catches | Known limit |
|---|---|---|
| `scope` | A changed, added or deleted path outside the scope, the `shared` paths and the `generated` paths. A rename counts both paths. A path in the scope of another live task, unless it is shared or generated. This happens only when the `shared` list changed after the tasks started. | None known. |
| `conflict-markers` | An added line that starts with `<<<<<<< ` or `>>>>>>> `. The finding names the first one in each file. | It ignores `=======` and every line that the task did not add. |
| `revert-guard` | A task that removes or changes lines that other tasks landed after it started, keeps lines that they removed, or brings back a file that they deleted. See below. | It does not catch a semantic revert that changes no line, or the restore of a line without a letter or digit. |
| `ratchet` | A new output line from a `ratchet` command, compared with the base tip. See below. | It ignores the exit code of the command. |
| `gates` | A failure of the combined tree, for example a renamed symbol that another task still uses. The first failing gate, or the first gate that exceeds `gate_timeout`, rejects the task. | Only as strong as the gate commands. Without `gate_timeout`, a gate has no time limit. With `reuse_green: on`, a matching green record skips the gates. See [Reuse green records](#reuse-green-records). |

A textual conflict during the rebase sets the task to `conflict`. Run `collab sync`, resolve the files, and submit again. If you merged the base branch into the task branch and resolved it, `collab sync` refuses that merge commit and prints the remedy.

### Revert guard

The guard compares the task with the base tip. The window is the set of commits that landed after the task started. The guard does nothing when the base has not moved. It skips `generated` paths.

- A line hit: the guard blames every line that the task removes or changes, at the base tip. A line from a window commit is a hit. It reports one finding for each commit and file.
- A restored line: the task adds a line that the file held when the task started and that the base tip does not hold. A window commit removed it. A line without a letter or digit, such as `}`, is not judged. A line that the tip still holds elsewhere in the file is not judged either. The finding names the newest window commit that changed the file. When a line hit of the same commit covers the change, the guard reports only the line hit.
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

A reformat or line-ending commit that lands in the window takes the blame for every line it touches. A later task that edits those lines fails the guard. Land format-only changes before tasks start, or pass `--supersedes <sha>:<path> --reason <text>` to `submit`.

### Ratchet

The check runs each `ratchet` command on the base tip and on the task, in two worktrees. It reports each output line that occurs more often in the task output than in the base output.

- It compares lines as a multiset. Blank lines and surrounding spaces do not count.
- It drops the line number and the column number that follow a file name, with or without an extension (`Makefile:12`), so an edit above a finding does not make it new.
- It replaces the worktree root path with `$WORKTREE` in both outputs before the comparison. The command can print absolute paths.
- It caches the base output in `<git common dir>/collab/ratchet/cache/`, one file for each base tip and command. When it writes a new cache file, it deletes the cache files of other tips that are older than 7 days.
- A base run that an interrupt or a signal stops is not cached. The check fails instead.

#### Example: detect duplicated code

`collab` has no built-in duplicate detection. A ratchet command can add it. The command must print one line for each finding. This recipe uses `dupl` for Go. It prints `file.go:50-57: duplicate of other.go:10-17`.

```yaml
ratchet:
  - dupl -t 30 -plumbing . | sed -E 's/:[0-9]+-[0-9]+//g'
```

The ratchet drops the position `:50` but leaves the `-57` end of a `dupl` range. The `sed` removes both, so an edit above a clone does not make it new. Without `sed`, a line shift would fail the task.

Tested with `dupl` in a scratch repository: a task that copied a function into a new file was rejected with `a.go: duplicate of b.go` and `b.go: duplicate of a.go`. The threshold `-t 30` is an example. Tune it for your code.

### Queue behaviour

- A regenerate command, a check, or a gate that moves `HEAD` or leaves tracked files changed rejects the task. Untracked files do not count. A regenerate command can change files under its own `path`. `land` commits them as `chore: regenerate <path>`.
- With `reuse_green: on`, `land` skips the gates of a task that has a green record with the same tree, base tip and gate list. The checks still run.
- A check that cannot run rejects that one task. `land` continues with the next task. A cancelled run stops `land`.
- A gate that exceeds `gate_timeout` rejects that one task with the detail `gate timed out after <limit>: <gate>`. `land` continues with the next task.
- A gate or a regenerate command that a signal kills rejects that one task. `land` stops the processes that the command left. `land` continues with the next task.
- If a land run stops with an error, or an interrupt (SIGINT, SIGTERM or SIGHUP) cancels it, `land` writes a `land-failed` journal entry. The `task` field names the task in progress. The `detail` field holds the error text.
- If the task branch moves after `submit`, `land` bounces the task. The task returns to `active`. For a moved tip, the detail reads `branch tip moved <old>..<new> after submit; run collab sync, re-run the gate, then collab submit`. The `bounced` journal entry holds the `old_tip`, the `new_tip` and a `cause`, and the new tip again in `tip`. If the branch moves while `land` runs, the landing stands. `land` keeps the worktree and the branch and records a note in the task detail.
- The task worktree can have a detached `HEAD` or another branch checked out. If that `HEAD` is at a commit that did not land, `land` keeps the worktree and the task branch and records a note with the commit.
- After a landing, `land` moves the ignored files that a `keep` prefix covers to `<git common dir>/collab/kept/<id>/`, or to `kept/<id>.2/` and higher numbers when that directory exists. It records the directory that it used in the `kept` field of the `landed` journal event. If the move fails, `land` keeps the worktree and the branch.

## Landing outcomes

`land` prints one line for each task, `<id>: <outcome>`, with `at <sha>` when the task has a head. It adds indented lines for the reason, the timing, protected paths and waived findings.

| Outcome | Task state afterwards | Exit code of `land` |
|---|---|---|
| `landed` | `landed` | 0 |
| `conflict` | `conflict` | 3 |
| `rejected` | `rejected` | 3 |
| `bounced` | `active` | 3 |
| `held` | `queued` | 3 |
| `skipped` | unchanged | 0, unless another task ended with exit 3 |

A `skipped` task is no longer the submission that the run listed. It left the queue, or the worker submitted it again.

A `rejected` line has a `reason: <class>: <reason>` line. The class is one of these values:

| Class | Meaning |
|---|---|
| `timeout` | A gate or a regenerate command ran longer than `gate_timeout`. |
| `test` | A gate or a regenerate command exited with a non-zero code. |
| `check` | A check failed (scope, conflict markers, revert guard or ratchet), a command changed the tree, or a precondition of the task failed. |
| `infra` | A check could not run. |

A `bounced` line has a `cause: <cause>` line. The cause is `commit` when the new tip descends from the submitted commit, `rewrite` when it does not, and `dirty` when the worktree has uncommitted changes.

The `timing:` line lists the phases that `land` measured, for example `timing: lock 0.0s, rebase 1.0s, gates 0.0s, merge 4.4s`. The same values go to the journal as `lock_wait_s`, `rebase_s`, `gate_s` and `merge_s`.

## Gates

A gate is a shell command that must exit 0 on the rebased tree. The `gates` list applies to each task. A key of `extra_gates` names a gate that applies only to the tasks that need it:

```yaml
gates: ["make check"]
extra_gates:
  bench: "make bench"
gate_paths:
  - gate: bench
    paths: ["internal/queue"]
```

A task needs an extra gate in two cases:

- The task asks for it with `--gate <name>` on `start`, `adopt` or `handoff`, or with `collab gate add <id> <name>...`.
- The task changes a path that a `gate_paths` entry lists for that name. The match ignores case.

`gate add` works on a task that is not queued. An unknown name is an error:

```text
collab: unknown extra gate "nope": .collab.yaml defines bench
```

`verify` and `land` run the `gates` first, then the extra gates in name order. `require_green` runs no gate. It makes `submit` look for a green record of the same gate list. The extra gate names and commands come from the base branch. If a task names a gate that the base config no longer defines, `land` rejects the task. A name starts with a letter or a digit and holds only letters, digits, `_`, `.` and `-`.

`collab status` shows only the requested names, as `<id>: extra gates <names>`. It does not show the names that `gate_paths` adds.

A task that requests a gate has record format version 2. An older `collab` refuses that record, so it cannot skip the gate.

### Gate time limit and artifacts

`gate_timeout` limits the run time of each gate. The value is a duration such as `45m` or `90s`. A value of `0`, or no key, sets no limit. A negative value is an error. When a gate runs longer, `land` stops it and rejects the task with the detail `gate timed out after <limit>: <gate>`. The run then continues with the next task. The limit also applies to each `regenerate` command and to each run of a `ratchet` command. `land` stops the process group of a command that runs longer. A `regenerate` command that runs longer rejects the task with the detail `regenerate <path> timed out after <limit>: <command>`. A `ratchet` command that runs longer is a check that cannot run.

`artifacts` lists paths, relative to the repository root, that a rejected task keeps. When `land` rejects a task, it moves each listed path that exists from the landing tree to `<git common dir>/collab/rejected/<id>/`. It copies the gate log there as `gate.log`. The `rejected` journal entry names the directory in its `artifacts` field. The next landing of the same task deletes the directory first. `land` resolves symlinks before it moves a path. It skips a path when a symlink in its parent directories leads out of the landing tree, and it adds a note to the `rejected` detail. A listed path that is itself a symlink moves as a link. `land` never moves or deletes the target of the link.

### Gate environment

Every gate sees these environment variables:

| Variable | Value |
|---|---|
| `COLLAB_PHASE` | `land` for `collab land`, `verify` for `collab verify`, `verify-ahead` for `collab verify --ahead`. |
| `COLLAB_TASK` | The task id. |
| `COLLAB_BASE_TIP` | The base tip that the head is built on. For `verify --ahead`, the head of the landing in progress. |
| `COLLAB_HEAD` | The commit that the gates run on. |

### Reuse green records

A green record is proof that the gates passed on one tree. `collab verify` writes one, and `land` writes one after the gates pass when `reuse_green` is `shadow` or `on`. The record is a file in `<git common dir>/collab/green/`. Its name holds three values:

- The git tree of the head that the gates ran on.
- The tip of the base branch that the head was built on.
- A hash of the commands that run: `gates` and the selected extra gates. The hash covers the command text only.

`reuse_green` has three values. The default is `off`.

| Value | Effect on `land` |
|---|---|
| `off` | `land` neither reads nor writes records. |
| `shadow` | `land` runs the gates. It journals `would_reuse` as `true` or `false` on the `landed` entry, or on the `rejected` entry if a gate fails. |
| `on` | `land` skips the gates when a record has the same tree, base tip and gate hash. It prints `collab: <id>: gates reused (green record <tree>)` on stderr and journals `gates` set to `reused` on the `landed` entry. |

The checks (scope, conflict markers, revert guard, ratchet) always run. Only the gates can be skipped. With no gate command for the task, `land` reads no record.

A record matches only when all three values match. If another task lands first, the base tip moves, and the gates run again. A task that changes the tree also gets a new key. Reuse is therefore safe only for a gate whose result depends on the tree and nothing else.

A gate that reads state outside the tree is not safe to reuse. That state includes the network, the clock, untracked files and caches. A record says that the gate passed once. It does not say that the gate would pass again. Set `reuse_green: shadow` first. Read the `would_reuse` values in the journal and the outcomes of the landings. Move to `on` when you trust the gates.

`require_green: true` makes `submit` refuse a task whose head has no record for the current tip of the base branch. The error is `no green record for this head: require_green is set and agent/<id> has no record on <base>; run collab sync, then collab verify`. `require_green` works with any `reuse_green` value.

`collab verify` writes a record before you submit. See [Verify a task](#verify-a-task).

### Verify ahead

The `verify_ahead` key accepts `off` and `auto`, and the default is `off`. With `auto`, `land` starts one background `collab verify --ahead` run for the next queued task when a landing reaches its gates (see [Verify a task](#verify-a-task) for the manual command).

- The run checks task B against the head of task A, the landing in progress, in its own `_ahead-<id>` tree. Its gates get `COLLAB_PHASE=verify`, so a gate wrapper does not give it merge-lane resources.
- It only writes a green record. The record is used when B lands on exactly that head and `reuse_green` is `on`. With `reuse_green: shadow`, `would_reuse` and `would_reuse_why` in the journal show what the run would save.
- When A lands, B waits for the run before its own gates, for at most `gate_timeout` when that is set. When A is rejected, conflicts or bounces, the run is cancelled and its tree is removed. The run is also cancelled when `land` exits.
- Only one run is live per `land` process. No run starts when the 1-minute load average is at or above `verify_ahead_max_load` (`0`: the number of CPUs), or when the load is unknown.
- The journal records `ahead-started` (`behind`: the task ahead), `ahead-finished` (`result`: `green`, `red` or `cancelled`; `duration_s`) and `ahead-skipped` (`reason`: `load`, `busy`, `no-next`, `has-record`, `no-gates` or `reuse-off`).

## Adopt a branch

`collab adopt` registers a branch that you made outside `collab start`, for example a branch from a session without the hooks. The branch then gets the same scope check, revert guard, checks, gates and queue as any task.

```sh
collab adopt fix-session --branch my-feature --scope internal/session
```

The command takes the same `--scope` and `--owner` flags as `start`. `--branch` accepts a branch or a commit. It prints the worktree path on stdout and this line on stderr:

```text
collab: adopted <id> on agent/<id> from <ref> (<sha>), base <sha>, scope <prefix>
```

- The task base is the merge base of the branch and the base branch. The revert guard window starts there. Commits that landed on the base before that merge base are not protected for this task.
- The command creates the branch `agent/<id>` at the commit of `<ref>`, with its worktree. It does not move or delete `<ref>`, and it never pushes. It fetches only with `--fetch`.
- It refuses a ref that is not a commit. It refuses a ref with no history in common with the base branch. It refuses a branch that the base branch already holds.
- It refuses a branch that changes a path outside the scope, the `shared` paths and the `generated` paths. It also refuses a scope that another live task holds.
- It writes an `adopted` journal entry with the fields `ref`, `sha`, `base_sha` and `scope`.

For a branch in a separate clone, see [Separate clones](#separate-clones).

Continue in the worktree with `collab sync`, `collab verify` and `collab submit`.

## Separate clones

A separate clone shares no claims, no queue and no journal. Land from one clone only. A branch made in another clone reaches the landing clone as a remote branch. Three commands bring it in.

### Adopt a fetched branch

```sh
collab adopt fix-session --fetch origin --branch fix-session --scope internal/session
```

`--fetch <remote>` runs `git fetch <remote> <branch>` and adopts the fetched tip. The scope stays required. The command makes no guess about it. An adopt with `--fetch` has the same refusals as any other adopt.

### Propose a scope

```sh
collab adopt fix-session --fetch origin --branch fix-session --propose
```

```text
proposed scope: internal/session
```

`--propose` prints a candidate scope and exits 0 without an adoption. `--scope propose` does the same. The candidate holds the shortest prefix of each changed path that no live task clashes with. Paths that a live task holds all the way down print on a second line, `no free prefix for: <paths>`. Review the candidate, then pass it as `--scope`.

### Report and adopt with `intake`

`collab intake` lists the remote branches that match a glob. The default remote is `origin`. Use `--remote <name>` to choose another one. The glob comes from `--pattern`, or else from the `pattern` of each `intake` rule. It follows `path.Match`, so `*` stops at `/`.

```sh
collab intake --remote origin --pattern 'agent/*'
```

For each branch the report prints the commit, then these lines when they apply: `proposed scope`, `no free prefix for`, `held by live tasks`, `protected paths` and `conflicts with <task>: <files>`. The command fetches branch objects. It changes no ref and no task.

`collab intake --adopt` adopts the branches that an `intake` rule of the base branch covers:

```yaml
intake:
  - pattern: "agent/*"
    scope: ["internal/session"]
    max: 3
```

| Key | Rule |
|---|---|
| `pattern` | Required. A `path.Match` glob over the branch name. |
| `scope` | Required. At least one prefix. The adopted task claims exactly this scope. |
| `max` | Branches that one run adopts under the rule. `0` or absent means 5. A negative value is an error. |

`--adopt` refuses a branch in these cases:

- It changes a protected path.
- It changes a path outside the `scope`, the `shared` paths and the `generated` paths.
- The journal shows that a task adopted the same commit.
- The run reached `max` for the rule.

A refusal prints `skipped: <reason>`, and the command exits 3. An adopted branch becomes a task with an id made from the branch name, in lower case, with each character outside `a-z`, `0-9`, `.`, `_` and `-` replaced by `-`. Each adoption journals `intake-adopted` with the fields `remote`, `branch` and `sha`. `--adopt` fails when the config has no `intake` rule. `intake` without `--pattern` fails when the config has no rule either.
