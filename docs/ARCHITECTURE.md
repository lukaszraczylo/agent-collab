# Architecture

This page is for people who change `collab`. For the commands and the config, read the [reference](reference.md). For the build and test steps, read [CONTRIBUTING.md](../CONTRIBUTING.md).

## Package map

`cmd/collab/main.go` starts the program. Each package below lives in `internal/`.

| Package | Job |
|---|---|
| `audit` | Finds commits that reached the base branch outside `collab land` while a task was live. |
| `check` | Defines the contract between the merge queue and the checks that it runs after the rebase. |
| `cli` | Implements the command line on top of the logic packages. |
| `cmdx` | Runs the shell commands that `.collab.yaml` lists (gates, ratchet and regenerate commands). |
| `config` | Loads and validates `.collab.yaml`, from a directory or from a git ref. |
| `diffx` | Parses zero-context git diffs for the revert guard and the leftover checks. |
| `doctor` | Reports leftover tasks, worktrees and branches. It removes nothing. |
| `gitx` | Runs git behind an interface and finds the repository layout. |
| `green` | Stores green records: proof that the gates passed on one tree, base tip and gate list. |
| `guard` | Rejects a task that removes work that other tasks landed after it started. |
| `hook` | Decides whether the editor hook or the git `pre-commit` hook lets a change through. |
| `leftover` | Holds the post-rebase checks for conflict markers, scope and the ratchet. |
| `offload` | Decides which accounts can take work from a repository. |
| `peers` | Stores one record for each live session and renders the context text about the others. |
| `queue` | Lands queued tasks on the base branch, one at a time. |
| `radar` | Finds conflicts between live task branches and the base before landing. |
| `registry` | Stores task records and the journal that all worktrees of a clone share. |
| `scope` | Holds the path-prefix arithmetic behind task scopes. |
| `spawn` | Copies the caller flags and opens a new session in a terminal pane. |
| `task` | Runs the worker side of a task: start, submit, abandon, sync, adopt, intake, retry and handoff. |
| `testrepo` | Builds hermetic git fixture repositories for tests. |
| `treelock` | Marks a throwaway worktree as in use by a running `collab` process. |

## Task states and landing

A task has one of six stored states: `active`, `queued`, `conflict`, `rejected`, `landed` and `abandoned` (`internal/registry/registry.go`). A landing is not a stored state. The file `landing.json` marks the phase of the landing in progress. `collab status` shows the state `landing` for the task that the marker names.

`bounced` and `held` are outcomes of a landing, not states. A bounce returns the task to `active`. A hold leaves the task `queued`.

The diagram shows the transitions that the code makes. The phases `rebase`, `checks`, `gates` and `fast-forward` come from `internal/queue/current.go`.

```mermaid
stateDiagram-v2
    [*] --> active: start, adopt, intake adopt
    active --> queued: submit
    conflict --> queued: sync, submit
    rejected --> queued: sync, submit
    queued --> active: unsubmit
    active --> abandoned: abandon
    queued --> abandoned: abandon
    conflict --> abandoned: abandon
    rejected --> abandoned: abandon

    queued --> Landing: land takes the task
    state Landing {
        [*] --> rebase
        rebase --> checks
        checks --> gates
        gates --> fastforward
        fastforward --> [*]
        fastforward: fast-forward
    }
    Landing --> landed: landed entry
    Landing --> conflict: rebase conflict
    Landing --> rejected: check, gate or timeout failed
    Landing --> active: bounced
    Landing --> queued: held, protected path without approval
    Landing --> queued: held, untracked or ignored file in the base checkout
    landed --> [*]
    abandoned --> [*]
```

Notes on the diagram:

