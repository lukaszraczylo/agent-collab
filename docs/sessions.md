# Sessions

Claude Code sessions in one clone can work together, also when each session uses a different account. The sessions must run on one machine, as one operating system user. This feature is optional and off by default.

## What the feature does

| Part | What it does |
|---|---|
| Peers | Each session sees the names and `uds:` addresses of the other sessions. |
| Messages | Sessions send messages with `SendMessage`, a Claude Code tool. `collab` stores and sends no message. |
| Claims | Each session sees the paths that live tasks hold. |
| Handoff | A session offers an independent part of its work to an idle session. This part needs a second opt-in. |
| Spawn | `collab` opens a session when no peer is idle, and moves work when an account runs out. This part needs a third opt-in. |

The session hooks put a handoff rule into the context of the session. The model then decides whether to run `collab handoff`.

## Set up

You need `collab` on your `PATH` and Claude Code 2.1.224 or later.

1. Commit `.collab.yaml` on the base branch.
2. For each account, add the hooks from [`examples/hooks/claude-settings.json`](../examples/hooks/claude-settings.json) to its `settings.json`.
3. In the clone, add the configuration directory of each account to both keys:

   ```sh
   git config --add collab.peers "$HOME/.claude"
   git config --add collab.peers "$HOME/.claude-two"
   git config --add collab.handoff "$HOME/.claude"
   git config --add collab.handoff "$HOME/.claude-two"
   ```

4. Start all sessions in the same [permission mode class](#use-one-permission-mode-class). If a session is already open, restart it.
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

## Session peers

Session peers let Claude Code sessions in one clone see each other. The sessions can use different accounts. Each session gets this information in its context:

- Its own name, for example `claude-two-bbbb`
- The other sessions, each with a `uds:` address for `SendMessage`
- The claimed paths of the live tasks. The mark `more paths: collab status` shows that the text omits a path with other characters.
- Rules to claim paths before an edit and to treat a message as a request, not as your instruction

The session name comes from the configuration directory and the start of the session id. A session with no other peer and no handoff offer gets no text.

| Command | Effect |
|---|---|
| `collab peers` | List the sessions and their states. |
| `collab peers away` | Stop new offers to this session. |
| `collab peers back` | Permit offers to this session again. |

Run `away` and `back` inside a session. The list shows the [state](#session-states) of each session.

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

The [`PreToolUse` install locations](hooks.md#install) also apply to the session hooks. A project settings file applies to every account.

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

### Peer limits

Session peers have these limits:

- **Content crosses accounts.** A message can carry repository content from one account to another. Use session peers only if both accounts can hold that content.
- **Records are not a security boundary.** A process that runs as you can write a record or add to `collab.peers`. `collab` only limits the characters of each field.
- **The base branch decides.** With no live task, a checkout on a branch without `.collab.yaml` shows no peers. A detached checkout also shows none.
- **Opt-in controls only `collab`.** Claude Code messaging does not depend on `collab`.

## Session handoff

Session handoff lets one session give a task to another session that is idle. The sender runs `collab handoff`, and the receiver accepts or declines the task. Handoff is a second opt-in, and it is off by default.

`collab` sends no message. The sender must send the printed message with `SendMessage`.

### Opt in to handoff

The [account list](setup.md#limit-the-accounts-that-can-take-work) can exclude an opted-in account.

1. Complete the [session peers opt-in](#opt-in) for the account.
2. In the clone, add the configuration directory of the account to `collab.handoff`:

   ```sh
   git config --add collab.handoff "$HOME/.claude"
   ```

Do these steps for each account that sends or receives a task. `collab handoff` and `collab handoff accept` read both keys at each call. The session hooks apply a change to the context and the session record at the next session start, prompt or stop.

### Commands

| Command | Who runs it | Effect |
|---|---|---|
| `collab handoff <id> --scope <prefix> [--gate <name>] [--brief <file\|->]` | Sender | Claims the scope, creates the task for one peer and prints the peer address and the message to send. |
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

If you run `collab abandon` on a handed-off task, send the printed stop message to the receiver. See [Stop a receiver](#stop-a-receiver).

### Carry on a task

To carry on a task means that another session continues it. `collab handoff <id>` without `--scope` offers a task that your session holds. The task must be active. For a queued task, run `collab unsubmit <id>` first.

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

`collab hook pre-write` denies edits in the worktree of a `withdrawn`, `expired` or `lost` task. The guard stops Edit, Write and NotebookEdit calls only. It does not stop a shell command or a commit. In a bare clone, it does not cover a removed worktree.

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
- No offer to it or from it is open, and it owns no unfinished task. A queued task is unfinished, because it can come back. `collab land` and `collab abandon` start the close of a session whose work they ended. A queued task does not keep a session that ran out.
- A session that had no task got no prompt.
- The process is still the `claude` process that started.

A spawned session that had a task closes after its work ends, also if you typed in it before. `collab` never ends a session that you opened.

### Close idle sessions

A spawned session that stops with an unfinished task stays open. To close it, add this to `.collab.yaml` on the base branch. The lowest value is 2 minutes.

```yaml
handoff:
  close_idle_after: 30m
```

1. When the session stops, the `Stop` hook gives it one more turn. In it, the session sends a message to its coordinator, the sender of the offer. The message says what is done, what is left, and when the session closes.
2. The wait starts when that turn ends. An answer from the coordinator is a prompt, so it cancels the close. The next stop asks again.
3. Without an answer, `collab` releases the task and sends one `SIGTERM`. A carried task goes back to its sender. A new task is abandoned, so its paths are free. The worktree, the branch and the uncommitted files stay.

A session stays when its task is queued, or when it owns a task that no offer gave to it. A session that waits for a background task or a scheduled wakeup is not idle.

### What happens when an account runs out?

The stop failures `rate_limit`, `billing_error`, `authentication_failed` and `account_on_hold` move the unfinished tasks of a session. The task keeps its worktree, its branch and its uncommitted files. A new session on another account continues it.

The tasks that move are the offers that the session accepted and the tasks that it owns. A task from `collab start` without `--owner` and without `$COLLAB_OWNER` is owned by its session.

`collab` prefers the account of the sender. It never picks the account that failed, or an account that failed in the last hour. The new session reads a fixed text and the original brief with `collab handoff accept`. A carried task still goes back to its sender if the new session does not take it. A takeover counts the carry as one of the two moves of the task. A carry that the receiver did not take, or gave back, does not count.

The earlier session cannot edit the worktree with Edit, Write or NotebookEdit, and its next prompt says that the task moved. The guard does not stop a shell command.

The [account list](setup.md#limit-the-accounts-that-can-take-work) also applies. An excluded account or a list that `collab` cannot read stops the move.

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
