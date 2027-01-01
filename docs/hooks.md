# Hooks

Hooks connect `collab` to your editor tool and to git. All of them are optional. Without them, `collab submit` and `collab land` still check the scope of every task. The guard hooks only deny earlier. The session hooks tell Claude Code sessions about each other.

| Hook | File | Runs | Does |
|---|---|---|---|
| Claude Code `PreToolUse` | [`examples/hooks/claude-settings.json`](../examples/hooks/claude-settings.json) | Before the Edit, Write and NotebookEdit tools | Denies a write outside the task scope, and in the worktree of a [withdrawn handoff](sessions.md#stop-a-receiver). |
| Claude Code `PreToolUse` | The same file, second entry | Before the Agent, Bash and EnterWorktree tools | Denies a worktree that is made outside `collab start`. |
| Claude Code session hooks | The same file, five more events | At session start, prompt, stop, stop failure and end | Lists the other sessions and their claimed paths, and releases handoff offers. See [Session peers](sessions.md#session-peers) and [Session handoff](sessions.md#session-handoff). |
| git `pre-commit` | [`examples/hooks/pre-commit`](../examples/hooks/pre-commit) | Before each commit | Denies a commit outside the task scope, and any commit on the base branch while tasks are live or in strict mode. A resolved merge of the base on a task branch can commit the paths that the base brings in unchanged. |
| git `pre-merge-commit` | [`examples/hooks/pre-merge-commit`](../examples/hooks/pre-merge-commit) | Before git creates a merge commit | Denies a merge commit on the base branch while a task is live, or always in strict mode. |
| git `post-commit` | [`examples/hooks/post-commit`](../examples/hooks/post-commit) | After each commit | Prints conflicts between live tasks. |

Each guard hook acts only in a repository with a `.collab.yaml` file. The git `pre-commit` and `pre-merge-commit` hooks also act in a clone that uses `collab` when only `HEAD` holds the file, so a `git rm` of the file does not switch them off. By default it also needs at least one live task; the worktree hook is the exception and acts with no live task too. With `strict: true` in `.collab.yaml` on the base branch, the hooks deny writes and commits in the base checkout when no task is live. Everywhere else the hooks allow the action. The hooks read `strict` from the base branch, never from the edited `.collab.yaml` in the working tree.

On an internal error, such as a git failure, the hooks fail open. They print a one-line warning and allow the action. A tool problem never blocks an editor or a commit.

A task record that `collab` cannot decode is such an error. No scope is checked until the file is repaired. See [A task file cannot be decoded](operations.md#a-task-file-cannot-be-decoded).

One case fails closed: a `.collab.yaml` on the base tip that does not parse. See [A broken `.collab.yaml`](#a-broken-collabyaml).

The hooks print each unknown-key warning of `.collab.yaml` on stderr as `collab: warning: .collab.yaml: line <n>: unknown key "<key>" is ignored`. The warning does not change the decision.

The session hooks never deny. [Session peers](sessions.md#session-peers) has their rules.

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

The coordinator approves the task with `collab scope add <id> --allow-protected`. The next call of the hook reads the approval. See [Protected paths](running.md#protected-paths).

## Harnesses without pre-edit hooks

This repository ships an editor hook for Claude Code only. For omp, kilo, opencode, goose and plain shells, treat every write as unchecked. The write reaches the disk before any check runs.

Two parts still cover it:

- The git `pre-commit` hook runs `collab check-commit`. It denies a commit with a path outside the scope, a commit on the base branch while tasks are live, and a commit that changes a protected path without approval.
- The merge queue runs the same scope check at `collab submit` and at `collab land`.

The hook denies at commit time, not at write time. An agent finds out about an out-of-scope edit only when it commits. A `git commit --no-verify` skips the hook, and the queue then catches the path at `submit`.

Install the global git hooks from [`examples/hooks`](../examples/hooks/) for these harnesses. They cover every repository on the machine, and an agent that works in a task worktree gets the check without any per-harness setup. See [Install for every repository](#install-for-every-repository) and [The one-directory trap](#the-one-directory-trap). Check the result with `collab doctor`, which reports `hook-inactive` when the `pre-commit` hook is missing.

## Claude Code hook

The hook runs `collab hook pre-write`. Claude Code sends the tool call as JSON on stdin. The command reads `tool_input.file_path` (`tool_input.notebook_path` for NotebookEdit), checks it against the task scope, and prints a decision on stdout. The command reads the scope at each call, so a change from `collab scope add` or `collab scope rm` applies to the next write.

If the path is outside the scope, the command exits 0 and prints one JSON line:

```json
{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"write to internal/billing/billing.go denied: outside the scope of task \"smoke\" (scope: internal/login); run `collab scope add smoke <prefix>`, or leave the file to its holder"}}
```

If the write is allowed, the command prints nothing and exits 0. It also prints nothing when the input has neither path. When the input is not JSON, it prints a warning on stderr and allows the call.

The hook reads an input of up to 64 MiB and denies a larger one. The hook covers the Edit, Write and NotebookEdit tools only. A shell command that edits a file bypasses it. `collab submit` and `collab land` catch those edits later.

### Worktree hook

The second entry runs `collab hook pre-worktree`. It stops a session that makes its own worktrees in a repository that uses `collab`. Such worktrees have no scope, and the merge queue does not see their branches. To bring such a branch into the queue, run `collab adopt`. See [Adopt a branch](running.md#adopt-a-branch).

It denies three tool calls:

| Tool | Denied call |
|---|---|
| Agent (older name: Task) | `isolation` is `worktree`. |
| EnterWorktree | The call creates a worktree. A call with `path`, which enters an existing worktree, is allowed. |
| Bash | The command runs `git worktree add` without `--detach` or `-d`. |

The hook acts when `.collab.yaml` is committed on the base branch of the live tasks, or on the checked-out branch when no task is live. It needs no live task: the first agent of a new batch is denied too.

For a Bash command it reads `cwd` from the hook input and follows `cd <dir>`, `pushd <dir>` and `git -C <dir>` to find the repository. After `popd` it also checks each directory that a `pushd` left. It also keeps the old directory when the shell can reject a `pushd`, for example when the target is not a directory. It keeps the old directory when `||` can skip a `cd` or `pushd`. It also keeps the old directory after `! cd`, and after a `cd` to a directory that does not exist when `&&` does not follow and no command before it can create the directory. `cd -`, `pushd -`, `cd ~-` and `cd "$OLDPWD"` go to the previous directory. The hook knows that directory only when a `cd` to a directory that exists comes before, with no command except `cd`, `pushd` and `git` between them. If not, it reads the previous directory as the directory that the command starts in, and it still checks the current directories. `git -C "$OLDPWD"` follows the same rule. If it cannot read a directory, for example `$(mktemp -d)` or an unset variable, it stays on, so write a literal path or use `--detach`. It sees `git` with a full path, after `if`, `elif`, `while` and `until`, after the wrappers `env`, `nice`, `nohup`, `sudo`, `timeout`, `gtimeout` and `xargs`, inside a backquoted substitution, and across a backslash line continuation. It also sees it after the wrappers `setsid`, `stdbuf`, `ionice` and `caffeinate`, after `builtin command`, `command -p`, `time -p` and `coproc`, and after the first `find -exec` that runs `git`. It drops redirections and their targets, such as `2>/dev/null`, `&>log`, `<in` and `{fd}>log`, before and between words. It skips comments. It expands a variable when the command line shows its value. Text in quotes and in a heredoc is not a command, so a commit message that names `git worktree add` passes. A detached worktree for a check passes: `git worktree add --detach <path>`. So does a help request with `-h` or `--help`.

The deny response, one JSON line:

```json
{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"`git worktree add` denied: this repository uses collab; run `collab start <id> --scope <prefix>` and work in the path that it prints; a throwaway `git worktree add --detach` is allowed; write a literal path in `cd` and `git -C`, because the guard stays on for a directory that it cannot read"}}
```

The hook is a guard rail. It does not see these commands:

- A command inside `bash -c "..."`, `env -S "..."`, `eval`, a script file or a shell variable.
- A word that an expansion builds, for example `git worktree ${x:-add}`.
- An unquoted substitution between the words, for example `git $(true) worktree add` or `git > >(cat) worktree add`.
- A wrapper that is not named above, for example `flock`, `doas`, `chrt` or `unbuffer`.
- `command -- git` and `exec -a <name> git`.
- `find` with a second `-exec` that runs `git`, or with a wrapper between `-exec` and `git`.

After a wrapper, the hook reads the first `git` word. So it also denies `nohup echo git worktree add`.

### Install

Run `collab hooks install`. It merges the hooks of [`examples/hooks/claude-settings.json`](../examples/hooks/claude-settings.json), which the binary carries, into `settings.json` of `CLAUDE_CONFIG_DIR`, else `~/.claude`. With `--local`, it writes `.claude/settings.local.json` of the main checkout instead. With `--dry-run`, it prints the changes and makes none.

The command keeps all other keys and hooks. It updates an older `collab` entry and adds no second one. A command that calls `collab` by a path stays as written. It widens a matcher only when the entry holds nothing but that `collab` hook. A `collab hook` call inside a longer command stays as it is. Text in a comment or an `echo` does not count as a call. The command stops on a file that is not valid JSON, and it follows a symlink.

To install by hand, copy the `hooks` entry of the sample file into one of these files:

- `~/.claude/settings.json` applies to every project (user scope).
- `<repo>/.claude/settings.json` applies to one repository and can go into git (project scope).

The complete file for the two guard hooks:

```json
{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Edit|Write|NotebookEdit",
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

Each command does nothing when `collab` is not on `PATH`. The two `PreToolUse` entries are independent: install one or both. The sample file also has the five session hooks. They do nothing until you [opt in](sessions.md#opt-in). The worktree hook runs before every Bash call. It starts no git process unless the command holds the word `worktree`.

### Chain with an existing hook

Add each entry to the array of the same event. If the array has an `Edit|Write|NotebookEdit` matcher already, add the `collab` command to the inner `hooks` array of that entry instead. If you installed the `Edit|Write` matcher before, add `NotebookEdit` to it.

### Test

Run the [smoke test](#smoke-test) below.

### Remove

Delete the entries that run `collab hook` from the settings file that you installed into. `collab` has no command for this. Keep the entries of other tools.

## Session peers

The session hooks record each session and list its peers. See [Session peers](sessions.md#session-peers).

## Session handoff

One session offers a task to an idle session. See [Session handoff](sessions.md#session-handoff).

## Session spawn

`collab` opens a session when no peer is idle. See [Session spawn](sessions.md#session-spawn).

## Git hooks

Install `pre-commit`, `pre-merge-commit` and `post-commit` from [`examples/hooks/`](../examples/hooks/). All scripts are POSIX `sh`. All do nothing when `collab` is not on `PATH`. The binary carries them, so `collab hooks install --git` needs no copy of this repository.

`pre-commit` runs `collab check-commit`. It exits 2 on denial, which stops the commit. On the base branch it allows a commit that git makes during a merge or a rebase. In a session with `CLAUDE_CODE_MESSAGING_SOCKET`, it denies a commit to a task that moved away from that session. `check-commit --merge` does the same for a merge commit. A terminal without the variable is not affected.

`pre-merge-commit` runs `collab check-commit --merge`. It exits 2 on denial, which stops git from creating the merge commit. It stops a merge commit on the base branch while a task is live, or at any time in strict mode. It allows a merge on a task branch. A merge that `collab land` makes does not run it, because `land` only fast-forwards.

The hook cannot see a fast-forward merge, because git runs no hook for one. It cannot see a commit made with `--no-verify`, either. `collab status`, `collab land` and `collab doctor` report such commits afterwards. See [Reported, not prevented](operations.md#reported-not-prevented).

`post-commit` runs `collab radar --quiet`. It prints to stderr, and only when two live tasks change the same file. Each conflict is one line, then each task that fell behind the base:

```text
conflict: rival2 and smoke: CHANGELOG.md
```

The commit always succeeds. During a rebase that `collab land` or `collab verify` runs, `collab radar --quiet` prints nothing: the rebase sets the git config `collab.landing`.

### Install for one repository

```sh
collab hooks install --git
```

It writes into the hooks directory that git uses for the repository, so it honours `core.hooksPath`, linked worktrees and bare layouts. A hook that runs the `collab` command of that hook already stays; `pre-merge-commit` needs `--merge`. A comment or `echo` text does not count. A hook of another tool stops the whole install and stays: the command prints the lines to [add to it](#the-one-directory-trap). `--force` replaces it. `--dry-run` prints the changes and makes none.

To install by hand:

```sh
cp examples/hooks/pre-commit examples/hooks/pre-merge-commit examples/hooks/post-commit \
  "$(git rev-parse --path-format=absolute --git-common-dir)/hooks/"
```

The files are executable in the repository. Run `chmod +x` on the copies if your copy tool drops the mode.

### Install for every repository

```sh
collab hooks install --git --global
```

It writes the hooks into `~/.config/git/hooks` and sets the global `core.hooksPath` to that directory. If the global or system `core.hooksPath` is set already, it writes into that directory and keeps the setting. It stops when that value is a relative path. `--force` and `--dry-run` work as for one repository.

To install by hand:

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
   write to internal/billing/billing.go denied: outside the scope of task "smoke" (scope: internal/login); run `collab scope add smoke <prefix>`, or leave the file to its holder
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
   {"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"write to internal/billing/billing.go denied: outside the scope of task \"smoke\" (scope: internal/login); run `collab scope add smoke <prefix>`, or leave the file to its holder"}}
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
