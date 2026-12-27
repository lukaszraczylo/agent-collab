# collab

`collab` lets several coding agents work in one git clone without breaking each other's work. Each task claims path prefixes and works in its own worktree on the branch `agent/<id>`. A serial merge queue lands the queued tasks on the base branch, one at a time.

Parallel agents fail in four ways: one agent reverts work that another landed, two agents edit the same files and conflict, a task leaves stray files and branches behind, and two clean merges together break the build. `collab` answers with four layers:

1. Scope claims: `start` refuses a scope that overlaps a live task. The test ignores case, because a case-insensitive file system stores `Pkg` and `pkg` in one directory.
2. Radar: `radar` lists live tasks that touch the same files, and tasks that fell behind the base.
3. Serial queue: `land` rebases and checks one task at a time.
4. Landing checks: scope, conflict markers, reverted lines, a ratchet, and your gate commands run on the rebased tree.

`collab` acts only in a repository that has a `.collab.yaml` file. See [Trust model](#trust-model) before you enable it.

Platforms: macOS and Linux only. The code uses `flock`, and the releases build for `darwin` and `linux` (`amd64` and `arm64`).

## Contents

- [Install](#install)
- [Quickstart: your first two parallel tasks](#quickstart-your-first-two-parallel-tasks)
- [Sessions on several accounts](#sessions-on-several-accounts)
- [Trust model](#trust-model)
- [What is enforced where](#what-is-enforced-where)
- [Platforms and limits](#platforms-and-limits)
- [Configure a repository](#configure-a-repository)
- [Verify ahead](#verify-ahead)
- [Protected paths](#protected-paths)
- [Run a task](#run-a-task)
- [Separate clones](#separate-clones)
- [Commands](#commands)
- [Exit codes](#exit-codes)
- [Reading `collab doctor`](#reading-collab-doctor)
- [What each landing check catches](#what-each-landing-check-catches)
- [Landing outcomes](#landing-outcomes)
- [Recovery](#recovery)
- [Where state lives](#where-state-lives)
- [Journal events and fields](#journal-events-and-fields)
- [Operations](#operations)
- [Telemetry](#telemetry)
- [Upgrading to 0.20](#upgrading-to-020)
- [Hooks](docs/hooks.md)
- [Architecture](docs/ARCHITECTURE.md)
- [Contributing](CONTRIBUTING.md)
- [Security](SECURITY.md)

## Install

Requirements: macOS or Linux, and git 2.43 or later (tested on 2.43 and 2.47; older versions reject an option that the landing checks need). Go is needed only for a source build.

On an older git, every command stops with `collab: git <x.y> found; collab needs git 2.43 or later`. The exceptions are the hook commands, `version`, `help` and `doctor`. `collab doctor` reports the problem as a `git-version` finding.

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
collab <command> --help
```

`collab <command> --help` prints the synopsis, the flags and the exit codes of one command.

The optional editor and git hooks are in [docs/hooks.md](docs/hooks.md).

The optional session hooks connect Claude Code sessions in one clone. See [Sessions on several accounts](#sessions-on-several-accounts).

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

Edit and commit in each worktree, then queue it. `submit` needs a clean worktree with the task branch checked out.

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

## Sessions on several accounts

Claude Code sessions in one clone can work together, also when each session uses a different account. The sessions must run on one machine, as one operating system user. This feature is optional and off by default.

| Part | What it does |
|---|---|
| Peers | Each session sees the names and `uds:` addresses of the other sessions. |
| Messages | Sessions send messages with `SendMessage`, a Claude Code tool. `collab` stores and sends no message. |
| Claims | Each session sees the paths that live tasks hold. |
| Handoff | A session offers an independent part of its work to an idle session. This part needs a second opt-in. |
| Spawn | `collab` opens a session when no peer is idle, and moves work when an account runs out. This part needs a third opt-in. |

The session hooks put a handoff rule into the context of the session. The model then decides whether to run `collab handoff`.

### Set up

You need `collab` on your `PATH` and Claude Code 2.1.224 or later.

1. Commit `.collab.yaml` on the base branch.
2. For each account, add the hooks from [`examples/hooks/claude-settings.json`](examples/hooks/claude-settings.json) to its `settings.json`.
3. In the clone, add the configuration directory of each account to both keys:

   ```sh
   git config --add collab.peers "$HOME/.claude"
   git config --add collab.peers "$HOME/.claude-two"
   git config --add collab.handoff "$HOME/.claude"
   git config --add collab.handoff "$HOME/.claude-two"
   ```

4. Start all sessions in the same [permission mode class](docs/hooks.md#use-one-permission-mode-class). If a session is already open, restart it.
5. In each account, accept the Claude Code trust dialog for the folder.

Use the value of `CLAUDE_CONFIG_DIR` in step 3, or `$HOME/.claude` when that variable is empty. For peers without handoff, omit the `collab.handoff` lines.

### Example

1. Open one session in the clone with `claude`.
2. Open a second one with `CLAUDE_CONFIG_DIR="$HOME/.claude-two" claude`.
3. Wait one minute, so that the second session counts as idle.
4. Ask the first session to change `internal/login` and `internal/billing`.

The first session can then keep one part and offer the other:

```sh
collab start billing --scope internal/billing --owner claude-1a2b
echo 'Add Login to internal/login.' | collab handoff login --scope internal/login --brief -
```

`collab handoff` prints the address of the receiver and the message to send:

```text
receiver: claude-two-3c4d
address: uds:<socket path>
send it this message:
collab handoff offer login: run "collab handoff accept login"
start your own task before you edit: the base checkout refuses edits while tasks are live
```

The first session sends that message with `SendMessage`. The second session then does these steps:

1. It runs `collab handoff accept login`.
2. It commits its work in the printed worktree.
3. It runs `collab submit`.
4. It tells the first session.

Then run `collab land` from the base checkout.

### Commands

| Command | Effect |
|---|---|
| `collab peers` | List the sessions and their states. |
| `collab peers away` | Stop new offers to this session. |
| `collab peers back` | Permit offers to this session again. |
| `collab handoff <id> --scope <prefix> [--brief <file\|->]` | Offer a new task to an idle session. |
| `collab handoff <id> [--brief <file\|->]` | Offer a task that you hold, so that the other session carries it on. |
| `collab handoff accept <id>` | Take an offer. |
| `collab handoff decline <id>` | Refuse an offer. A new task is released, and a carried task goes back to its sender. |

If you run `collab abandon` on a handed-off task, send the printed stop message to the receiver.

Run `away`, `back` and `handoff` inside a session. [Session handoff](docs/hooks.md#session-handoff) describes the time limits, the states and the release of a task.

### Open sessions automatically

Add each account to `collab.spawn` to let `collab` open sessions in tmux or Rex:

```sh
git config --add collab.spawn "$HOME/.claude"
git config --add collab.spawn "$HOME/.claude-two"
```

A new session copies `--dangerously-skip-permissions` from its caller, so it then runs tools without permission prompts. A spawned session closes 120 seconds after its work ends. [Session spawn](docs/hooks.md#session-spawn) lists what is copied, the close rules and the limits.

### Turn it off

To stop handoff only, remove its key for every account. `collab` then refuses `handoff` and `handoff accept`:

```sh
git config --unset-all collab.handoff
```

To stop the whole feature, do these steps:

1. Run `git config --unset-all collab.handoff`.
2. Run `git config --unset-all collab.peers`.
3. Restart the open sessions.
4. Optional: remove the session hooks from each `settings.json`.

### Limits

- **Claude Code only.** Other agents get no peer list and no handoff. The claims still apply to them.
- **A model can ignore the handoff rule.** Ask the session to offer the work if it does not.
- **Each account must trust the folder.** An interactive session runs [no hooks before that](https://code.claude.com/docs/en/hooks#workspace-trust).
- **Data crosses accounts.** A message or a brief can carry repository content from one account to another.
- **This is not a security boundary.** A process that runs as you can forge a session record or an offer.

[Session peers](docs/hooks.md#session-peers) and [Session handoff](docs/hooks.md#session-handoff) have the details.

## Trust model

- The `gates`, `ratchet` and `regenerate` commands in `.collab.yaml` run as shell commands (`sh -c`), as you, unsandboxed, with your environment. They run on every `collab land`, and they run the code of the task.
- The commands come from the base branch, not from the task branch. `land` reads `.collab.yaml` from the base tip with `config.LoadRef` (`internal/queue/queue.go:195`).
- Use `collab` only in repositories that you trust.
- `collab` coordinates cooperating agents. It is not a security boundary.
- With [session peers](docs/hooks.md#session-peers), messages can carry repository content between accounts. The session records are not a security boundary.
- A process that runs as you can move the base branch, edit `<git common dir>/collab`, change hooks, or commit with `--no-verify`.

To report a vulnerability, see [SECURITY.md](SECURITY.md).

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
| A worktree made outside `collab start` (agent with worktree isolation, `git worktree add`) | The Claude Code worktree hook denies it in an enabled repository, with or without live tasks. | Nothing, until you run `collab adopt <id> --branch <ref> --scope <prefix>`. Then the branch gets the scope check, the checks and the queue. See [Adopt a branch](#adopt-a-branch). | A session without the hook, a detached worktree, and a command hidden in `bash -c`, a script, or a variable whose value the command line does not show. A manual merge of that branch is the "Manual `git merge`" row. |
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
- Gates have no time limit unless you set `gate_timeout`.
- A green record lives 7 days. `land` deletes older records when it starts. See [Reuse green records](#reuse-green-records).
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
gate_timeout: 45m               # time limit for each gate; 0 or absent means no limit
artifacts: ["build/reports"]    # paths that a rejected task keeps from its landing tree
strict: true                    # base checkout is integration-only even with no live task; default false
reuse_green: shadow             # off, shadow or on; default off
require_green: true             # submit needs a green record; default false
protect: ["deploy/"]            # paths that a task changes only with approval; default none
verify_ahead: off               # off or auto; default off
log_retention: 50               # newest gate logs and rejected directories to keep; 0 keeps all
intake:                         # rules for `collab intake --adopt`
  - pattern: "agent/*"
    scope: ["internal/login"]
    max: 5
```

Every key is optional. This table lists each key with its default:

| Key | Type | Default | Meaning |
|---|---|---|---|
| `base` | string | `main` | Branch that tasks land on. |
| `gates` | list of commands | none | Commands that must pass on the rebased tree. |
| `shared` | list of paths | none | Paths that several scopes can touch. |
| `generated` | list of `path` and `regenerate` | none | Paths that a command rewrites. Both keys are required in each entry. |
| `ratchet` | list of commands | none | Commands whose output must not grow. |
| `keep` | list of paths | none | Prefixes whose ignored files survive worktree removal. |
| `artifacts` | list of paths | none | Paths that a rejected task keeps from its landing tree. |
| `protect` | list of paths | none | Paths that need task approval. `.collab.yaml` is always protected. See [Protected paths](#protected-paths). |
| `gate_timeout` | duration | `0` (no limit) | Time limit for each gate. A negative value is an error. |
| `strict` | boolean | `false` | Base checkout is integration-only with no live task. |
| `reuse_green` | `off`, `shadow` or `on` | `off` | Whether `land` can skip gates. See [Reuse green records](#reuse-green-records). |
| `require_green` | boolean | `false` | `submit` needs a green record. |
| `verify_ahead` | `off` or `auto` | `off` | See [Verify ahead](#verify-ahead). |
| `verify_ahead_max_load` | number, 0 or more | `0` (the number of CPUs) | See [Verify ahead](#verify-ahead). |
| `log_retention` | integer, 0 or more | `0` (keep all) | Number of newest gate logs and `rejected/` directories to keep. |
| `intake` | list of rules | none | Each rule has `pattern`, `scope` and `max`. See [Separate clones](#separate-clones). |

A `protect`, `keep`, `artifacts` or `shared` path, and each `generated` path, must be a valid repository-relative path. A value of the wrong type or an out-of-range value is a parse error that names the key.

An unknown key is a warning, not an error. The rest of the file still applies, so an older binary reads a newer file. The warning reads `.collab.yaml: line <n>: unknown key "<key>" is ignored`. `collab status` prints it at the top of its output, and in `config_warnings` of `--json`. The hooks print it on stderr. `collab doctor` reports it as `config-warning`. A syntax, type or value error is not a warning. The hooks deny on it. See [docs/hooks.md](docs/hooks.md#a-broken-collabyaml).

`start` fixes the base branch for the task and records it. All live tasks share one base. While any task is live, `start` uses that base. Otherwise it reads `base` from the `.collab.yaml` in the checkout where you run it. The base branch must exist locally, must not be an `agent/` branch, and its own `.collab.yaml` must name it as `base`. `submit`, `sync` and the hooks read the config from the recorded base branch. They never read the copy in a task worktree, so a task cannot widen its own scope.

`strict: true` makes the base checkout integration-only at all times. Without it, the hooks deny writes and commits in the base checkout only while a task is live. In strict mode they deny them with no task live, too. The hooks read `strict` from the committed `.collab.yaml` on the base branch. An uncommitted edit of the file in the working tree does not turn it off. The value must be `true` or `false`.

In a strict repository, a write in the base checkout is denied with this text:

```text
write to internal/login/login.go denied: this repository runs in strict mode: the base checkout (main) is integration-only; start work with `collab start <id> --scope <prefix>` and use the task worktree
```

When `land` removes the worktree of a landed task, it moves the ignored files under the `keep` prefixes to `<git common dir>/collab/kept/<id>/`. `land` does not remove a worktree whose `HEAD` is at a commit that did not land. It keeps the worktree and the task branch and records a note.

`gate_timeout` limits the run time of each gate. The value is a duration such as `45m` or `90s`. A value of `0`, or no key, sets no limit. A negative value is an error. When a gate runs longer, `land` stops it and rejects the task with the detail `gate timed out after <limit>: <gate>`. The run then continues with the next task. The limit applies to the `gates` list only.

`artifacts` lists paths, relative to the repository root, that a rejected task keeps. When `land` rejects a task, it moves each listed path that exists from the landing tree to `<git common dir>/collab/rejected/<id>/`. It copies the gate log there as `gate.log`. The `rejected` journal entry names the directory in its `artifacts` field. The next landing of the same task deletes the directory first. `land` resolves symlinks before it moves a path. It skips a path when a symlink in its parent directories leads out of the landing tree, and it adds a note to the `rejected` detail. A listed path that is itself a symlink moves as a link. `land` never moves or deletes the target of the link.

### Reuse green records

A green record is proof that the gates passed on one tree. `collab verify` writes one, and `land` writes one after the gates pass when `reuse_green` is `shadow` or `on`. The record is a file in `<git common dir>/collab/green/`. Its name holds three values:

- The git tree of the head that the gates ran on.
- The tip of the base branch that the head was built on.
- A hash of the `gates` list. The hash covers the command text only.

`reuse_green` has three values. The default is `off`.

| Value | Effect on `land` |
|---|---|
| `off` | `land` neither reads nor writes records. |
| `shadow` | `land` runs the gates. It journals `would_reuse` as `true` or `false` on the `landed` entry, or on the `rejected` entry if a gate fails. |
| `on` | `land` skips the gates when a record has the same tree, base tip and gate hash. It prints `collab: <id>: gates reused (green record <tree>)` on stderr and journals `gates` set to `reused` on the `landed` entry. |

The checks (scope, conflict markers, revert guard, ratchet) always run. Only the gates can be skipped. With no `gates`, `land` reads no record.

A record matches only when all three values match. If another task lands first, the base tip moves, and the gates run again. A task that changes the tree also gets a new key. Reuse is therefore safe only for a gate whose result depends on the tree and nothing else.

A gate that reads state outside the tree is not safe to reuse. That state includes the network, the clock, untracked files and caches. A record says that the gate passed once. It does not say that the gate would pass again. Set `reuse_green: shadow` first. Read the `would_reuse` values in the journal and the outcomes of the landings. Move to `on` when you trust the gates.

`require_green: true` makes `submit` refuse a task whose head has no record for the current tip of the base branch. The error is `no green record for this head: require_green is set and agent/<id> has no record on <base>; run collab sync, then collab verify`. `require_green` works with any `reuse_green` value.

`collab verify` writes a record before you submit. See [Verify a task](#verify-a-task).

Every gate sees these environment variables:

| Variable | Value |
|---|---|
| `COLLAB_PHASE` | `land` for `collab land`, `verify` for `collab verify`, `verify-ahead` for `collab verify --ahead`. |
| `COLLAB_TASK` | The task id. |
| `COLLAB_BASE_TIP` | The base tip that the head is built on. For `verify --ahead`, the head of the landing in progress. |
| `COLLAB_HEAD` | The commit that the gates run on. |

## Verify ahead

The `verify_ahead` key accepts `off` and `auto`, and the default is `off`. With `auto`, `land` starts one background `collab verify --ahead` run for the next queued task when a landing reaches its gates (see [Verify a task](#verify-a-task) for the manual command).

- The run checks task B against the head of task A, the landing in progress, in its own `_ahead-<id>` tree. Its gates get `COLLAB_PHASE=verify`, so a gate wrapper does not give it merge-lane resources.
- It only writes a green record. The record is used when B lands on exactly that head and `reuse_green` is `on`. With `reuse_green: shadow`, `would_reuse` and `would_reuse_why` in the journal show what the run would save.
- When A lands, B waits for the run before its own gates, for at most `gate_timeout` when that is set. When A is rejected, conflicts or bounces, the run is cancelled and its tree is removed. The run is also cancelled when `land` exits.
- Only one run is live per `land` process. No run starts when the 1-minute load average is at or above `verify_ahead_max_load` (`0`: the number of CPUs), or when the load is unknown.
- The journal records `ahead-started` (`behind`: the task ahead), `ahead-finished` (`result`: `green`, `red` or `cancelled`; `duration_s`) and `ahead-skipped` (`reason`: `load`, `busy`, `no-next`, `has-record`, `no-gates` or `reuse-off`).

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

5. Queue the task. The worktree must be clean.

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

### Adopt a branch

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

To take a queued task out of the queue, run `collab unsubmit <id>`. The task becomes `active` again. Submit it again to queue it at the back. `unsubmit` works while a `land` run works. Only the task that `land` is landing at that moment is refused. `collab sync` also refuses a queued task, because a rebase moves the branch and `land` bounces a task whose branch moved.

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

To release a task without landing it, run `collab abandon <id>`. The worktree and branch stay until you remove them. `collab doctor` prints the command for each leftover and never runs it.

To release a task and remove its worktree and branch in one step, run `collab abandon --remove <id>`. The command refuses uncommitted changes and commits that are not on the base branch. It also refuses when the worktree holds ignored files that no `keep` prefix covers. It prints up to 20 of them and the number that remain. Add `--discard` to drop all of these. `--discard` needs `--remove`. The command makes every check before it changes anything. Then it moves the ignored files under the `keep` prefixes to `<git common dir>/collab/kept/<id>/`, removes the worktree, and deletes the branch.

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

## Commands

| Command | Purpose |
|---|---|
| `start <id> --scope <prefix>... [--owner <name>] [--allow-protected]` | Claim a scope and create the worktree. The owner defaults to `$COLLAB_OWNER`, then the label of a recorded session, then `$USER`. `--allow-protected` approves changes to [protected paths](#protected-paths). |
| `adopt <id> --branch <ref> --scope <prefix>... [--owner <name>] [--fetch <remote>] [--propose]` | Register a branch made outside `start` as a task. It prints the worktree path. `--fetch` fetches `--branch` from a remote first. `--propose`, or `--scope propose`, prints a candidate scope and adopts nothing. See [Adopt a branch](#adopt-a-branch) and [Separate clones](#separate-clones). |
| `intake [--remote <name>] [--pattern <glob>] [--adopt] [--owner <name>]` | List remote branches with a proposed scope and clashes. `--adopt` adopts the branches that an `intake` rule covers. The default remote is `origin`. See [Separate clones](#separate-clones). |
| `submit [<id>] [--supersedes <sha>:<path>... --reason <text>]` | Queue the task. `--reason` is required with `--supersedes`. With `require_green`, it needs a green record. A path outside the scope is refused with the command that fixes it, `collab scope add <id> <prefix>`, or a revert of the path. |
| `sync [<id>]` | Rebase onto the base branch. It refuses a queued task. Run `unsubmit` first. It also refuses a worktree that does not have the task branch checked out, and a merge commit that holds changes of its own, because a rebase drops them. After a clean rebase it prints `gate result is stale: run collab verify (or your gate) before collab submit`. |
| `retry [<id>]` | Run `sync`, `verify` and `submit` in order for a task that came back `rejected` or in `conflict`. It stops at the first step that fails, and never submits a head that failed `verify`. |
| `scope add\|rm <id> <prefix>... [--allow-protected]` | Widen or narrow the scope of a task that is not queued. `scope add <id> --allow-protected` alone approves protected paths, also for a queued task. See [Run a task](#run-a-task) and [Protected paths](#protected-paths). |
| `queue move <id> first\|last\|after <other-id>` | Change the place of a queued task by rewriting its queue time. It takes effect during a `land` run. It refuses the task that is landing and a task that is not queued. |
| `verify [--ahead] [<id>]` | Run the checks and gates in the task worktree and write a green record. `--ahead` builds on the landing in progress. See [Verify a task](#verify-a-task). |
| `unsubmit <id>` | Take a queued task out of the queue. It works during a `land` run, except for the task that is landing. |
| `abandon [--remove [--discard]] <id>` | Release the scope of a task. `--remove` also deletes the worktree and branch. `--discard` drops uncommitted changes and unlanded commits. A queued task cannot be abandoned while `land` runs. Run the command again when it finishes. |
| `land [--wait] [<id>...]` | Land every queued task, or only the named tasks in the order given. A task that is unknown, repeated or not queued is an error before any landing. |
| `status [--json] [--all]` | List live tasks with their base branch, and the queue. `--all` adds landed and abandoned tasks. It shows the landing in progress, the config warnings, the tasks with approval for protected paths, and the waived revert-guard findings. It ends with a line when commits reached the base outside `land`. `--json` adds them as `unjournalled_commits`. |
| `radar [--quiet]` | List conflicts between live tasks, and tasks that fell behind. |
| `statusline` | Print one line about the repository, for the Claude Code status line. See [Status line](#status-line). |
| `statusline install [--global] [--force]` | Add the status line to the Claude Code settings of the repository, or of the account. See [Status line](#status-line). |
| `doctor` | List leftovers and problems, with the command that clears each. It removes nothing. See [Reading `collab doctor`](#reading-collab-doctor). |
| `check-write <path>` | Editor hook. Denies a write outside the task scope. See [docs/hooks.md](docs/hooks.md). |
| `check-commit [--merge]` | Git `pre-commit` hook. Denies a commit outside the task scope, and a commit from a session that the task moved away from. With `--merge`, the git `pre-merge-commit` hook: denies a merge commit on the base branch. See [docs/hooks.md](docs/hooks.md). |
| `peers [away\|back]` | List the sessions of the repository and their states. `away` and `back` stop and allow handoffs to the calling session. See [Session states](docs/hooks.md#session-states). |
| `handoff <id> [--scope <prefix>] [--brief <file\|->]` | Create a task and offer it to an idle session. Without `--scope`, offer a task that you hold. `handoff accept <id>` and `handoff decline <id>` answer an offer. See [Session handoff](docs/hooks.md#session-handoff). |
| `spawn <config dir>` | Open a session of another account in a new pane. See [Session spawn](docs/hooks.md#session-spawn). |
| `retire --session <id>` | End a finished spawned session. The stop hook starts it. |
| `hook pre-write` | Claude Code `PreToolUse` hook for Edit and Write. Denies a write outside the task scope. Reads the hook JSON on stdin. See [docs/hooks.md](docs/hooks.md). |
| `hook pre-worktree` | Claude Code `PreToolUse` hook for Agent, Bash and EnterWorktree. Denies a worktree made outside `collab start` in an enabled repository. See [docs/hooks.md](docs/hooks.md). |
| `hook session-start\|prompt\|stop\|session-end\|stop-failure` | Claude Code session hooks. They keep the session record and list the other sessions. They never deny. See [Session peers](docs/hooks.md#session-peers). |
| `version` | Print the version. |
| `<command> --help` | Print the synopsis, flags and exit codes of one command. |

The hook commands `check-write`, `check-commit`, `hook pre-write`, `hook pre-worktree`, the session hooks and `radar --quiet` fail open on an internal error. They print a one-line warning and exit 0, so a tool problem never blocks an editor or a commit. One exception exists: a `.collab.yaml` on the base tip that does not parse makes the guard hooks deny. Set `COLLAB_HOOK_FAIL_OPEN=1` to switch that denial off. See [docs/hooks.md](docs/hooks.md#a-broken-collabyaml). All other commands fail closed. [docs/hooks.md](docs/hooks.md) shows how to install the hooks.

### Status line

`collab statusline` shows the state of the repository in the Claude Code status line, for example `collab: 1 rejected | landing fix-login gates 3m | queue 2 | 3 tasks | sessions 2 busy 1 idle`. It shows only non-zero parts. It fits the terminal width minus 4 columns and drops the last parts first. It changes nothing. Outside a `collab` repository, it prints nothing.

To install it, run `collab statusline install`. It writes `.claude/settings.local.json` of the main checkout. With `--global`, it writes `settings.json` of `CLAUDE_CONFIG_DIR`, else `$HOME/.claude`, for all repositories. It keeps the other keys, and another status line stays unless you pass `--force`. It adds this key:

```json
"statusLine": {
  "type": "command",
  "command": "collab statusline",
  "refreshInterval": 5
}
```

The `refreshInterval` value is in seconds. It updates the line while the session is idle. If you set `padding`, the line can wrap on a narrow terminal.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | Success. |
| 1 | Error. The message on stderr starts with `collab: `. |
| 2 | A hook check denied the change. |
| 3 | `land` conflicted, rejected, bounced or held a task, `sync` or `retry` has conflicts, `intake --adopt` refused a branch, `verify` found a failed check, a failed gate or a conflict, `retry` stopped at a failed `verify`, or `doctor` has findings. |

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
| `hook-inactive` | The `pre-commit` hook file is missing, not executable, or does not contain `collab check-commit`. See [docs/hooks.md](docs/hooks.md#check-that-the-hook-is-active). | `see docs/hooks.md` |
| `config-warning` | `.collab.yaml` on the base branch holds a key that this `collab` does not know. | `fix or remove the key in .collab.yaml on the base branch` |
| `land-leftover` | A directory under the landing root is left by a landing or a verify run, or a directory under the old root `<git common dir>/collab/land/`. A tree that a live collab process holds is not reported. See [Where state lives](#where-state-lives). | `rm -rf '<dir>' '<dir>.lock' && git worktree prune` |
| `ratchet-leftover` | A directory named `_ratchet-*` under the landing root is left by a ratchet run, or a directory under `<git common dir>/collab/ratchet/` other than `cache`. | `rm -rf '<dir>' '<dir>.lock' && git worktree prune` |
| `ratchet-cache` | The ratchet cache holds more than 50 files. | `rm -rf '<dir>'` |
| `idle-task` | A live task has no commit and is older than 24 hours. | `collab abandon <id>` |

`doctor` finds the `pre-commit` hook with `git rev-parse --git-path hooks/pre-commit`, so it honours `core.hooksPath`. It checks the hook only when the base branch holds a `.collab.yaml`. If a task file is unreadable, `doctor` can also report that task's branch and worktree as `orphan-branch` and `orphan-worktree`. Repair the file first.

## What each landing check catches

`land` rebases each task onto the base tip in a temporary worktree. It then runs these checks in order. A failed check sets the task to `rejected` and leaves the base unchanged.

Before it runs the gates, `land` refuses a base checkout that has tracked changes. It stops with exit 1 and moves nothing. See [The base checkout is dirty](#the-base-checkout-is-dirty).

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

The ratchet compares output lines as a multiset and ignores positions after a file name. A line that occurs more often in the task output than in the base output fails the landing. Lines that exist on the base do not fail.

Tested with `dupl` in a scratch repository: a task that copied a function into a new file was rejected with `a.go: duplicate of b.go` and `b.go: duplicate of a.go`. The threshold `-t 30` is an example. Tune it for your code.

### Queue behaviour

- A regenerate command, a check, or a gate that moves `HEAD` or leaves tracked files changed rejects the task. Untracked files do not count. A regenerate command can change files under its own `path`. `land` commits them as `chore: regenerate <path>`.
- With `reuse_green: on`, `land` skips the gates of a task that has a green record with the same tree, base tip and gate list. The checks still run.
- A check that cannot run rejects that one task. `land` continues with the next task. A cancelled run stops `land`.
- A gate that exceeds `gate_timeout` rejects that one task with the detail `gate timed out after <limit>: <gate>`. `land` continues with the next task.
- If a land run stops with an error, or an interrupt (SIGINT, SIGTERM or SIGHUP) cancels it, `land` writes a `land-failed` journal entry. The `task` field names the task in progress. The `detail` field holds the error text.
- If the task branch moves after `submit`, `land` bounces the task. The task returns to `active`. For a moved tip, the detail reads `branch tip moved <old>..<new> after submit; run collab sync, re-run the gate, then collab submit`. The `bounced` journal entry holds the `old_tip`, the `new_tip` and a `cause`, and the new tip again in `tip`. If the branch moves while `land` runs, the landing stands. `land` keeps the worktree and the branch and records a note in the task detail.
- The task worktree can have a detached `HEAD` or another branch checked out. If that `HEAD` is at a commit that did not land, `land` keeps the worktree and the task branch and records a note with the commit.
- After a landing, `land` moves the ignored files that a `keep` prefix covers to `<git common dir>/collab/kept/<id>/`. It records the directory in the `kept` field of the `landed` journal event. If the move fails, `land` keeps the worktree and the branch.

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
| `timeout` | A gate ran longer than `gate_timeout`. |
| `test` | A gate or a regenerate command exited with a non-zero code. |
| `check` | A check failed (scope, conflict markers, revert guard or ratchet), a command changed the tree, or a precondition of the task failed. |
| `infra` | A check could not run. |

A `bounced` line has a `cause: <cause>` line. The cause is `commit` when the new tip descends from the submitted commit, `rewrite` when it does not, and `dirty` when the worktree has uncommitted changes.

The `timing:` line lists the phases that `land` measured, for example `timing: lock 0.0s, rebase 1.0s, gates 0.0s, merge 4.4s`. The same values go to the journal as `lock_wait_s`, `rebase_s`, `gate_s` and `merge_s`.

## Recovery

Each entry gives the symptom, how to confirm it, and what to do. "Covered by test" means a Go test proves the behaviour. I could not provoke the case in a scratch repository without killing a process.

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

- Symptom: `collab land` exits 1. I reproduced it with `commit.gpgsign` set and a signing program that fails.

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

- Symptom: `collab status` prints a warning and leaves the task out. `collab land`, `collab start` and `collab submit` stop.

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
- Confirm: `collab status` shows the state. See [What each landing check catches](#what-each-landing-check-catches).
- Action: run `collab sync`, fix the files, and run `collab submit` again. If you merged the base branch into the task branch and resolved it, `collab sync` refuses that merge commit and prints the remedy. See [Run a task](#run-a-task) and [Revert guard](#revert-guard).

## Where state lives

State lives under `<git common dir>/collab/`. Every worktree of the clone shares it, and git does not track it.

- `tasks/<id>.json` holds one record per task. The `version` field holds the record format version.
- `peers/<session id>.json` holds one record per Claude Code session that uses [session peers](docs/hooks.md#session-peers).
- `spawns/<token>.json` follows one [spawned session](docs/hooks.md#session-spawn).
- `offers/<task id>.json` holds one [handoff](docs/hooks.md#session-handoff) offer, with its brief. The file mode is 0600.
- `journal.jsonl` holds one JSON line per event. Each line has the keys `time`, `event`, `task`, `v` (the format version) and `fields`. See [Journal events and fields](#journal-events-and-fields).
- `registry.lock` and `land.lock` serialise writers and landings. Each file holds the pid of the process that holds the lock.
- `ratchet/` holds the ratchet cache. Ratchet runs made by an older `collab` can leave directories there.
- `landing.json` marks the landing in progress. It holds the task, the phase, the start time, the pid of the `land` process, and the `head` that the task will land at. The `head` appears after the rebase and the regeneration. `collab verify --ahead` reads that head. `land` removes it when the task settles.
- `green/` holds the green records, one file for each key. `land` deletes records older than 7 days.
- `logs/<id>.log` holds the gate output of the last landing of the task.
- `rejected/<id>/` holds the `artifacts` of a rejected task and a copy of its gate log.

When `log_retention` is above 0, `land` trims `logs/` and `rejected/` to the newest `log_retention` entries by modification time at the end of a run. It keeps the entries of every queued task and of the task that lands.
- `kept/<id>/` holds the ignored files that `keep` saved.

The temporary landing worktrees and the ratchet base trees live outside the git directory, in the landing root. Tools refuse a path with a `.git` segment, so the root sits beside the task worktrees:

- In a normal clone, the landing root is `<repo>/.worktrees/.land/`.
- In a bare layout, the landing root is `<git common dir>/trees/.land/`.

A landing worktree is `<landing root>/<id>`. A `collab verify` worktree is `<landing root>/_verify-<id>`, and a `collab verify --ahead` worktree is `<landing root>/_ahead-<id>`. A ratchet base tree is `<landing root>/_ratchet-<sha>-<suffix>`. `collab doctor` scans the landing root, the old root `<git common dir>/collab/land/` and `<git common dir>/collab/ratchet/`.

The process that uses a tree holds a lock on the file `<tree>.lock` beside it. The lock ends with the process, also after a crash. `collab doctor` does not report a tree whose lock a live process holds, so a landing in progress never shows as a leftover.

`collab status` reads `landing.json`. While a run works, it prints a line after the task table, and it shows the state `landing` for the task in progress:

```text
landing: <id>, <phase>, <elapsed>
```

The phase is `rebase`, `checks`, `gates` or `fast-forward`. If the process in the `pid` field no longer runs, `status` prints this line instead, and it does not change the task state:

```text
stale landing marker: <id>, <phase>, <elapsed> ago; no land run holds it
```

With `--json`, the output holds a `landing` object with the keys `task`, `phase`, `elapsed_seconds` and, for a stale marker, `stale`.

`land` writes a `landing-intent` entry before it fast-forwards the base. The entry carries the submitted commit (`sha`), the new `head` and `base_before`. `collab doctor` and the next `land` use it to find an interrupted landing. A `landed` entry has `recovered` set to `true` when it finished such a landing.

The record format can change before 1.0. A binary that finds a record with a newer `version` stops with `record written by a newer collab; upgrade collab`.

`land` never pushes.

## Journal events and fields

The journal is `<git common dir>/collab/journal.jsonl`. A line looks like this:

```text
{"time":"2026-12-13T03:50:16.527843Z","fields":{"base_after":"4b7cc049...","base_before":"34e45220...","gate_s":"0.0","head":"4b7cc049...","lock_wait_s":"0.0","merge_s":"4.4","rebase_s":"1.0"},"event":"landed","task":"t1","v":1}
```

Every value in `fields` is a string. Durations are seconds with one decimal place. The `landing-intent` and `landed` entries are flushed to disk when `collab` writes them, because recovery reads them.

| Event | Written by | Fields |
|---|---|---|
| `started` | `start` | `base_sha`, `scope` |
| `adopted` | `adopt` | `ref`, `sha`, `base_sha`, `scope` |
| `intake-adopted` | `intake --adopt` | `remote`, `branch`, `sha` |
| `submitted` | `submit` | `sha` |
| `unsubmitted` | `unsubmit` | none |
| `scope-changed` | `scope add`, `scope rm` | `added`, `removed`, `scope` |
| `protect-approved` | `start --allow-protected`, `scope add --allow-protected` | `owner` |
| `queue-moved` | `queue move` | `position`, `from`, `to` |
| `abandoned` | `abandon`, and a handoff release | none |
| `handoff-withdrawn` | `abandon` of a handed-off task by another caller | `from`, `from_session`, `to`, `to_session`, `scope` |
| `handoff-offered`, `handoff-accepted` | `handoff`, `handoff accept` | `from`, `from_session`, `to`, `to_session`, `scope` |
| `spawned` | `handoff` and `spawn` when they open a session, and each takeover | none |
| `spawn-bound` | The `session-start` hook of a spawned session | `from`, `from_session`, `to`, `to_session`, `scope` |
| `task-moved` | The `stop-failure` hook | `from`, `from_session`, `to`, `to_session`, `scope` |
| `account-failed` | The `stop-failure` hook | `account` |
| `handoff-declined`, `handoff-expired`, `handoff-lost` | `handoff decline`, and each command or hook that releases an offer | `from`, `from_session`, `to`, `to_session`, `scope` |
| `verified` | `verify` | `head`, `base_tip`, `phase` |
| `landing-started` | `land` | `sha` |
| `landing-intent` | `land`, before the fast-forward | `sha`, `head`, `base_before` |
| `landed` | `land` | See below. |
| `conflict` | `land` | `files` |
| `rejected` | `land` | See below. |
| `bounced` | `land` | `reason`, `tip`, `old_tip`, `new_tip`, `cause` |
| `waived` | `land` | `check`, `path`, `commit`, `reason` |
| `protected-held` | `land` | `paths` |
| `base-blocked` | `land` | `paths` |
| `protected-landed` | `land` | `paths` |
| `land-failed` | `land` | `detail` |
| `recovery-warning` | `land` | `detail` |

Fields of `landed`:

| Field | Meaning |
|---|---|
| `base_before`, `base_after`, `head` | The base tip before the landing, and the new base tip, which equals `head`. |
| `lock_wait_s`, `rebase_s`, `gate_s`, `merge_s` | Seconds spent on each phase. A field is absent when `land` did not measure the phase. |
| `gates` | `reused` when a green record replaced the gates. |
| `would_reuse` | `true` or `false` in `shadow` mode. |
| `would_reuse_why` | Why no record matched: `no-record`, `base-moved` or `gates-changed`. |
| `green_write_failed` | The error of a green record that `land` could not write. The landing went on. |
| `base_mismatch` | `<stored>..<computed>` when the base that the task recorded differs from the merge base of its branch. The revert guard uses the older of the two, so its window only widens. |
| `kept` | The directory that holds the ignored files that `keep` saved. |
| `recovered` | `true` when the entry finished an interrupted landing. |
| `overrode` | The state and submitted commit that the task record held when the landing finished, if they differ from the submission that landed. |
| `reason` | Set when the task branch was already gone and its commits were on the base. |

Fields of `rejected`:

| Field | Meaning |
|---|---|
| `reason_class` | `timeout`, `test`, `check` or `infra`. |
| `reason` | One line, for example `check failed: scope`, or the first line of the failure with the elapsed seconds. |
| `check` | The names of the failed checks, separated by a comma. |
| `gate` | The gate or regenerate command that failed. |
| `detail` | The output of the failure, capped at 4096 bytes. |
| `artifacts` | The directory that holds the kept artifacts. |
| `gate_s`, `would_reuse`, `would_reuse_why`, `base_mismatch` | As in `landed`. |

A `bounced` entry has one of three causes. See [Landing outcomes](#landing-outcomes). The `tip`, `old_tip`, `new_tip` and `cause` fields are absent when the branch is missing or the worktree is unreadable.

`land` writes a `recovery-warning` when it cannot trust the journal during recovery. This happens in two cases. The journal has lines that do not decode, so a task can hold an interrupted landing that recovery cannot see. Or a task has a `landing-intent` that belongs to another submission of the same task. The run goes on, and `land` prints the same text as a warning.

## Operations

### Alerts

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

### Roll back a landing

The `landed` entry holds `base_before`, the base tip before the landing. To undo that landing, the operator runs this command in the base checkout, never a worker:

```sh
git reset --hard <base_before>
```

The command discards every commit after `base_before`, also the landings of other tasks that came later. The operator decides whether to push the result. `collab` never pushes, and never resets the base itself.

## Telemetry

Each run of a command sends one anonymous adoption ping: project name, version and timestamp. It has a 2-second timeout and cannot block the command. The hook commands and `collab version` send no ping.

To opt out, set `DO_NOT_TRACK=1`, `OSS_TELEMETRY_DISABLED=1` or `AGENT_COLLAB_DISABLE_TELEMETRY=1`. See [oss-telemetry](https://github.com/lukaszraczylo/oss-telemetry#disabling-telemetry) for the wire format and source.

## Upgrading to 0.20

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