- `land` checks that the branch did not move since `submit` before it rebases. A moved branch or a dirty worktree bounces the task. A bounce happens inside the `rebase` phase, before any rebase work.
- The hold for protected paths happens after the rebase and the regeneration, before the checks. See `holdProtected` in `internal/queue/protected.go`.
- The hold for untracked and ignored files happens before the hold for protected paths. See `holdBlocked` in `internal/queue/finish.go`.
- After a landing, `land` keeps the worktree and the branch, with a note, when the worktree `HEAD` is at a commit that did not land.
- A conflict comes from the rebase. For a resolved merge of the base on the task branch, `collab sync` prints the remedy. A rejection comes from the regeneration, the merge commit check (`checkMerges` in `internal/queue/rebase.go`), the checks or the gates.
- `abandon` refuses a queued task while a `land` run works (`internal/task/abandon.go`).
- A task that is no longer the queued submission that the run listed is skipped. It keeps its state.

### Crash windows

`land` writes a `landing-intent` journal entry before it fast-forwards the base. It writes the `landed` entry last. Both entries are flushed to disk (`internal/registry/fs.go`, `durableEvents`). Two windows lie between them, and a third follows the second.

| Window | State left behind | What the next `land` does |
|---|---|---|
| After `landing-intent`, before the fast-forward | Base unmoved. The task is `queued`. The intent is open. | Recovery reads the intent, finds that its `head` is not on the base, and ignores it. The task lands in the normal way, with a new intent. |
| After the fast-forward, before the task record says `landed` | Base moved. The task is still `queued`. | Recovery finds that the intent `head` is on the base. It marks the task `landed`, cleans up, and writes `landed` with `recovered` set to `true`. It runs no check and no gate, and it does not move the base. |
| After the task record says `landed`, before the `landed` entry | The task is `landed`. Its worktree or branch can remain. The intent is open. | At its start, `land` finds each landed task whose intent has no `landed` entry. It cleans up and writes `landed` with `recovered` set to `true`. |

The code is `recoverLanding` and `finishLanded` in `internal/queue/finish.go`. The fast-forward and the steps after it run with a context that an interrupt cannot cancel (`land` in `internal/queue/queue.go`).

Recovery trusts an intent only when it belongs to the same submission, that is, when its `sha` equals the `SubmittedSHA` of the task. An intent of another submission stops recovery for that task. Recovery then writes a `recovery-warning` entry. Unreadable journal lines produce the same warning, because they can hide an intent.

The Lean model `lean4/Collab/Landing.lean` covers these windows. Its theorem `Collab.Landing.recover_complete` is cited in `internal/queue/finish.go`.

## Extra gates

`extra_gates` in `.collab.yaml` names commands, and `gate_paths` requires a name for a path. A task can ask for names with `--gate` on `start`, `adopt` and `handoff`, or with `collab gate add`. The task record holds the names. A record with names has format version 2, so an older binary refuses it and does not skip a gate.

`Config.GatesFor` returns the commands: the `gates`, then the extra gates in name order. The changed paths come from `git diff <base tip> <head>`. `verify`, `land`, `require_green` and the green key use the same list. A name that the base config does not define stops the task: `land` rejects it, and `verify` and `submit` fail.

`collab status` shows the requested names only. It does not show the names that `gate_paths` adds.

## Session handoff

An offer reserves a task for one session. The task is a normal task whose owner is the label of the receiver. The offer is a second file, `offers/<task id>.json`, with the states `offered`, `accepted`, `declined`, `expired`, `lost`, `withdrawn` and `done`.

A carried offer has a task that the sender already held (`internal/task/carry.go`). Its `previous` field holds the owner before the offer. When the offer closes as `declined`, `expired` or `lost`, `collab` gives the task back to that owner and does not abandon it. `collab` writes the offer before the task record. If the second write does not occur, a reap closes the offer and the task stays with the sender.

All offer operations run under the registry lock (`internal/task/handoff.go`). No process watches the offers. `Reap` runs inside `collab handoff`, `collab status` and three session hooks (`internal/cli/handoffcmd.go`, `reapOffers`). `Abandon` closes an offer as `withdrawn` under the same lock. The write guard reads that state (`internal/hook/write.go`, `releasedTask`).

`Reap` treats a session that is not in the live list as gone. Thus a caller that cannot read the list must not call it.

