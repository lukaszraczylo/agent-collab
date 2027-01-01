# Operations

This page is for the person who runs `collab`: problems, recovery, limits and upgrades.

## Reading `collab doctor`

`collab doctor` removes nothing. It prints one finding per leftover or problem, and the command that clears it:

```text
<kind>: <subject>: <detail>
  fix: <command>
```

It ends with `<n> finding(s); collab doctor removes nothing`. It exits 3 when it finds something and 0 when it finds nothing. In a repository with `.collab.yaml`, it also prints a note that it cannot check the Claude Code hook. Run `collab check-write <path>` in a task worktree to see what that hook would answer.

| Kind | Meaning | Remedy it prints |
|---|---|---|
| `git-version` | The installed git is older than 2.43. | `install git 2.43 or later` |
| `registry-missing` | The registry has no task records, but agent branches or worktrees exist. | Check each worktree with `git -C <path> status` and `git log <base>..<branch>` before you remove anything. |
| `task-unreadable` | A task file cannot be decoded. The finding names the file. | `repair or remove '<file>'` |
| `worktree-missing` | A live task has no worktree directory. | `collab abandon <id>` |
| `branch-missing` | A live task has no `agent/<id>` branch. | `collab abandon <id>` |
| `base-missing` | A live task records no base, or its base branch does not exist. | `collab abandon <id>, or restore the base branch` |
| `orphan-branch` | An `agent/` branch has no live task. | `git branch -d '<branch>'` |
| `orphan-worktree` | A worktree on an `agent/` branch has no live task. | `git worktree remove '<path>'` |
| `landing-interrupted` | A queued task whose landing moved the base but never recorded `landed`. See [Recovery](#recovery). | `collab land` |
| `unjournalled-commit` | A commit reached the base branch outside `collab land`. See [Reported, not prevented](#reported-not-prevented). | ``inspect with `git show <sha>`; the commit skipped the landing checks`` |
| `hook-inactive` | The `pre-commit` hook file is missing, not executable, or does not contain `collab check-commit`. See [Hooks](hooks.md#check-that-the-hook-is-active). | `see docs/hooks.md` |
| `config-warning` | `.collab.yaml` on the base branch holds a key that this `collab` does not know. | `fix or remove the key in .collab.yaml on the base branch` |
| `land-leftover` | A directory under the landing root is left by a landing or a verify run, or a directory under the old root `<git common dir>/collab/land/`. A tree that a live collab process holds is not reported. See [Where state lives](reference.md#where-state-lives). | `rm -rf '<dir>' '<dir>.lock' && git worktree prune` |
| `ratchet-leftover` | A directory named `_ratchet-*` under the landing root is left by a ratchet run, or a directory under `<git common dir>/collab/ratchet/` other than `cache`. | `rm -rf '<dir>' '<dir>.lock' && git worktree prune` |
| `ratchet-cache` | The ratchet cache holds more than 50 files. | `rm -rf '<dir>'` |
| `idle-task` | A live task has no commit and is older than 24 hours. | `collab abandon <id>` |

`doctor` finds the `pre-commit` hook with `git rev-parse --git-path hooks/pre-commit`, so it honours `core.hooksPath`. It checks the hook only when the base branch holds a `.collab.yaml`. If a task file is unreadable, `doctor` can also report that task's branch and worktree as `orphan-branch` and `orphan-worktree`. Repair the file first.

## Recovery

Each entry gives the symptom, how to confirm it, and what to do. "Covered by test" means that a Go test proves the behaviour. The kill cases have test coverage only, not a manual reproduction.

### `collab land` was killed after the base moved

- Symptom: the task is still `queued`, but its commits are on the base branch.
- Confirm: `collab doctor` prints `landing-interrupted: <id>: landing of <sha> stopped after the fast-forward to <sha>; the task is still queued`.
- Action: run `collab land`. It finishes the bookkeeping. It does not run the checks or the gates again, and it does not move the base. The `landed` journal entry carries `recovered` set to `true`.
- Covered by test: `TestLandRecoversInterruptedLanding` in `internal/queue/recover_test.go`. `TestLandWritesIntentBeforeFastForward` covers the `landing-intent` entry that makes this possible.

### `collab land` was killed after the task was marked landed

- Symptom: the task is `landed`, but its worktree or its `agent/<id>` branch still exists, and the journal has no `landed` entry for it.
- Confirm: `collab doctor` prints `orphan-worktree` or `orphan-branch` for the task.
- Action: run `collab land`. Before it lands queued tasks, it removes the worktree and the branch of each landed task whose landing intent has no `landed` entry, and writes that entry with `recovered` set to `true`. It keeps both when the worktree `HEAD` is at a commit that did not land.
- Covered by test: `TestLandFinishesLandedTaskAfterCrash` in `internal/queue/finishlanded_test.go`. The Lean model `lean4/Collab/Landing.lean` proves that one complete run finishes a landing after a crash at any step.

### `collab land` was killed earlier

- Symptom: the task is still `queued` and the base did not move.
- Confirm: `collab doctor` shows no `landing-interrupted`. It can show `land-leftover` for the temporary worktree. `collab status` can show `stale landing marker`.
- Action: run `collab land` again. The next landing of the same task removes its leftover land tree, in the landing root or in the old root. Remove other leftovers with the command that `doctor` prints.
- `TestLandIgnoresIntentWhoseHeadIsNotOnTheBase` in `internal/queue/recover_test.go` covers an intent whose commits never reached the base.

### Another land is running

- Symptom: `collab land` stops at once with the holder pid.

  ```text
  collab: take land lock: lock <git common dir>/collab/land.lock (held by pid 56368): lock is held
  ```

- Confirm: `ps -p <pid>`. Use `collab land --wait` to wait for the other run.
- Action: wait. The locks are `flock` locks, and the kernel releases them when the process ends. Never delete `registry.lock` or `land.lock`.

### Commit signing fails during a landing

- Symptom: `collab land` exits 1. It occurs, for example, with `commit.gpgsign` set and a signing program that fails.

  ```text
  collab: land w: rebase failed without a conflict: git -c rerere.enabled=false rebase --no-autostash <sha>: exit 1: Rebasing (1/1); error: gpg failed to sign the data:; (no gpg output); error: failed to write commit object; Could not apply <sha>... # feat(w): n
  ```

- Confirm: the base branch is unchanged, the task is still `queued`, and the landing root holds no directory for the task. Landing signs only while it rebases in the temporary worktree. The fast-forward comes after.
- Action: fix signing, for example unlock the key agent. Then run `collab land` again.
- Covered by test: `TestLandInfrastructureFailure` in `internal/queue/land_test.go` sets `commit.gpgsign` and a failing `gpg.program`. It asserts that the landing errors, the task stays `queued`, the base is unchanged and no land directory remains.

### The base checkout is dirty

- Symptom: `collab land` exits 1 before it runs the gates and before it moves the base.

  ```text
  collab: land b: base checkout <repo> has tracked changes:; M a/f.txt
  ```

- Confirm: `git status` in the base checkout. The base branch did not move, and the task is still `queued`.
- Action: commit, stash or discard the tracked changes. Then run `collab land`. Untracked files do not block it, unless a landing would overwrite one.

### A task file cannot be decoded

- Symptom: `collab status` prints a warning and leaves the task out. `collab land`, `collab start` and `collab submit` stop. The guard hooks print a warning and allow writes, commits and merges, so they check no scope.

  ```text
  collab: warning: unreadable task file <git common dir>/collab/tasks/c.json: decode <git common dir>/collab/tasks/c.json: corrupt record: invalid character 'b' looking for beginning of object key string
  ```

  ```text
  collab: list tasks: decode <git common dir>/collab/tasks/c.json: corrupt record: invalid character 'b' looking for beginning of object key string
  ```

- Confirm: `collab doctor` prints `task-unreadable` with the file name.
- Action: repair the file, or remove it. Removing the file releases the scope of the task. The branch and the worktree stay, and `doctor` then lists them as `orphan-branch` and `orphan-worktree`.

### The registry directory was deleted

- Symptom: `collab status` shows no tasks, but `agent/` branches and worktrees exist.
- Confirm: `collab doctor` prints `registry-missing`.
- Action: check each worktree with `git -C <path> status` and `git log <base>..<branch>` before you remove anything. The worktrees can hold unlanded work.

### A record was written by a newer collab

- Symptom: every command that reads the registry stops, including `status` and `doctor`.

  ```text
  collab: scan tasks: task "c" has format version 2, this collab reads up to 1: record written by a newer collab; upgrade collab
  ```

- Confirm: the `version` field of the file in `<git common dir>/collab/tasks/` is higher than the one your binary reads.
- Action: upgrade `collab`.

### A task is `conflict` or `rejected`

- Symptom: `collab land` ends with exit 3 and names the task.
- Confirm: `collab status` shows the state. See [What each landing check catches](running.md#what-each-landing-check-catches).
- Action: run `collab sync`, fix the files, and run `collab submit` again. If you merged the base branch into the task branch and resolved it, `collab sync` refuses that merge commit and prints the remedy. See [Run a task](running.md#run-a-task) and [Revert guard](running.md#revert-guard).

## What is enforced where

Each row is a path that an agent can take. "Blocked at" names the first point that stops it. "Caught at landing by" names the check that finds it later. "Not covered" names what no part of `collab` stops.

| Path | Blocked at | Caught at landing by | Not covered |
|---|---|---|---|
| Edit with an editor tool that calls the hook | The editor hook denies a write outside the scope, and any write in the base checkout while tasks are live or in strict mode. | `submit` and the `scope` check. | An editor tool without the hook. |
| Edit through a shell command | Nothing. | `submit` refuses a task with out-of-scope paths. The `scope` check repeats it. | An edit inside your own scope is always allowed. |
| Commit | The `pre-commit` hook denies staged paths outside the scope, and every commit on the base branch while tasks are live or in strict mode. A resolved merge of the base on a task branch can commit the paths that the base brings in unchanged. | `submit` and the `scope` check. | A repository without the hook installed. |
| Commit with `--no-verify` | Nothing. | In a task branch, `submit` and the `scope` check. | On the base branch, nothing prevents it. `status`, `land` and `doctor` report it. See [Reported, not prevented](#reported-not-prevented). A later task that removes its lines fails the `revert-guard`. |
| Direct commit on the base while a task is live | The `pre-commit` hook. | Nothing. | Without the hook, nothing prevents it. `status`, `land` and `doctor` report it. |
| `git add -A` or `git commit -a` in a shared checkout | In the base checkout, the `pre-commit` hook denies the commit. A task worktree stages only its own files. | The `scope` check, for a task branch. | Without the hook, the commit on the base branch holds every uncommitted file in that checkout. `doctor` reports the commit. |
| `git stash` | Nothing. | Nothing. | The stash list is shared by all worktrees of the clone. One agent can pop the stash of another. |
| Manual `git merge` that makes a merge commit on the base | The `pre-merge-commit` hook, on the base branch while a task is live or in strict mode. | Nothing. | Without the hook, `status`, `land` and `doctor` report it. `doctor` marks it `(merge commit)`. |
| Manual fast-forward onto the base | Nothing. git runs no hook for a fast-forward. | Nothing. | `status`, `land` and `doctor` report the commits. The task stays `active`, and `submit` fails with "task branch has no commits of its own". Run `collab abandon <id>`. |
| A worktree made outside `collab start` (agent with worktree isolation, `git worktree add`) | The Claude Code worktree hook denies it in an enabled repository, with or without live tasks. | Nothing, until you run `collab adopt <id> --branch <ref> --scope <prefix>`. Then the branch gets the scope check, the checks and the queue. See [Adopt a branch](running.md#adopt-a-branch). | A session without the hook, a detached worktree, and a command hidden in `bash -c`, a script, or a variable whose value the command line does not show. A manual merge of that branch is the "Manual `git merge`" row. |
| A task that never submits | Nothing. | Nothing. | The claim has no timeout. The scope stays held until you run `collab abandon <id>`. `collab status` shows the age. `doctor` reports `idle-task` after 24 hours with no commits. |
| A second clone (CI, a pod, another machine) | Nothing. | Nothing. | The clone shares no state with the first one. |

Two limits apply to the whole table:

- A session that never runs `collab start` gets no protection from claims. It works in the base checkout or in its own branch. Only the hooks reach it, and only in the base checkout. Set `strict: true` in `.collab.yaml` to make the hooks deny its writes and commits in the base checkout even when no task is live. `strict` does not cover a tool that does not call the hooks, such as a shell command or an editor without the hook. It does not stop a commit made with `--no-verify`.
- A separate clone shares no claims, no queue and no journal. Land from one clone only.

### Reported, not prevented

Some paths cannot be blocked. A fast-forward runs no git hook. `--no-verify` skips the hooks. A process without the hooks installed skips them too. `collab` reports the resulting commits. It reports a first-parent commit on the base branch that arrived after a live task started and that no landing recorded.

`collab status` prints a line at the end:

```text
1 commit(s) reached the base branch outside collab land; run `collab doctor`
```

`collab land` prints the same text as a warning on stderr and continues:

```text
collab: warning: 3 commit(s) reached the base branch outside collab land; run `collab doctor`
queue is empty
```

`collab doctor` lists each commit as `unjournalled-commit`. These lines come from three cases: a manual merge commit, a manual fast-forward, and a direct commit made with `--no-verify`.

```text
unjournalled-commit: 2b3c0bf087e07b782ce1ef520d1760b5cfcddf95: "Merge t2 by hand" reached the base branch outside collab land (merge commit)
  fix: inspect with `git show 2b3c0bf087e07b782ce1ef520d1760b5cfcddf95`; the commit skipped the landing checks
unjournalled-commit: 311a1c867a46b43a362f61c43555f46fedcc47bd: "feat: t1" reached the base branch outside collab land
  fix: inspect with `git show 311a1c867a46b43a362f61c43555f46fedcc47bd`; the commit skipped the landing checks
unjournalled-commit: d254ffd9b19616b58fe36d6ecde3b5660a01d070: "docs: readme direct" reached the base branch outside collab land
  fix: inspect with `git show d254ffd9b19616b58fe36d6ecde3b5660a01d070`; the commit skipped the landing checks
3 finding(s); collab doctor removes nothing
```

A commit appears in the report only while a live task exists that started before the commit arrived. A commit from before every live task started is never reported. `land` does not stop and does not check the commits. Review them with `git show`.

## Platforms and limits

- macOS and Linux only. There is no Windows build, because the code uses `flock` and process groups.
- git 2.43 or later (tested on 2.43 and 2.47). `make test-git-floor` runs the tests against git 2.43 in a container; it needs Docker.
- Each landing makes a temporary checkout of the task in the landing root. The ratchet adds one checkout of the base tip. Large repositories land slowly.
- Gates, `regenerate` commands and `ratchet` runs have no time limit unless you set `gate_timeout`.
- A green record lives 7 days. `land` deletes older records when it starts. See [Reuse green records](running.md#reuse-green-records).
- Not tested, and therefore unsupported for now: Git LFS, submodules, sparse checkout, shallow clones, and a git directory on NFS (`flock`).
- The state format can change before 1.0.

### Measured cost

These numbers come from one Apple-silicon laptop with git 2.56. The repository held 100,001 files and ten live tasks. The only gate was `true`, and no ratchet was set.

| Command | Time |
|---|---|
| `collab start` | 5.8 s (it checks out a worktree) |
| `collab check-write` | 59 ms per call |
| `collab check-commit` | 61 ms per call |
| `collab submit` | 0.3 s |
| `collab radar` | 0.7 s |
| `collab status` | 0.2 s |
| `collab doctor` | 0.3 s |
| `collab land`, one task | 15.3 s |

Gates and ratchet commands add their own run time. In a repository without `.collab.yaml`, the write hook starts no git process. It only looks for the file (`internal/hook/write.go`, `CheckWrite`).

## Alerts

Read the journal for these three signals. The examples use `jq`, which is not part of `collab`. Run them from any worktree of the clone.

```sh
J="$(git rev-parse --path-format=absolute --git-common-dir)/collab/journal.jsonl"
```

1. Any `rejected` entry. Alert on each new line:

   ```sh
   jq -c 'select(.event == "rejected") | {time, task, reason_class: .fields.reason_class, reason: .fields.reason}' "$J"
   ```

2. A gate that ran longer than 30 minutes. `gate_s` is in seconds, so the limit is 1800:

   ```sh
   jq -c 'select(.event == "landed" or .event == "rejected") | select((.fields.gate_s // "0") | tonumber > 1800)' "$J"
   ```

3. A queue head that waited longer than 2 hours. `collab status --json` names the head in `queue`. The time of its last `submitted` entry starts the wait. The limit is 7200 seconds:

   ```sh
   id=$(collab status --json | jq -r '.queue[0] // empty')
   jq -rs --arg id "$id" '[.[] | select(.event == "submitted" and .task == $id)] | last | .time | sub("\\.[0-9]+Z$"; "Z") | fromdateiso8601 | (now - .) > 7200' "$J"
   ```

   The command prints `true` when the head waited longer than 2 hours. `queue move` does not change the `submitted` time, so a task that you moved to the head can report a longer wait than it had at the head.

## Roll back a landing

The `landed` entry holds `base_before`, the base tip before the landing. To undo that landing, the operator runs this command in the base checkout, never a worker:

```sh
git reset --hard <base_before>
```

The command discards every commit after `base_before`, also the landings of other tasks that came later. The operator decides whether to push the result. `collab` never pushes, and never resets the base itself.

## Telemetry

Each run of a command sends one anonymous adoption ping: project name, version and timestamp. It has a 2-second timeout and cannot block the command. The hook commands, `radar --quiet`, `retire`, `statusline`, `version` and help requests send no ping.

To opt out, set `DO_NOT_TRACK=1`, `OSS_TELEMETRY_DISABLED=1` or `AGENT_COLLAB_DISABLE_TELEMETRY=1`. See [oss-telemetry](https://github.com/lukaszraczylo/oss-telemetry#disabling-telemetry) for the wire format and source.

## Upgrading

Release v0.31.3 does not have these features. They are new after it:

- [Session peers](sessions.md#session-peers)
- [Session handoff](sessions.md#session-handoff)
- [Session spawn](sessions.md#session-spawn)
- The [account list](setup.md#limit-the-accounts-that-can-take-work) for handoff, spawn and the session list
- [`collab statusline`](setup.md#status-line) and `collab statusline install`
- [Extra gates](running.md#gates)

A task that requests an extra gate has record format version 2, which an older binary refuses.

### Upgrading from 0.51.7

Do these steps:

1. In your Claude Code settings, change the `Edit|Write` matcher of the `collab hook pre-write` entry to `Edit|Write|NotebookEdit`. With the old matcher, the hook does not check NotebookEdit writes.
2. If you set `gate_timeout`, make it longer than your slowest `regenerate` command and `ratchet` run. The limit now applies to them too. A `ratchet` run on the base tip that times out is not cached, so each queued task runs it again and is rejected.
3. Commit each `ratchet` script to the base branch before a task needs it. A `ratchet` command that exits 126 or 127 on the base tip now rejects the task. This includes the task that adds the script. If `.collab.yaml` already names a missing script, commit the script to the base branch.
4. If a supervisor stops `collab` with SIGTERM or SIGHUP, let it send SIGKILL after a wait. These signals now ask each command to clean up. A command that is blocked on a read or write other than stdin does not stop.

Other changes in behaviour:

- A second Ctrl-C ends `collab` at once and skips the cleanup. A gate, `regenerate` or `ratchet` command can continue to run. Stop it yourself.
- A gate or `regenerate` command that a signal kills now rejects that one task, and `land` continues.
- `collab abandon --remove` refuses commits on a detached `HEAD` that no other branch, tag or remote ref holds. Put them on a branch, or pass `--discard` to drop them.
- `collab abandon --remove` refuses a task branch that another worktree has checked out, rebases or bisects, also with `--discard`.
- `collab` now lists a submodule change that the `ignore` setting in `.gitmodules` hides. A task with such a change outside its scope now fails the scope check.
- When the `kept/<id>/` directory of an earlier task exists, ignored files go to `kept/<id>.2/` or a higher number.
- The [worktree hook](hooks.md#worktree-hook) now follows `pushd` and keeps the old directory when the shell can skip a `cd`. It can deny a `git worktree add` that it allowed before.

### Upgrading to 0.20

Version 0.20 changes these defaults. Read them before you upgrade a repository that has live tasks.

- The landing worktree and the ratchet base tree moved from `<git common dir>/collab/land/` to the landing root, `<repo>/.worktrees/.land/`. `collab doctor` still reports a leftover in the old directory.
- `collab status --json` can report the state `landing` for a queued task whose landing runs now.
- `collab sync` on a queued task now exits 1. Run `collab unsubmit <id>` first.
- Every gate receives `COLLAB_PHASE`, `COLLAB_TASK`, `COLLAB_BASE_TIP` and `COLLAB_HEAD`.
- `land` writes the log of each gate to `<git common dir>/collab/logs/<id>.log`.
- `land` prints a start line for each gate on stderr.
- An interrupt (Ctrl-C) now makes `land` write a `land-failed` journal entry.
- `collab verify` runs in a throwaway checkout of `HEAD`.
- `artifacts` skips a path that a symlink moves outside the landing tree.
- `collab abandon --remove` makes all its checks first. It refuses ignored files that no `keep` prefix covers unless you pass `--discard`.
- `collab scope rm` also checks uncommitted and untracked paths.

## Uninstall

Follow [Uninstall](hooks.md#uninstall). It removes the hooks, the opt-ins, the state and the binary.
