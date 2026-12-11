# Hooks

Three hooks connect `collab` to your editor tool and to git. All three are optional. Without them, `collab submit` and `collab land` still check the scope of every task. The hooks only warn earlier.

| Hook | File | Runs | Does |
|---|---|---|---|
| Claude Code `PreToolUse` | [`examples/hooks/claude-settings.json`](../examples/hooks/claude-settings.json) | Before the Edit and Write tools | Denies a write outside the task scope. |
| git `pre-commit` | [`examples/hooks/pre-commit`](../examples/hooks/pre-commit) | Before each commit | Denies a commit outside the task scope, and any commit on the base branch while tasks are live. |
| git `post-commit` | [`examples/hooks/post-commit`](../examples/hooks/post-commit) | After each commit | Prints conflicts between live tasks. |

Each hook acts only in a repository with a `.collab.yaml` file and at least one live task. Everywhere else it allows the action.

All hooks fail open. On an internal error they print a one-line warning and allow the action. A tool problem never blocks an editor or a commit.

## Claude Code hook

The hook runs `collab hook pre-write`. Claude Code sends the tool call as JSON on stdin. The command reads `tool_input.file_path`, checks it against the task scope, and prints a decision on stdout.

If the path is outside the scope, the command exits 0 and prints one JSON line:

```json
{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"write to internal/billing/billing.go denied: outside the scope of task \"smoke\" (scope: internal/login)"}}
```

If the write is allowed, the command prints nothing and exits 0. It also prints nothing when the input is not JSON or has no `file_path`.

The hook covers the Edit and Write tools only. A shell command that edits a file bypasses it. `collab submit` and `collab land` catch those edits later.

### Install

Copy the `hooks` entry of [`examples/hooks/claude-settings.json`](../examples/hooks/claude-settings.json) into one of these files:

- `~/.claude/settings.json` applies to every project (user scope).
- `<repo>/.claude/settings.json` applies to one repository and can go into git (project scope).

The complete minimal file:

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
      }
    ]
  }
}
```

The command does nothing when `collab` is not on `PATH`.

### Chain with an existing hook

Add the entry to the existing `PreToolUse` array. If the array has an `Edit|Write` matcher already, add the `collab` command to the inner `hooks` array of that entry instead.

### Test

Run the [smoke test](#smoke-test) below.

### Remove

Delete the entry from `settings.json`.

## Git hooks

Install `pre-commit` and `post-commit` from [`examples/hooks/`](../examples/hooks/). Both scripts are POSIX `sh`. Both do nothing when `collab` is not on `PATH`.

`pre-commit` runs `collab check-commit`. It exits 2 on denial, which stops the commit. On the base branch it allows a commit that git makes during a merge or a rebase.

`post-commit` runs `collab radar --quiet`. It prints to stderr, and only when two live tasks change the same file. Each conflict is one line, then each task that fell behind the base:

```text
conflict: rival2 and smoke: CHANGELOG.md
```

The commit always succeeds.

### Install for one repository

```sh
cp examples/hooks/pre-commit examples/hooks/post-commit "$(git rev-parse --path-format=absolute --git-common-dir)/hooks/"
```

The files are executable in the repository. Run `chmod +x` on the copies if your copy tool drops the mode.

### Install for every repository

```sh
mkdir -p ~/.config/git/hooks
cp examples/hooks/pre-commit examples/hooks/post-commit ~/.config/git/hooks/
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

Add this line to the existing `post-commit`:

```sh
command -v collab >/dev/null 2>&1 && collab radar --quiet || true
```

### Test

Run the [smoke test](#smoke-test) below.

### Remove

Delete the two files from the hooks directory. Remove the global setting with `git config --global --unset core.hooksPath`. Then restore the old value if you had one.

## Smoke test

Run this in a scratch repository, not in a repository you use. The repository needs a `.collab.yaml` on `main`, one live task, and the two git hooks installed.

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

Clean up: `collab abandon smoke`, then `git worktree remove .worktrees/smoke` and `git branch -D agent/smoke`, or delete the `demo` directory.

## What this changes on your machine

| Item | Where | Set by |
|---|---|---|
| Claude Code hook entry | `~/.claude/settings.json` or `<repo>/.claude/settings.json` | You |
| `pre-commit` and `post-commit` | `<repo>/.git/hooks/` (one repository) or the directory in `core.hooksPath` | You |
| `core.hooksPath` | Global git config (`~/.gitconfig`) | You, for the global install only |
| `<repo>/.collab.yaml` | Base branch of the repository | You |
| `<git common dir>/collab/` | State: tasks, journal, locks, ratchet cache | `collab start` |
| `<repo>/.worktrees/<id>/` and branch `agent/<id>` | One worktree and one branch for each task | `collab start` |
| `/.worktrees/` line in `<git common dir>/info/exclude` | Hides the worktrees from `git status` | `collab start` |

`collab` writes nothing outside the repository. The hooks write nothing.

## Uninstall

Reverse each line of the table, in this order:

1. Finish or release every task. For each live task run `collab abandon <id>`.
2. Remove each task worktree and branch. `collab doctor` prints the exact command for each one.
3. Remove the Claude Code entry from `settings.json`.
4. Delete `pre-commit` and `post-commit` from the hooks directory.
5. For a global install, run `git config --global --unset core.hooksPath`.
6. Delete the state of a repository:

   ```sh
   rm -rf "$(git rev-parse --path-format=absolute --git-common-dir)/collab"
   ```

7. Delete the `/.worktrees/` line from `<git common dir>/info/exclude`.
8. Remove `.collab.yaml` and commit the removal. Without the file, `collab` does nothing in the repository.
9. Remove the binary. `brew uninstall --cask agent-collab`, or delete `collab` from the directory that `make install` printed.
