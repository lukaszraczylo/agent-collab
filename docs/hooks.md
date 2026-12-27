# Hooks

Hooks connect `collab` to your editor tool and to git. All of them are optional. Without them, `collab submit` and `collab land` still check the scope of every task. The guard hooks only deny earlier. The session hooks tell Claude Code sessions about each other.

| Hook | File | Runs | Does |
|---|---|---|---|
| Claude Code `PreToolUse` | [`examples/hooks/claude-settings.json`](../examples/hooks/claude-settings.json) | Before the Edit and Write tools | Denies a write outside the task scope, and in the worktree of a [withdrawn handoff](#stop-a-receiver). |
| Claude Code `PreToolUse` | The same file, second entry | Before the Agent, Bash and EnterWorktree tools | Denies a worktree that is made outside `collab start`. |
| Claude Code session hooks | The same file, five more events | At session start, prompt, stop, stop failure and end | Lists the other sessions and their claimed paths, and releases handoff offers. See [Session peers](#session-peers) and [Session handoff](#session-handoff). |
| git `pre-commit` | [`examples/hooks/pre-commit`](../examples/hooks/pre-commit) | Before each commit | Denies a commit outside the task scope, and any commit on the base branch while tasks are live or in strict mode. A resolved merge of the base on a task branch can commit the paths that the base brings in unchanged. |
| git `pre-merge-commit` | [`examples/hooks/pre-merge-commit`](../examples/hooks/pre-merge-commit) | Before git creates a merge commit | Denies a merge commit on the base branch while a task is live, or always in strict mode. |
| git `post-commit` | [`examples/hooks/post-commit`](../examples/hooks/post-commit) | After each commit | Prints conflicts between live tasks. |

Each guard hook acts only in a repository with a `.collab.yaml` file. The git `pre-commit` and `pre-merge-commit` hooks also act in a clone that uses `collab` when only `HEAD` holds the file, so a `git rm` of the file does not switch them off. By default it also needs at least one live task; the worktree hook is the exception and acts with no live task too. With `strict: true` in `.collab.yaml` on the base branch, the hooks deny writes and commits in the base checkout when no task is live. Everywhere else the hooks allow the action. The hooks read `strict` from the base branch, never from the edited `.collab.yaml` in the working tree.

On an internal error, such as a git failure, the hooks fail open. They print a one-line warning and allow the action. A tool problem never blocks an editor or a commit.

One case fails closed: a `.collab.yaml` on the base tip that does not parse. See [A broken `.collab.yaml`](#a-broken-collabyaml).

The hooks print each unknown-key warning of `.collab.yaml` on stderr as `collab: warning: .collab.yaml: line <n>: unknown key "<key>" is ignored`. The warning does not change the decision.

The session hooks never deny. [Session peers](#session-peers) has their rules.

## A broken `.collab.yaml`

If the `.collab.yaml` on the base tip has a syntax, type or value error, the hooks cannot read the scope rules. They deny instead of allowing, because an allowed change would switch every guard off. This applies to the editor hook, the `pre-commit` hook, the `pre-merge-commit` hook and the worktree hook.

An edit or a commit that touches only `.collab.yaml` is allowed, so an agent can fix the file. A commit with no staged paths is allowed too. The base tip is the committed file on the base branch. A fix in the working tree does not help until you commit it to the base branch.

```text
write to internal/login/login.go denied: .collab.yaml on main does not parse, so scope rules cannot be checked: parse .collab.yaml: strict: want true or false, got "maybe"; fix .collab.yaml and commit it to main (a change to only .collab.yaml is allowed), or set COLLAB_HOOK_FAIL_OPEN=1 to turn the checks off until it is fixed
```

`collab check-write` and `collab check-commit` exit 2 on this denial.

To restore the old fail-open behaviour, set `COLLAB_HOOK_FAIL_OPEN=1` in the environment of the hook. The hook then prints the denial text as a warning and exits 0. Unset the variable after you fix the file.

```sh
COLLAB_HOOK_FAIL_OPEN=1 collab check-write "$PWD/internal/login/login.go"
```

Only the value `1` switches the denial off. The variable has no effect on any other decision.

## Protected paths

A task worktree cannot change a protected path without approval. The protected paths are `.collab.yaml` and every `protect` entry of the config. The editor hook and the `pre-commit` hook check the path before they check the scope. The denial reads:

```text
write to deploy/x denied: protected path deploy/x: needs coordinator approval: collab scope add t3 --allow-protected
```

The coordinator approves the task with `collab scope add <id> --allow-protected`. The next call of the hook reads the approval. See [Protected paths](../README.md#protected-paths) in the README.

## Harnesses without pre-edit hooks

This repository ships an editor hook for Claude Code only. For omp, kilo, opencode, goose and plain shells, treat every write as unchecked. The write reaches the disk before any check runs.

Two parts still cover it:

- The git `pre-commit` hook runs `collab check-commit`. It denies a commit with a path outside the scope, a commit on the base branch while tasks are live, and a commit that changes a protected path without approval.
- The merge queue runs the same scope check at `collab submit` and at `collab land`.

The hook denies at commit time, not at write time. An agent finds out about an out-of-scope edit only when it commits. A `git commit --no-verify` skips the hook, and the queue then catches the path at `submit`.

Install the global git hooks from [`examples/hooks`](../examples/hooks/) for these harnesses. They cover every repository on the machine, and an agent that works in a task worktree gets the check without any per-harness setup. See [Install for every repository](#install-for-every-repository) and [The one-directory trap](#the-one-directory-trap). Check the result with `collab doctor`, which reports `hook-inactive` when the `pre-commit` hook is missing.

## Claude Code hook

The hook runs `collab hook pre-write`. Claude Code sends the tool call as JSON on stdin. The command reads `tool_input.file_path`, checks it against the task scope, and prints a decision on stdout. The command reads the scope at each call, so a change from `collab scope add` or `collab scope rm` applies to the next write.

If the path is outside the scope, the command exits 0 and prints one JSON line:

```json
{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"write to internal/billing/billing.go denied: outside the scope of task \"smoke\" (scope: internal/login)"}}
```

If the write is allowed, the command prints nothing and exits 0. It also prints nothing when the input is not JSON or has no `file_path`.

The hook reads an input of up to 64 MiB and denies a larger one. The hook covers the Edit and Write tools only. A shell command that edits a file bypasses it. `collab submit` and `collab land` catch those edits later.

### Worktree hook

The second entry runs `collab hook pre-worktree`. It stops a session that makes its own worktrees in a repository that uses `collab`. Such worktrees have no scope, and the merge queue does not see their branches. To bring such a branch into the queue, run `collab adopt`. See the [README](../README.md#adopt-a-branch).

It denies three tool calls:

| Tool | Denied call |
|---|---|
| Agent (older name: Task) | `isolation` is `worktree`. |
| EnterWorktree | The call creates a worktree. A call with `path`, which enters an existing worktree, is allowed. |
| Bash | The command runs `git worktree add` without `--detach`. |

The hook acts when `.collab.yaml` is committed on the base branch of the live tasks, or on the checked-out branch when no task is live. It needs no live task: the first agent of a new batch is denied too.

For a Bash command it reads `cwd` from the hook input and follows `cd <dir>` and `git -C <dir>` to find the repository. It sees `git` with a full path, after `if`, `elif`, `while` and `until`, after the wrappers `env`, `nice`, `nohup`, `sudo`, `timeout`, `gtimeout` and `xargs`, inside a backquoted substitution, and across a backslash line continuation. It skips comments. It expands a variable when the command line shows its value. Text in quotes and in a heredoc is not a command, so a commit message that names `git worktree add` passes. A detached worktree for a check passes: `git worktree add --detach <path>`.

The deny response, one JSON line:

```json
{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"`git worktree add` denied: this repository uses collab; run `collab start <id> --scope <prefix>` and work in the path that it prints; a throwaway `git worktree add --detach` is allowed"}}
```

The hook is a guard rail. It does not see a command inside `bash -c "..."`, `eval`, a script file or a shell variable.

### Install

Copy the `hooks` entry of [`examples/hooks/claude-settings.json`](../examples/hooks/claude-settings.json) into one of these files:

- `~/.claude/settings.json` applies to every project (user scope).
- `<repo>/.claude/settings.json` applies to one repository and can go into git (project scope).

The complete file for the two guard hooks:

```json
{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Edit|Write",
        "hooks": [
          {
            "type": "command",
            "command": "command -v collab >/dev/null 2>&1 && collab hook pre-write || true"
          }
        ]
      },
      {
        "matcher": "Agent|Task|Bash|EnterWorktree",
        "hooks": [
          {
            "type": "command",
            "command": "command -v collab >/dev/null 2>&1 && collab hook pre-worktree || true"
          }
        ]
      }
    ]
  }
}
```

Each command does nothing when `collab` is not on `PATH`. The two `PreToolUse` entries are independent: install one or both. The sample file also has the five session hooks. They do nothing until you [opt in](#opt-in). The worktree hook runs before every Bash call. It starts no git process unless the command holds the word `worktree`.

### Chain with an existing hook

Add each entry to the array of the same event. If the array has an `Edit|Write` matcher already, add the `collab` command to the inner `hooks` array of that entry instead.

### Test

Run the [smoke test](#smoke-test) below.

### Remove

Delete the entries from `settings.json`.

## Session peers

Session peers let Claude Code sessions in one clone see each other. The sessions can use different accounts. Each session gets this information in its context:

- Its own name, for example `claude-two-bbbb`
- The other sessions, each with a `uds:` address for `SendMessage`
- The claimed paths of the live tasks. The mark `more paths: collab status` shows that the text omits a path with other characters.
- Rules to claim paths before an edit and to treat a message as a request, not as your instruction

The session name comes from the configuration directory and the start of the session id. A session with no other peer and no handoff offer gets no text.

`collab peers` lists the recorded sessions and their [states](#session-states). [Session handoff](#session-handoff) lets a session give a task to a peer.

`collab` lists peers only for Claude Code. It stores no messages. `SendMessage` is a Claude Code tool, and it needs [cross-session messaging](https://code.claude.com/docs/en/cross-session-messaging).

### Opt in

Do these two steps once per clone for each account. Before that, commit `.collab.yaml` on the base branch.

1. Add the five session hooks from [`examples/hooks/claude-settings.json`](../examples/hooks/claude-settings.json) to the settings of the account.
2. In the clone, add the configuration directory of the account to `collab.peers`:

   ```sh
   git config --add collab.peers "$HOME/.claude"
   git config --add collab.peers "$HOME/.claude-two"
   ```

The value must be the path in `CLAUDE_CONFIG_DIR`, or `$HOME/.claude` when that variable is empty. `collab` does not expand `~` or resolve symlinks.

The [`PreToolUse` install locations](#install) also apply to the session hooks. A project settings file applies to every account.

### What each hook does

| Event | Command | Effect |
|---|---|---|
| `SessionStart` | `collab hook session-start` | Records the session as idle, clears its `unavailable` mark, and prints the peer text. Binds a [spawned session](#session-spawn) to its offer. |
| `UserPromptSubmit` | `collab hook prompt` | Records the session as busy. Prints the peer text only when it changed. |
| `Stop` | `collab hook stop` | Clears the `unavailable` mark. Marks the session idle when no background task runs. Another `Stop` hook can block the stop, so a later `collab hook pre-write` or `pre-worktree` call marks the session busy again. Starts the [retire](#when-does-a-spawned-session-close) of a finished spawned session. |
| `StopFailure` | `collab hook stop-failure` | Marks the session `unavailable` on the errors `rate_limit`, `billing_error`, `authentication_failed`, `account_on_hold` and `oauth_org_not_allowed`. With the spawn opt-in, [moves unfinished tasks](#what-happens-when-an-account-runs-out) to another account. |
| `SessionEnd` | `collab hook session-end` | Removes the record. After `/clear` or `/resume` the process still runs, so the next session start replaces the record and keeps the `away` mark. |

`session-start` and `prompt` record only a session that has a messaging socket, in `CLAUDE_CODE_MESSAGING_SOCKET`.

A session that is already open learns of a new session only at its next prompt.

The session hooks always exit 0. On an error, such as a `.collab.yaml` that does not parse, they print a warning.

A session that ends without `SessionEnd` leaves a record. The next `session-start` or `prompt` of a peer removes it, if the process or the socket is gone. When the last peer leaves, the next `prompt` or `session-start` says one time that the earlier peer list is void. The text also says that claims of a departed session can remain, and to check `collab status`. A session with no record and no peers gets nothing, for example a session that resumes after `SessionEnd`.

### Force claims

Set `strict: true` in `.collab.yaml` on the base branch to force a claim. The guard hooks then deny edits and commits in the base checkout, so a session must run `collab start`. This also applies when you work alone.

Without `strict: true` and with no live task, the peer rules only ask for a claim. `strict` does not stop a shell command that writes a file.

### Use one permission mode class

All sessions must be in the same permission mode class. Claude Code has two classes: sessions that bypass permission prompts, and all other sessions. With the default settings, Claude Code holds a message between the two classes until you approve it. See [Control inbound messages](https://code.claude.com/docs/en/cross-session-messaging#control-inbound-messages).

### Limits

Session peers have these limits:

- **Content crosses accounts.** A message can carry repository content from one account to another. Use session peers only if both accounts can hold that content.
- **Records are not a security boundary.** A process that runs as you can write a record or add to `collab.peers`. `collab` only limits the characters of each field.
- **The base branch decides.** With no live task, a checkout on a branch without `.collab.yaml` shows no peers. A detached checkout also shows none.
- **Opt-in controls only `collab`.** Claude Code messaging does not depend on `collab`.

## Session handoff

Session handoff lets one session give a task to another session that is idle. The sender runs `collab handoff`, and the receiver accepts or declines the task. Handoff is a second opt-in, and it is off by default.

`collab` sends no message. The sender must send the printed message with `SendMessage`.

### Opt in to handoff

1. Complete the [session peers opt-in](#opt-in) for the account.
2. In the clone, add the configuration directory of the account to `collab.handoff`:

   ```sh
   git config --add collab.handoff "$HOME/.claude"
   ```

Do these steps for each account that sends or receives a task. `collab handoff` and `collab handoff accept` read both keys at each call. The session hooks apply a change to the context and the session record at the next session start, prompt or stop.

### Limit the accounts that can take work

Two files limit the accounts that can take work from a repository. Both are outside every repository, so a task branch cannot widen them.

An account with `paths` in the claude-switcher config can work only in those directories. To lift this limit, name the account in `unconfined` in `~/.config/collab/offload.yaml`.

A rule in the same file names the accounts for a directory. The rule that is nearest to the main checkout applies:

```yaml
rules:
  - path: ~/work
    accounts: [default, work]
unconfined: [personal]
```

The limit applies as follows:

- `collab handoff` does not offer a task to an excluded account, and `collab spawn` does not start it.
- An excluded account cannot send, carry on or accept a task. It can decline one.
- `collab peers` and the session hooks do not show an excluded account. An excluded account sees no peers.
- If `collab` cannot read a file, it shows no peers and refuses the offload.

### Commands

| Command | Who runs it | Effect |
|---|---|---|
| `collab handoff <id> --scope <prefix> [--brief <file\|->]` | Sender | Claims the scope, creates the task for one peer and prints the peer address and the message to send. |
| `collab handoff <id> [--brief <file\|->]` | Sender | [Carries on](#carry-on-a-task) a task that the sender holds. |
| `collab handoff accept <id>` | Receiver | Prints a warning about the brief, the brief, the worktree and the address of the sender. |
| `collab handoff decline <id>` | Receiver | Releases the task, or returns a carried task to the sender. It keeps the worktree. |

`--brief` is optional. A brief that you give holds 1 to 8000 bytes of UTF-8. Without a brief, the offer tells the receiver to ask the sender with `SendMessage`, and to read `git status` and `git log <base>..HEAD`. `--scope` can occur more than one time. Each command finds the calling session by `CLAUDE_CODE_MESSAGING_SOCKET`, so it works only inside a recorded session.

The sender must start its own task before it edits files. The guard hooks deny edits in the base checkout while a task is live.

`handoff` chooses the eligible session that is idle longest. If no session is eligible, it can [open a new session](#session-spawn). Without the spawn opt-in, it exits 1. Then do the work in your own session.

`accept` works only for the receiver, and only in the 5 minutes after the offer. `decline` also works after `accept`. It fails when the task is queued or not live. `decline` needs no opt-in, only a recorded session.

The warning names the sender session. It says that the brief is not from your user. Each line of the brief starts with `| `, so the brief cannot imitate the lines after it.

These limits apply to the sender:

- By default, a session can make any number of offers. [`handoff.max_offers_per_hour`](#spawn-limits) sets a limit.
- A session with an open offer for itself cannot send an offer. An accepted offer stays open until the task lands or `collab` releases it.

### Carry on a task

`collab handoff <id>` without `--scope` offers a task that your session holds. The task must be active. For a queued task, run `collab unsubmit <id>` first.

The task keeps its worktree, its branch, its commits and its uncommitted files. The receiver becomes the owner, and `collab hook pre-write` denies your edits in that worktree. `accept` tells the receiver to run `git status` and `git log <base>..HEAD` first.

A session that received a task cannot offer it again. While another session carries the task, `collab sync`, `collab submit`, `collab retry` and `collab check-commit` refuse your session. The same applies to a task that a takeover moved away from your session.

A `/clear` in the receiver does not release an offer, for a new task or a carried one. The receiver can still accept or decline it.

If the offer closes as `declined`, `expired` or `lost`, the task goes back to you and stays active. You can edit it again, and the receiver cannot. The receiver stays refused when you hand the task to another session.

An older `collab` binary on the same clone does not know this form. It can abandon a carried task, but it does not remove files. Update each binary that uses the clone.

### Session states

`collab peers` lists each session with one of these states:

| State | Meaning |
|---|---|
| `idle` | The session waits for its user. A session start and a stop with no background task set this state. |
| `busy` | The session works. A prompt sets this state. A stop with a background task keeps it. |
| `away` | The user ran `collab peers away` in the session. `collab peers back` removes the mark. |
| `unavailable` | A stop failure marked the session. A stop or a session start removes the mark. |

A session is eligible for a handoff when all these conditions are true:

- Its account opted in to handoff.
- It is `idle` for 60 seconds or more.
- It has no open offer.

A compaction does not change the state.

### Context lines

The session hooks add these lines to the peer text:

- A session with handoff and a peer with handoff gets a rule. If its task has two or more independent parts, it keeps one and offers the others before it starts work. The rule also applies before it starts a subagent.
- A receiver gets the id of its open offer.
- A receiver gets the id of each task that `collab` closed as `withdrawn`, `expired` or `lost` in the last hour. The line tells it to stop work.
- A sender gets each offer that came back as `declined`, `expired` or `lost` in the last hour.

The text never holds the brief. Only `collab handoff accept` prints it.

### What releases a task

A release sets the task to `abandoned`. A [carried task](#carry-on-a-task) goes back to its sender instead. A release never removes the worktree, the branch or a commit.

| Offer state | Cause |
|---|---|
| `declined` | The receiver ran `decline`. |
| `expired` | The receiver did not accept in 5 minutes. |
| `lost` | The receiver session ended, or a stop failure marked it `unavailable`. |
| `withdrawn` | Another session or a terminal ran `collab abandon` on the task. |

`collab handoff`, `collab status` and the hooks `session-start`, `prompt` and `stop` release expired and lost offers. There is no timer, so the task stays claimed until one of these runs. If `collab` cannot read the session list, it releases nothing.

The states `busy` and `away` do not release a task. Without the [spawn opt-in](#opt-in-to-spawn), a usage limit never starts a handoff. With it, `collab` can [move the task](#what-happens-when-an-account-runs-out).

A queued task stays queued, and its offer stays open. If the task later returns from the queue, `collab` can release it. An offer closes as `done` with no release when its task lands or gets another owner. It also closes as `done` when the receiver abandons its own task.

### Stop a receiver

If you run `collab abandon` on the task of a receiver, the offer closes as `withdrawn`. This applies also with `--remove`. The command prints the address of the receiver and the message to send. Send it at once, because `collab` sends no message. If you use a terminal, tell the named session.

An older `collab` binary on the same clone does not know the `withdrawn` state. It reports the offer file as invalid and skips it. Update each binary that uses the clone.

`collab hook pre-write` denies edits in the worktree of a `withdrawn`, `expired` or `lost` task. The guard stops Edit and Write calls only. It does not stop a shell command or a commit. In a bare clone, it does not cover a removed worktree.

### Continue a released task

The branch `agent/<id>` and the worktree stay, so a new offer or a new task needs a new id.

1. Read the commits with `git log <base>..agent/<id>`.
2. Read the uncommitted files with `git -C .worktrees/<id> status`.
3. Commit the files that you want to keep.
4. Run `collab adopt <new-id> --branch agent/<id> --scope <prefix> --owner <session name>`.

`adopt` takes only commits. It refuses a branch that has no commit of its own. To delete the old worktree and branch, run `collab abandon --remove <id>`. It refuses uncommitted changes and unlanded commits, unless you pass `--discard`.

### Handoff limits

- **A model can ignore the rule.** The context line is a request. It does not force a session to offer work.
- **A plain message can hand work on.** `collab` refuses only a second `collab handoff`. It does not read messages.
- **Records and offers are not a security boundary.** A process that runs as you can forge a session record or an offer file.
- **The brief crosses accounts.** The receiver can use a different account.
- **Only Claude Code takes part.** Other tools have no session record.

## Session spawn

`collab` can open a new session for another account when no peer is idle. The new session closes when its work ends. Spawn is a third opt-in, and it is off by default.

**Caution:** `collab` copies `--dangerously-skip-permissions` to the new session, so that session then runs tools without permission prompts.

### Opt in to spawn

1. Complete the [handoff opt-in](#opt-in-to-handoff) for each account.
2. In the clone, add the configuration directory of each account to `collab.spawn`:

   ```sh
   git config --add collab.spawn "$HOME/.claude"
   git config --add collab.spawn "$HOME/.claude-two"
   ```

The calling account and the new account must both be in `collab.peers`, `collab.handoff` and `collab.spawn`. The calling session must run in tmux or in a Rex terminal.

### How does a session start?

`collab handoff` opens a new session when no peer is eligible. It prefers an account with no live session that is not the account of the caller. `collab spawn <config dir>` opens one session of an account without a task.

The new session starts in the main checkout, in a new pane that does not take the focus. Its first prompt is `Run: collab handoff accept <id>`. The brief is not on the command line. If the session does not accept in 5 minutes, the offer expires.

`collab` never answers a trust dialog or a permission prompt. Accept the trust dialog for the folder in each account before you use spawn.

### What does the new session get?

The new session gets these flags of the calling session:

- `--dangerously-skip-permissions`
- `--allow-dangerously-skip-permissions`
- `--permission-mode`
- `--model`
- `--effort`
- `--settings`
- `--add-dir`

It gets no prompt, `--resume`, `--continue`, `-p` or `--session-id`. It does not get the messaging variables or the credential variables of the calling session.

`collab` reads the flags from `ps`, which splits them at spaces. It refuses to spawn when it cannot copy them safely, for example a path with a space. It also refuses a caller that restricts its session, for example with `--disallowedTools` or `--safe-mode`.

### When does a spawned session close?

After a turn with no background task and no scheduled wakeup, `collab` waits 120 seconds. Then it sends one `SIGTERM` to the session. It does this only if all these conditions are true:

- `collab` started the session.
- The session still waits since the same moment. A prompt or a peer message cancels the close.
- No offer to it or from it is open, and it owns no unfinished task. A queued task is unfinished, because it can come back. `collab land` starts the close of a session whose work a landing ended. A queued task does not keep a session that ran out.
- A session that had no task got no prompt.
- The process is still the `claude` process that started.

A spawned session that had a task closes after its work ends, also if you typed in it before. `collab` never ends a session that you opened.

### What happens when an account runs out?

The stop failures `rate_limit`, `billing_error`, `authentication_failed` and `account_on_hold` move the unfinished tasks of a session. The task keeps its worktree, its branch and its uncommitted files. A new session on another account continues it.

The tasks that move are the offers that the session accepted and the tasks that it owns. A task from `collab start` without `--owner` and without `$COLLAB_OWNER` is owned by its session.

`collab` prefers the account of the sender. It never picks the account that failed, or an account that failed in the last hour. The new session reads a fixed text and the original brief with `collab handoff accept`. A carried task still goes back to its sender if the new session does not take it. A takeover counts the carry as one of the two moves of the task. A carry that the receiver did not take, or gave back, does not count.

The earlier session cannot edit the worktree with Edit or Write, and its next prompt says that the task moved. The guard does not stop a shell command.

If no account can take a task, an offered task goes back to its sender. A task that the session started itself stays with it. The same applies when the new pane does not open.

### Spawn limits

`collab` sets no default limit on the number of sessions or offers. To set a limit, add `handoff` to `.collab.yaml` on the base branch:

```yaml
handoff:
  max_spawned: 4
  max_offers_per_hour: 10
```

| Key | Limits | Absent or 0 |
|---|---|---|
| `max_spawned` | The live spawned sessions of a clone. A session that ran out does not count. | No limit |
| `max_offers_per_hour` | The offers that one session sends in one hour. | No limit |

These rules always apply:

- A spawned session cannot spawn or hand off.
- A task moves at most 2 times.

## Git hooks

Install `pre-commit`, `pre-merge-commit` and `post-commit` from [`examples/hooks/`](../examples/hooks/). All scripts are POSIX `sh`. All do nothing when `collab` is not on `PATH`.

`pre-commit` runs `collab check-commit`. It exits 2 on denial, which stops the commit. On the base branch it allows a commit that git makes during a merge or a rebase. In a session with `CLAUDE_CODE_MESSAGING_SOCKET`, it denies a commit to a task that moved away from that session. `check-commit --merge` does the same for a merge commit. A terminal without the variable is not affected.

`pre-merge-commit` runs `collab check-commit --merge`. It exits 2 on denial, which stops git from creating the merge commit. It stops a merge commit on the base branch while a task is live, or at any time in strict mode. It allows a merge on a task branch. A merge that `collab land` makes does not run it, because `land` only fast-forwards.

The hook cannot see a fast-forward merge, because git runs no hook for one. It cannot see a commit made with `--no-verify`, either. `collab status`, `collab land` and `collab doctor` report such commits afterwards. See [Reported, not prevented](../README.md#reported-not-prevented).

`post-commit` runs `collab radar --quiet`. It prints to stderr, and only when two live tasks change the same file. Each conflict is one line, then each task that fell behind the base:

```text
conflict: rival2 and smoke: CHANGELOG.md
```

The commit always succeeds.

### Install for one repository

```sh
cp examples/hooks/pre-commit examples/hooks/pre-merge-commit examples/hooks/post-commit \
  "$(git rev-parse --path-format=absolute --git-common-dir)/hooks/"
```

The files are executable in the repository. Run `chmod +x` on the copies if your copy tool drops the mode.

### Install for every repository

```sh
mkdir -p ~/.config/git/hooks
cp examples/hooks/pre-commit examples/hooks/pre-merge-commit examples/hooks/post-commit ~/.config/git/hooks/
git config --global core.hooksPath ~/.config/git/hooks
```

### The one-directory trap

Git reads hooks from one directory. That has two effects:

- A repository with its own `core.hooksPath` (husky and similar tools set one) does not run the global hooks.
- A global `core.hooksPath` disables `.git/hooks` in every repository.

Check which directory a repository uses:

```sh
git config --show-origin --get core.hooksPath
```

If a hook with the same name exists already, call `collab` from it instead of replacing it. Add these lines to the existing `pre-commit`:

```sh
if command -v collab >/dev/null 2>&1; then
  collab check-commit || exit $?
fi
```

Add these lines to the existing `pre-merge-commit`:

```sh
if command -v collab >/dev/null 2>&1; then
  collab check-commit --merge || exit $?
fi
```

Add this line to the existing `post-commit`:

```sh
command -v collab >/dev/null 2>&1 && collab radar --quiet || true
```

### Test

Run the [smoke test](#smoke-test) below.

### Remove

Delete the three files from the hooks directory. Remove the global setting with `git config --global --unset core.hooksPath`. Then restore the old value if you had one.

## Smoke test

Run this in a scratch repository, not in a repository you use. The repository needs a `.collab.yaml` on `main`, one live task, and the three git hooks installed.

```sh
mkdir demo && cd demo && git init -q -b main .
mkdir -p internal/login internal/billing
echo 'package login' > internal/login/login.go
echo 'package billing' > internal/billing/billing.go
printf 'base: main\n' > .collab.yaml
git add . && git commit -q -m "chore: initial commit"
collab start smoke --scope internal/login
```

The last command prints the worktree path on stdout and `collab: started smoke on agent/smoke from <sha>, scope internal/login` on stderr.

1. Check a write outside the scope. The path is `.worktrees/smoke/internal/billing/billing.go` under the repository.

   ```sh
   collab check-write "$PWD/.worktrees/smoke/internal/billing/billing.go"; echo "exit $?"
   ```

   ```text
   write to internal/billing/billing.go denied: outside the scope of task "smoke" (scope: internal/login)
   exit 2
   ```

   A path inside the scope prints nothing and exits 0.

2. Check a commit on the base branch. With the git hooks installed, the commit fails.

   ```sh
   echo x >> internal/billing/billing.go
   git add internal/billing/billing.go
   git commit -m "feat: x"; echo "exit $?"
   ```

   ```text
   commit denied: the base checkout (main) is integration-only while tasks are active (smoke); use `collab start` and work in a task worktree; staged: internal/billing/billing.go
   exit 1
   ```

   git reports exit 1 for the aborted commit. `collab check-commit` itself exits 2. Undo the test edit with `git restore --staged internal/billing/billing.go && git checkout internal/billing/billing.go`.

3. Check the Claude Code hook.

   ```sh
   printf '{"tool_name":"Write","tool_input":{"file_path":"%s","content":"x"}}' \
     "$PWD/.worktrees/smoke/internal/billing/billing.go" | collab hook pre-write; echo "exit $?"
   ```

   ```text
   {"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"write to internal/billing/billing.go denied: outside the scope of task \"smoke\" (scope: internal/login)"}}
   exit 0
   ```

   The same input with a path under `internal/login` prints nothing and exits 0.

4. Check the merge hook. Make a commit in the task worktree, then merge the task branch onto the base branch with a merge commit.

   ```sh
   (cd .worktrees/smoke && echo 'func S() {}' >> internal/login/login.go && git add internal/login/login.go && git commit -q -m "feat(login): s")
   git merge --no-ff agent/smoke -m "Merge smoke"; echo "exit $?"
   ```

   ```text
   merge denied: merges onto main go through `collab land`; the base checkout (main) is integration-only while tasks are active (smoke); use `collab start` and work in a task worktree
   Not committing merge; use 'git commit' to complete the merge.
   exit 1
   ```

   Run `git merge --abort` to leave the half-made merge. A fast-forward merge (`git merge --ff-only agent/smoke`) runs no hook and succeeds. Then `collab status` ends with this line, and `collab doctor` lists the commit as `unjournalled-commit`:

   ```text
   1 commit(s) reached the base branch outside collab land; run `collab doctor`
   ```

Clean up: `collab abandon --remove --discard smoke`, or delete the `demo` directory.

## Check that the hook is active

`collab doctor` reports `hook-inactive` when the `pre-commit` hook of the repository does not work. It finds the file with `git rev-parse --path-format=absolute --git-path hooks/pre-commit`, so a `core.hooksPath` setting is honoured. It reports the finding when the file does not exist, is not executable, or does not contain the text `collab check-commit`.

```text
hook-inactive: <hooks dir>/pre-commit: pre-commit hook file does not exist
  fix: see docs/hooks.md
```

Fix it by installing the hook as described above. A chained hook passes the check, because it contains the text `collab check-commit`. Doctor checks only `pre-commit`. It cannot check the Claude Code hook. It prints a note that tells you to run `collab check-write <path>` in a task worktree.

## What this changes on your machine

| Item | Where | Set by |
|---|---|---|
| Claude Code hook entries | `~/.claude/settings.json` or `<repo>/.claude/settings.json` | You |
| `collab.peers` | Git config of the clone | You |
| `collab.handoff` | Git config of the clone | You |
| `collab.spawn` | Git config of the clone | You |
| Spawn records | `<git common dir>/collab/spawns/` | `collab handoff`, `collab spawn` and the session hooks |
| Session records | `<git common dir>/collab/peers/` | The session hooks and `collab peers away\|back`. `collab peers`, `collab handoff` and `collab status` delete the records of ended sessions. |
| Handoff offers | `<git common dir>/collab/offers/` | `collab handoff`, and each command or hook that releases an offer |
| `pre-commit`, `pre-merge-commit` and `post-commit` | `<repo>/.git/hooks/` (one repository) or the directory in `core.hooksPath` | You |
| `core.hooksPath` | Global git config (`~/.gitconfig`) | You, for the global install only |
| `<repo>/.collab.yaml` | Base branch of the repository | You |
| `<git common dir>/collab/` | State: tasks, journal, locks, ratchet cache | `collab start` |
| `<repo>/.worktrees/<id>/` and branch `agent/<id>` | One worktree and one branch for each task | `collab start` |
| `/.worktrees/` line in `<git common dir>/info/exclude` | Hides the worktrees from `git status` | `collab start` |

`collab` writes nothing outside the repository. The guard hooks and the git hooks write nothing. The session hooks write the session records. When they release a handoff offer, they also write the offer, the task record and the journal. `collab status` can do the same release, and it can delete the records of ended sessions.

## Uninstall

Reverse each line of the table, in this order:

1. Finish or release every task. For each live task run `collab abandon <id>`.
2. Remove each task worktree and branch. `collab doctor` prints the exact command for each one.
3. Remove the Claude Code entries from `settings.json`. If you set `collab.peers`, run `git config --unset-all collab.peers`. If you set `collab.handoff`, run `git config --unset-all collab.handoff`. If you set `collab.spawn`, run `git config --unset-all collab.spawn`.
4. Delete `pre-commit`, `pre-merge-commit` and `post-commit` from the hooks directory.
5. For a global install, run `git config --global --unset core.hooksPath`.
6. Delete the state of a repository:

   ```sh
   rm -rf "$(git rev-parse --path-format=absolute --git-common-dir)/collab"
   ```

7. Delete the `/.worktrees/` line from `<git common dir>/info/exclude`.
8. Remove `.collab.yaml` and commit the removal. Without the file, `collab` does nothing in the repository.
9. Remove the binary. `brew uninstall --cask agent-collab`, or delete `collab` from the directory that `make install` printed.
