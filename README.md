<div align="center">

<img src="docs/assets/logo.svg" alt="collab logo" width="160">

# collab

Several coding agents work in one git clone, and a serial merge queue lands their work.

![platforms: macOS and Linux](https://img.shields.io/badge/platforms-macOS%20%7C%20Linux-lightgrey)
![git 2.43 or later](https://img.shields.io/badge/git-2.43%2B-blue)
![license: MIT](https://img.shields.io/badge/license-MIT-green)

</div>

## What does collab solve?

Parallel agents in one repository fail in four ways:

- One agent reverts work that another agent landed.
- Two agents edit the same files and conflict.
- A task leaves stray files and branches behind.
- Two clean merges together break the build.

`collab` answers with four layers:

| Layer | Effect |
|---|---|
| Scope claims | `start` refuses a scope that overlaps a live task. The test ignores case, because a case-insensitive file system stores `Pkg` and `pkg` in one directory. |
| Radar | `radar` lists live tasks that touch the same files, and tasks that fell behind the base branch. |
| Serial queue | `land` rebases and checks one task at a time. |
| Landing checks | Scope, conflict markers, reverted lines, a ratchet and your gate commands run on the rebased tree. |

`collab` acts only in a repository that has a `.collab.yaml` file. Read [Trust model](#trust-model) before you add one.

## Install

You need macOS or Linux, and git 2.43 or later.

```sh
brew install --cask lukaszraczylo/taps/agent-collab
```

You can also build from source with the Go version that `go.mod` names:

```sh
make install
collab version
```

The hooks are optional. To add them without a copy of this repository:

```sh
collab hooks install          # Claude Code hooks, for your account
collab hooks install --git    # git hooks, in the current repository
```

[Hooks](docs/hooks.md) describes what they do and how to remove them.

[Setup](docs/setup.md#install) covers release archives and the checksum file. Before you upgrade, read [Upgrading](docs/operations.md#upgrading).

## Quick start

This example uses a new scratch repository and needs no hooks. It runs two tasks in parallel and lands both.

Create the repository with a `.collab.yaml` that has one gate. The gate rejects a task that leaves the text `FIXME` in `internal/`:

```sh
mkdir demo && cd demo && git init -q -b main .
mkdir -p internal/login internal/billing
echo 'package login' > internal/login/login.go
echo 'package billing' > internal/billing/billing.go
printf 'base: main\ngates:\n  - "! grep -rn FIXME internal"\n' > .collab.yaml
git add . && git commit -q -m "chore: initial commit"
export COLLAB_OWNER=alice
```

Start two tasks with separate scopes. A third task with an overlapping scope fails with exit code 1:

```sh
collab start fix-login --scope internal/login
collab start fix-billing --scope internal/billing
collab start rework-login --scope internal/login/oauth
```

```text
/<repo>/.worktrees/fix-login
collab: started fix-login on agent/fix-login from 14b9d310, scope internal/login
/<repo>/.worktrees/fix-billing
collab: started fix-billing on agent/fix-billing from 14b9d310, scope internal/billing
collab: scope clashes with a live task: "internal/login/oauth" overlaps "internal/login" held by task "fix-login"
```

Commit in each worktree, then queue each task:

```sh
(cd .worktrees/fix-login \
  && echo 'func Login() {}' >> internal/login/login.go \
  && git commit -q -am "fix(login): add Login" \
  && collab submit)
(cd .worktrees/fix-billing \
  && echo 'func Bill() {}' >> internal/billing/billing.go \
  && git commit -q -am "fix(billing): add Bill" \
  && collab submit)
collab status
```

```text
fix-login: queued at 5acddd39
fix-billing: queued at 93748843
TASK         STATE   OWNER  AGE  BASE  SCOPE
fix-billing  queued  alice  4s   main  internal/billing
fix-login    queued  alice  4s   main  internal/login

queue:
  1. fix-login
  2. fix-billing
```

Land the queue from the base checkout, the directory where you ran `git init`:

```sh
collab land
git log --oneline
```

```text
collab: fix-login: gate 1/1 ! grep -rn FIXME internal (log: /<repo>/.git/collab/logs/fix-login.log)
fix-login: landed at 5acddd39
  timing: lock 0.0s, rebase 0.0s, gates 0.0s, merge 0.2s
collab: fix-billing: gate 1/1 ! grep -rn FIXME internal (log: /<repo>/.git/collab/logs/fix-billing.log)
fix-billing: landed at 6db0b3d2
  timing: lock 0.0s, rebase 0.4s, gates 0.0s, merge 0.2s
6db0b3d fix(billing): add Bill
5acddd3 fix(login): add Login
14b9d31 chore: initial commit
```

Your commit hashes and times differ. `fix-billing` lands at a new hash because `land` rebases it onto `fix-login`. `land` never pushes. When you want the commits on a remote, run `git push`.

To clean up, delete the `demo` directory.

## How does a task reach the base branch?

Each task works in its own worktree on the branch `agent/<id>`. `land` tests the combined result before it moves the base branch.

```mermaid
flowchart TD
    A["collab start: claim a scope, create a worktree"] --> B["edit and commit"]
    B --> C["collab submit"]
    C --> Q["queue"]
    Q --> R["collab land: rebase onto the base tip"]
    R --> K["checks"]
    K --> G["gates"]
    G --> F["fast-forward the base branch"]
    R -- conflict --> X["conflict or rejected"]
    K -- failed --> X
    G -- failed --> X
    X -- "collab retry" --> Q
```

## Documentation

| Page | Contents |
|---|---|
| [Setup](docs/setup.md) | Install, `.collab.yaml`, hooks, account opt-ins, status line. |
| [Running tasks](docs/running.md) | Task lifecycle, landing checks, gates, adopt and intake. |
| [Sessions](docs/sessions.md) | Peers, handoff, carry-on, spawn and takeover. |
| [Reference](docs/reference.md) | Commands, configuration keys, variables, files, exit codes, journal. |
| [Operations](docs/operations.md) | `doctor`, recovery, limits, alerts, upgrades. |
| [Hooks](docs/hooks.md) | Editor, worktree and git hooks, and uninstall. |

The [documentation index](docs/README.md) lists the sections of each page. To change `collab` itself, read [Architecture](docs/ARCHITECTURE.md) and [Contributing](CONTRIBUTING.md).

## Trust model

- The commands in `gates`, `extra_gates`, `ratchet` and `generated` run through `sh -c`, as you, without a sandbox, with your environment. They run the code of the task.
- `land` reads these commands from `.collab.yaml` on the base branch, never from the task branch.
- Use `collab` only in repositories that you trust.
- `collab` coordinates cooperating agents. It is not a security boundary.
- With [session peers](docs/sessions.md#session-peers), messages can carry repository content between accounts.
- A process that runs as you can move the base branch, edit `<git common dir>/collab`, change hooks or commit with `--no-verify`.

**Caution:** session spawn copies `--dangerously-skip-permissions` from the calling session. The new session then runs tools without permission prompts. Spawn is off by default. See [Session spawn](docs/sessions.md#session-spawn).

The [limits and gaps](docs/operations.md#what-is-enforced-where) list each path that `collab` does not stop. To report a vulnerability, see [SECURITY.md](SECURITY.md).

## Telemetry

Each run of a command sends one anonymous adoption ping with the project name, the version and a timestamp. The hook commands, `radar --quiet`, `retire`, `statusline` and `version` send none. To opt out, set `DO_NOT_TRACK=1`. [Operations](docs/operations.md#telemetry) has the details.

## License

[MIT](LICENSE).
