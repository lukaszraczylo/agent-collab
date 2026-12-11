# collab

`collab` lets several coding agents work in one git clone without breaking each other's work. Each task claims path prefixes and works in its own worktree on the branch `agent/<id>`. A serial merge queue lands the queued tasks on the base branch, one at a time.

Parallel agents fail in four ways: one agent reverts work that another landed, two agents edit the same files and conflict, a task leaves stray files and branches behind, and two clean merges together break the build. `collab` answers with four layers:

1. Scope claims: `start` refuses a scope that overlaps a live task.
2. Radar: `radar` lists live tasks that touch the same files, and tasks that fell behind the base.
3. Serial queue: `land` rebases and checks one task at a time.
4. Landing checks: scope, conflict markers, reverted lines, a ratchet, and your gate commands run on the rebased tree.

`collab` acts only in a repository that has a `.collab.yaml` file. See [Trust model](#trust-model) before you enable it.

## Contents

- [Install](#install)
- [Quickstart: your first two parallel tasks](#quickstart-your-first-two-parallel-tasks)
- [Trust model](#trust-model)
- [What is enforced where](#what-is-enforced-where)
- [Platforms and limits](#platforms-and-limits)
- [Configure a repository](#configure-a-repository)
- [Run a task](#run-a-task)
- [Commands](#commands)
- [Exit codes](#exit-codes)
- [What each landing check catches](#what-each-landing-check-catches)
- [Where state lives](#where-state-lives)
- [Hooks](docs/hooks.md)
- [Security](SECURITY.md)

## Install

Requirements: macOS or Linux, and git 2.43 or later (tested on 2.43 and 2.47; older versions reject an option that the landing checks need). Go is needed only for a source build.

### Homebrew

Available from the first release. The cask installs the binary `collab`.

```sh
brew install --cask lukaszraczylo/taps/agent-collab
```

### Release archive

Each release holds one archive for each platform, named `agent-collab-<os>-<arch>.tar.gz`. `<os>` is `darwin` or `linux`. `<arch>` is `amd64` or `arm64`. The release also holds the checksum file `agent-collab-checksums.txt` and its cosign bundle `agent-collab-checksums.txt.sigstore.json`.

```sh
shasum -a 256 -c agent-collab-checksums.txt --ignore-missing
tar -xzf agent-collab-linux-amd64.tar.gz collab
```

Move `collab` to a directory on your `PATH`.

### From source

```sh
make install
```

`make install` builds `bin/collab` and copies it to `$BINDIR/collab`. `BINDIR` defaults to `GOBIN`, then to `$(go env GOPATH)/bin`. The command creates the directory and prints the destination. Make sure that directory is on your `PATH`. A source build needs the Go version in `go.mod`.

### Check the install

```sh
collab version
```

The optional editor and git hooks are in [docs/hooks.md](docs/hooks.md).

## Quickstart: your first two parallel tasks

This quickstart uses a scratch repository. It needs no hooks.

Create the repository and commit a minimal `.collab.yaml`:

```sh
mkdir demo && cd demo && git init -q -b main .
mkdir -p internal/login internal/billing
echo 'package login' > internal/login/login.go
echo 'package billing' > internal/billing/billing.go
printf 'base: main\n' > .collab.yaml
git add . && git commit -q -m "chore: initial commit"
export COLLAB_OWNER=alice
```

Start two tasks with disjoint scopes. `start` prints the worktree path on stdout and a message on stderr.

```sh
collab start fix-login --scope internal/login
collab start fix-billing --scope internal/billing --scope docs/billing.md
```

```text
/<repo>/.worktrees/fix-login
collab: started fix-login on agent/fix-login from 0e2e79de, scope internal/login
/<repo>/.worktrees/fix-billing
collab: started fix-billing on agent/fix-billing from 0e2e79de, scope internal/billing, docs/billing.md
```

A third task with an overlapping scope fails with exit 1:

```sh
collab start rework-login --scope internal/login/oauth
```

```text
collab: scope clashes with a live task: "internal/login/oauth" overlaps "internal/login" held by task "fix-login"
```

Edit and commit in each worktree, then queue it. `submit` needs a clean worktree.

```sh
(cd .worktrees/fix-login \
  && echo 'func Login() {}' >> internal/login/login.go \
  && git add internal/login/login.go && git commit -q -m "fix(login): add Login" \
  && collab submit)
(cd .worktrees/fix-billing \
  && echo 'func Bill() {}' >> internal/billing/billing.go \
  && git add internal/billing/billing.go && git commit -q -m "fix(billing): add Bill" \
  && collab submit)
collab status
```

```text
fix-login: queued at a39c205a
fix-billing: queued at 092bbc20
TASK         STATE   OWNER  AGE  BASE  SCOPE
fix-billing  queued  alice  6s   main  internal/billing, docs/billing.md
fix-login    queued  alice  9s   main  internal/login

queue:
  1. fix-login
  2. fix-billing
```

Land the queue from the base checkout, the directory where you ran `git init`:

```sh
collab land
collab status
git log --oneline
```

```text
fix-login: landed at a39c205a
fix-billing: landed at b21c9ec8
no tasks

queue: empty
b21c9ec fix(billing): add Bill
a39c205 fix(login): add Login
0e2e79d chore: initial commit
```

Your commit hashes differ. The queue order follows the order of `submit`. `fix-billing` lands at a new hash because `land` rebases it onto `fix-login`.

`land` never pushes. Run `git push` yourself when you want the commits on a remote.

To clean up, delete the `demo` directory.

## Trust model

- The `gates`, `ratchet` and `regenerate` commands in `.collab.yaml` run as shell commands (`sh -c`), as you, unsandboxed, with your environment. They run on every `collab land`, and they run the code of the task.
- The commands come from the base branch, not from the task branch. `land` reads `.collab.yaml` from the base tip with `config.LoadRef` (`internal/queue/queue.go:195`).
- Use `collab` only in repositories that you trust.
- `collab` coordinates cooperating agents. It is not a security boundary.
- A process that runs as you can move the base branch, edit `<git common dir>/collab`, change hooks, or commit with `--no-verify`.

To report a vulnerability, see [SECURITY.md](SECURITY.md).

## What is enforced where

Each row is a path that an agent can take. "Blocked at" names the first point that stops it. "Caught at landing by" names the check that finds it later. "Not covered" names what no part of `collab` stops.

| Path | Blocked at | Caught at landing by | Not covered |
|---|---|---|---|
| Edit with an editor tool that calls the hook | The editor hook denies a write outside the scope, and any write in the base checkout while tasks are live. | `submit` and the `scope` check. | An editor tool without the hook. |
| Edit through a shell command | Nothing. | `submit` refuses a task with out-of-scope paths. The `scope` check repeats it. | An edit inside your own scope is always allowed. |
| Commit | The `pre-commit` hook denies staged paths outside the scope, and every commit on the base branch while tasks are live. | `submit` and the `scope` check. | A repository without the hook installed. |
| Commit with `--no-verify` | Nothing. | In a task branch, `submit` and the `scope` check. | A commit made directly on the base branch. Landing does not audit it. A later task that removes its lines fails the `revert-guard`. |
| `git add -A` or `git commit -a` in a shared checkout | In the base checkout, the `pre-commit` hook denies the commit. A task worktree stages only its own files. | The `scope` check, for a task branch. | Without the hook, the commit on the base branch holds every uncommitted file in that checkout. |
| `git stash` | Nothing. | Nothing. | The stash list is shared by all worktrees of the clone. One agent can pop the stash of another. |
| Manual `git merge` or fast-forward onto the base | Nothing. A fast-forward runs no `pre-commit` hook. | Nothing. | The task stays `active`. `submit` then fails with "task branch has no commits of its own". Run `collab abandon <id>`. |
| A task that never submits | Nothing. | Nothing. | The claim has no timeout. The scope stays held until you run `collab abandon <id>`. `collab status` shows the age. |
| A second clone (CI, a pod, another machine) | Nothing. | Nothing. | The clone shares no state with the first one. |

Two limits apply to the whole table:

- A session that never runs `collab start` gets no protection. It works in the base checkout or in its own branch. Only the hooks reach it, and only in the base checkout.
- A separate clone shares no claims, no queue and no journal. Land from one clone only.

## Platforms and limits

- macOS and Linux only. There is no Windows build, because the code uses `flock` and process groups.
- git 2.43 or later (tested on 2.43 and 2.47).
- Each landing makes a temporary checkout of the task. The ratchet adds one checkout of the base tip. Large repositories land slowly.
- Not tested, and therefore unsupported for now: Git LFS, submodules, sparse checkout, shallow clones, case-insensitive name clashes, and a git directory on NFS (`flock`).
- The state format can change before 1.0.

## Configure a repository

Commit a `.collab.yaml` file to the base branch. A repository without the file sees no change in behaviour. Complete files to copy: [examples/collab/minimal.collab.yaml](examples/collab/minimal.collab.yaml) and [examples/collab/go.collab.yaml](examples/collab/go.collab.yaml).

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
| `check-write <path>` | Editor hook. Denies a write outside the task scope. See [docs/hooks.md](docs/hooks.md). |
| `check-commit` | Git `pre-commit` hook. Denies a commit outside the task scope. See [docs/hooks.md](docs/hooks.md). |
| `hook pre-write` | Claude Code `PreToolUse` hook. Reads the hook JSON on stdin. See [docs/hooks.md](docs/hooks.md). |
| `version` | Print the version. |

The hook commands `check-write`, `check-commit`, `hook pre-write` and `radar --quiet` fail open. On an internal error they print a one-line warning and exit 0, so a tool problem never blocks an editor or a commit. All other commands fail closed. [docs/hooks.md](docs/hooks.md) shows how to install the hooks.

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

A reformat or line-ending commit that lands in the window takes the blame for every line it touches. A later task that edits those lines fails the guard. Land format-only changes before tasks start, or pass `--supersedes <sha>:<path> --reason <text>` to `submit`.

### Ratchet

The check runs each `ratchet` command on the base tip and on the task, in two worktrees. It reports each output line that occurs more often in the task output than in the base output.

- It compares lines as a multiset. Blank lines and surrounding spaces do not count.
- It drops the line number and the column number that follow a file name with an extension, so an edit above a finding does not make it new.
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

The ratchet compares output lines as a multiset and ignores positions after a file name. A line that occurs more often in the task output than in the base output fails the landing. Lines that exist on the base do not fail.

Tested with `dupl` in a scratch repository: a task that copied a function into a new file was rejected with `a.go: duplicate of b.go` and `b.go: duplicate of a.go`. The threshold `-t 30` is an example. Tune it for your code.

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
