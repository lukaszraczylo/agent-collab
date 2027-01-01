# Reference

This page lists commands, configuration keys, variables, files, exit codes and journal events. `collab <command> --help` prints the flags and the exit codes of one command.

## Commands

| Command | Purpose |
|---|---|
| `start <id> --scope <prefix>... [--gate <name>...] [--owner <name>] [--allow-protected]` | Claim a scope and create the worktree. The owner defaults to `$COLLAB_OWNER`, then the label of a recorded session, then `$USER`. `--allow-protected` approves changes to [protected paths](running.md#protected-paths). |
| `adopt <id> --branch <ref> --scope <prefix>... [--gate <name>...] [--owner <name>] [--fetch <remote>] [--propose]` | Register a branch made outside `start` as a task. It prints the worktree path. `--fetch` fetches `--branch` from a remote first. `--propose`, or `--scope propose`, prints a candidate scope and adopts nothing. See [Adopt a branch](running.md#adopt-a-branch) and [Separate clones](running.md#separate-clones). |
| `intake [--remote <name>] [--pattern <glob>] [--adopt] [--owner <name>]` | List remote branches with a proposed scope and clashes. `--adopt` adopts the branches that an `intake` rule covers. The default remote is `origin`. See [Separate clones](running.md#separate-clones). |
| `submit [<id>] [--supersedes <sha>:<path>... --reason <text>]` | Queue the task. `--reason` is required with `--supersedes`. With `require_green`, it needs a green record. A path outside the scope is refused with the command that fixes it, `collab scope add <id> <prefix>`, or a revert of the path. |
| `sync [<id>]` | Rebase onto the base branch. It refuses a queued task. Run `unsubmit` first. It also refuses a worktree that does not have the task branch checked out, and a merge commit that holds changes of its own, because a rebase drops them. After a clean rebase it prints `gate result is stale: run collab verify (or your gate) before collab submit`. |
| `retry [<id>]` | Run `sync`, `verify` and `submit` in order for a task that came back `rejected` or in `conflict`. It stops at the first step that fails, and never submits a head that failed `verify`. |
| `scope add\|rm <id> <prefix>... [--allow-protected]` | Widen or narrow the scope of a task that is not queued. `scope add <id> --allow-protected` alone approves protected paths, also for a queued task. See [Run a task](running.md#run-a-task) and [Protected paths](running.md#protected-paths). |
| `gate add <id> <name>...` | Require extra gates of the config for a task that is not queued. See [Gates](running.md#gates). |
| `queue move <id> first\|last\|after <other-id>` | Change the place of a queued task by rewriting its queue time. It takes effect during a `land` run. It refuses the task that is landing and a task that is not queued. |
| `verify [--ahead] [<id>]` | Run the checks and gates in the task worktree and write a green record. `--ahead` builds on the landing in progress. See [Verify a task](running.md#verify-a-task). |
| `unsubmit <id>` | Take a queued task out of the queue. It works during a `land` run, except for the task that is landing. |
| `abandon [--remove [--discard]] <id>` | Release the scope of a task. `--remove` also deletes the worktree and branch. `--discard` drops uncommitted changes and unlanded commits. A queued task cannot be abandoned while `land` runs. Run the command again when it finishes. |
| `land [--wait] [<id>...]` | Land every queued task, or only the named tasks in the order given. A task that is unknown, repeated or not queued is an error before any landing. |
| `status [--json] [--all]` | List live tasks with their base branch, and the queue. `--all` adds landed and abandoned tasks. It shows the landing in progress, the config warnings, the tasks with approval for protected paths, and the waived revert-guard findings. It ends with a line when commits reached the base outside `land`. `--json` adds them as `unjournalled_commits`. |
| `radar [--quiet]` | List conflicts between live tasks, and tasks that fell behind. |
| `statusline` | Print one line about the repository, for the Claude Code status line. See [Status line](setup.md#status-line). |
| `statusline install [--global] [--force]` | Add the status line to the Claude Code settings of the repository, or of the account. See [Status line](setup.md#status-line). |
| `doctor` | List leftovers and problems, with the command that clears each. It removes nothing. See [Reading `collab doctor`](operations.md#reading-collab-doctor). |
| `check-write <path>` | Editor hook. Denies a write outside the task scope. See [Hooks](hooks.md). |
| `check-commit [--merge]` | Git `pre-commit` hook. Denies a commit outside the task scope, and a commit from a session that the task moved away from. With `--merge`, the git `pre-merge-commit` hook: denies a merge commit on the base branch. See [Hooks](hooks.md). |
| `peers [away\|back]` | List the sessions of the repository and their states. `away` and `back` stop and allow handoffs to the calling session. See [Session states](sessions.md#session-states). |
| `handoff <id> [--scope <prefix>...] [--gate <name>...] [--brief <file\|->]` | Create a task and offer it to an idle session. Without `--scope`, offer a task that you hold. `handoff accept <id>` and `handoff decline <id>` answer an offer. See [Session handoff](sessions.md#session-handoff). |
| `spawn <config dir>` | Open a session of another account in a new pane. See [Session spawn](sessions.md#session-spawn). |
| `retire --session <id> [--after <duration>] [--idle]` | End a finished spawned session, or with `--idle` an [idle one](sessions.md#close-idle-sessions). The stop hook starts it. |
| `hook pre-write` | Claude Code `PreToolUse` hook for Edit, Write and NotebookEdit. Denies a write outside the task scope. Reads the hook JSON on stdin. See [Hooks](hooks.md). |
| `hook pre-worktree` | Claude Code `PreToolUse` hook for Agent, Bash and EnterWorktree. Denies a worktree made outside `collab start` in an enabled repository. See [Hooks](hooks.md). |
| `hook session-start\|prompt\|stop\|session-end\|stop-failure` | Claude Code session hooks. They keep the session record and list the other sessions. They never deny. See [Session peers](sessions.md#session-peers). |
| `version` | Print the version. |
| `help [<command>]` | Print the command list, or the help of one command. |
| `<command> --help` | Print the synopsis, flags and exit codes of one command. |

The hook commands `check-write`, `check-commit`, `hook pre-write`, `hook pre-worktree`, the session hooks and `radar --quiet` fail open on an internal error. They print a one-line warning and exit 0, so a tool problem never blocks an editor or a commit. Two exceptions make the guard hooks deny: a `.collab.yaml` on the base tip that does not parse, and a corrupt task record. Set `COLLAB_HOOK_FAIL_OPEN=1` to switch those denials off. See [A broken `.collab.yaml`](hooks.md#a-broken-collabyaml) and [A corrupt task record](hooks.md#a-corrupt-task-record). All other commands fail closed. [Hooks](hooks.md) shows how to install the hooks.

## Configuration keys

| Key | Type | Default | Meaning |
|---|---|---|---|
| `base` | string | `main` | Branch that tasks land on. |
| `gates` | list of commands | none | Commands that must pass on the rebased tree. |
| `extra_gates` | map of name to command | none | Gates that run only for a task that needs them. See [Gates](running.md#gates). |
| `gate_paths` | list of `gate` and `paths` | none | Paths that require an extra gate. |
| `shared` | list of paths | none | Paths that several scopes can touch. |
| `generated` | list of `path` and `regenerate` | none | Paths that a command rewrites. Both keys are required in each entry. |
| `ratchet` | list of commands | none | Commands whose output must not grow. |
| `keep` | list of paths | none | Prefixes whose ignored files survive worktree removal. |
| `artifacts` | list of paths | none | Paths that a rejected task keeps from its landing tree. |
| `protect` | list of paths | none | Paths that need task approval. `.collab.yaml` is always protected. See [Protected paths](running.md#protected-paths). |
| `gate_timeout` | duration | `0` (no limit) | Time limit for each gate. A negative value is an error. |
| `strict` | boolean | `false` | Base checkout is integration-only with no live task. |
| `reuse_green` | `off`, `shadow` or `on` | `off` | Whether `land` can skip gates. See [Reuse green records](running.md#reuse-green-records). |
| `require_green` | boolean | `false` | `submit` needs a green record. |
| `verify_ahead` | `off` or `auto` | `off` | See [Verify ahead](running.md#verify-ahead). |
| `verify_ahead_max_load` | number, 0 or more | `0` (the number of CPUs) | See [Verify ahead](running.md#verify-ahead). |
| `log_retention` | integer, 0 or more | `0` (keep all) | Number of newest gate logs and `rejected/` directories to keep. |
| `handoff` | map of `max_spawned`, `max_offers_per_hour` and `close_idle_after` | none | Caps on live spawned sessions and on the offers of one session per hour, and the time after which an [idle spawned session closes](sessions.md#close-idle-sessions). Absent or 0 means no limit and no idle close. Read from the base branch. |
| `intake` | list of rules | none | Each rule has `pattern`, `scope` and `max`. See [Separate clones](running.md#separate-clones). |

## Environment variables

| Variable | Effect |
|---|---|
| `COLLAB_OWNER` | The default task owner. |
| `COLLAB_HOOK_FAIL_OPEN` | The value `1` turns off the denial for a [broken `.collab.yaml`](hooks.md#a-broken-collabyaml) or a [corrupt task record](hooks.md#a-corrupt-task-record). |
| `COLLAB_PHASE`, `COLLAB_TASK`, `COLLAB_BASE_TIP`, `COLLAB_HEAD` | Set for each gate. See [Gate environment](running.md#gate-environment). |
| `COLLAB_SPAWN` | `collab` sets it for a session that it spawns. |
| `CLAUDE_CONFIG_DIR` | The account of a session. The default is `$HOME/.claude`. |
| `CLAUDE_SWITCHER_CONFIG` | Replaces the path of the [claude-switcher config](setup.md#limit-the-accounts-that-can-take-work). |
| `DO_NOT_TRACK` | Turns off [telemetry](operations.md#telemetry). |

`collab` also reads `.collab.yaml` from the base branch, and the git config keys `collab.peers`, `collab.handoff` and `collab.spawn`.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | Success. |
| 1 | Error. The message on stderr starts with `collab: `. |
| 2 | A hook check denied the change. |
| 3 | `land` conflicted, rejected, bounced or held a task, `sync` or `retry` has conflicts, `intake --adopt` refused a branch, `verify` found a failed check, a failed gate or a conflict, `retry` stopped at a failed `verify`, or `doctor` has findings. |

## Where state lives

State lives under `<git common dir>/collab/`. Every worktree of the clone shares it, and git does not track it.

- `tasks/<id>.json` holds one record per task. The `version` field holds the record format version.
- `peers/<session id>.json` holds one record per Claude Code session that uses [session peers](sessions.md#session-peers).
- `spawns/<token>.json` follows one [spawned session](sessions.md#session-spawn).
- `offers/<task id>.json` holds one [handoff](sessions.md#session-handoff) offer, with its brief. The file mode is 0600.
- `journal.jsonl` holds one JSON line per event. Each line has the keys `time`, `event`, `task`, `v` (the format version) and `fields`. See [Journal events and fields](#journal-events-and-fields).
- `registry.lock` and `land.lock` serialise writers and landings. Each file holds the pid of the process that holds the lock.
- `ratchet/` holds the ratchet cache. Ratchet runs made by an older `collab` can leave directories there.
- `landing.json` marks the landing in progress. It holds the task, the phase, the start time, the pid of the `land` process, and the `head` that the task will land at. The `head` appears after the rebase and the regeneration. `collab verify --ahead` reads that head. `land` removes it when the task settles.
- `green/` holds the green records, one file for each key. `land` deletes records older than 7 days.
- `logs/<id>.log` holds the gate output of the last landing of the task.
- `rejected/<id>/` holds the `artifacts` of a rejected task and a copy of its gate log.
- `kept/<id>/` holds the ignored files that `keep` saved. If that directory exists from an earlier task with the same id, the files go to `kept/<id>.2/`, then `kept/<id>.3/`, and so on. For a landing, the `kept` journal field names the directory that was used.

When `log_retention` is above 0, `land` trims `logs/` and `rejected/` to the newest `log_retention` entries by modification time at the end of a run. It keeps the entries of every queued task and of the task that lands.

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
| `gates-added` | `gate add` | `gates` |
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
| `ahead-started` | `land` with `verify_ahead: auto` | `behind` |
| `ahead-finished` | The same | `result`, `duration_s` |
| `ahead-skipped` | The same | `reason` |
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

A `bounced` entry has one of three causes. See [Landing outcomes](running.md#landing-outcomes). The `tip`, `old_tip`, `new_tip` and `cause` fields are absent when the branch is missing or the worktree is unreadable.

`land` writes a `recovery-warning` when it cannot trust the journal during recovery. This happens in two cases. The journal has lines that do not decode, so a task can hold an interrupted landing that recovery cannot see. Or a task has a `landing-intent` that belongs to another submission of the same task. The run goes on, and `land` prints the same text as a warning.