`peers` cannot import `task`, so `internal/cli` passes the offer state to `peers.Render` as ids and states. [Session handoff](sessions.md#session-handoff) has the rules for users.

## Session spawn

A spawn record (`spawns/<token>.json`) follows one session that `collab` starts (`internal/task/spawns.go`). The token reaches the session in `COLLAB_SPAWN`. The `session-start` hook binds the record and its offer to the first matching session.

`internal/spawn` copies the caller flags, picks the account and opens the pane with an argv, without a shell. `internal/task/retire.go` decides when a spawned session is finished, and `collab retire` ends it. `internal/task/takeover.go` moves the tasks of a failed session. [Session spawn](sessions.md#session-spawn) has the rules for users.

## Glossary

| Term | Meaning |
|---|---|
| Task | One unit of work with an id, a scope, a base branch, the branch `agent/<id>`, a worktree and a state. |
| Scope | The list of path prefixes that a task can change. A prefix matches whole path components. |
| Claim | The prefixes that a live task holds. `start` refuses a scope that clashes with another claim, and the test ignores case. |
| Base tip | The newest commit of the base branch. `land` reads `.collab.yaml` from it, never from the task branch. |
| Landing tree | The temporary worktree in the landing root where `land` rebases a task and runs the checks and gates. |
| Green record | A file that proves that the gates passed on one tree, one base tip and one gate list. It lives 7 days. |
| Guard window | The commits that landed on the base after the task started. The revert guard blames lines against them. |
| Waiver | A `--supersedes <sha>:<path>` entry on `submit` that lets a task remove landed lines on purpose. |
| Ratchet | A command whose output must not grow. A new output line, compared with the base tip, fails the landing. |
| Protected path | A path that a task changes only with approval: `.collab.yaml` and the `protect` entries. |

The guard window starts at the older of two commits: the base that the task record stores and the merge base of the branch and the base tip (`internal/queue/guardbase.go`).

## Conventions

### The `*verdict` convention

Steps of the landing path in `internal/queue` return a `*verdict` and an `error`. A `nil` verdict means the step passed and the landing goes on. A non-nil verdict ends the task. It holds the new state, the journal event and the journal fields. The caller passes it to `settle`, which records it.

An `error` is different. It means that `collab` could not do its work, for example a git command failed. It stops the run, and `land` writes a `land-failed` entry. Examples: `bounce`, `prepareBase`, `loadConfig`, `attempt` and `holdProtected`.

Use this pattern for a new step. Return a verdict for a result that belongs to the task. Return an error for a fault of the tool.

### The Lean currency rule

The directory `lean4/` holds Lean models of the core rules: scope claims, the revert guard, the landing protocol, green records, the ratchet, the scope policy and the worktree hook. Go comments that start with `// Lean:` name the theorem that covers the code next to them. The models cite Go files by path.

`lean4/scripts/check_currency.sh [base-ref]` keeps the models current. The default base ref is `origin/main`. The script fails in two cases:

- A Go file that a model cites does not exist (`MISSING`).
- A cited Go file changed, in the range from the base ref or in the working tree, and nothing under `lean4/` changed (`REVIEW`).

If the script fails, read the model for the changed file. Change the model if the behaviour changed. If the model still holds, record why in a file under `lean4/` (the directory `lean4/notes/` holds such notes). The change under `lean4/` satisfies the script.

### Which tests to run

| Command | Runs | Needs |
|---|---|---|
| `make test` | `go test -race ./...` | Go |
| `make lint` | `golangci-lint run ./...` and `gosec -quiet -tests ./...` | `golangci-lint`, `gosec` |
| `make check` | `make test` and `make lint` | Both of the above |
| `make lean` | `lake build`, the axiom audit, then the currency script | `elan` and a prebuilt Mathlib cache |
| `make test-git-floor` | The tests against the oldest supported git, in a container | Docker |

Run `make check` before each commit. Run `make lean` when you change a Go file that a Lean model cites. See [CONTRIBUTING.md](../CONTRIBUTING.md).
