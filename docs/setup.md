# Setup

This page prepares a machine and a repository. Only the first two sections are necessary. The hooks, the account opt-ins and the status line are optional.

## Install

Requirements: macOS or Linux, and git 2.43 or later (tested on 2.43 and 2.47; older versions reject an option that the landing checks need). Go is needed only for a source build.

On an older git, every command stops with `collab: git <x.y> found; collab needs git 2.43 or later`. The exceptions are the hook commands, `version`, `help`, `doctor`, `statusline` and `<command> --help`. `collab doctor` reports the problem as a `git-version` finding.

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

## Configure a repository

Commit a `.collab.yaml` file to the base branch. A repository without the file sees no change in behaviour. Complete files to copy: [examples/collab/minimal.collab.yaml](../examples/collab/minimal.collab.yaml) and [examples/collab/go.collab.yaml](../examples/collab/go.collab.yaml).

```yaml
base: main                      # branch that tasks land on; default main
gates: ["make check"]           # commands that must pass on the rebased tree
shared: ["CHANGELOG.md"]        # paths that several scopes can touch
generated:                      # paths that a command rewrites, never merged by hand
  - path: go.sum
    regenerate: "go mod tidy"
ratchet: ["deadcode ./..."]     # a new output line fails the landing
keep: ["node_modules/"]         # path prefixes whose ignored files survive worktree removal
gate_timeout: 45m               # limit for each gate, regenerate and ratchet run; 0 or absent: no limit
artifacts: ["build/reports"]    # paths that a rejected task keeps from its landing tree
strict: true                    # base checkout is integration-only even with no live task; default false
reuse_green: shadow             # off, shadow or on; default off
require_green: true             # submit needs a green record; default false
protect: ["deploy/"]            # paths that a task changes only with approval; default none
verify_ahead: off               # off or auto; default off
log_retention: 50               # newest gate logs and rejected directories to keep; 0 keeps all
extra_gates:                    # named gates for tasks that ask for them
  bench: "make bench"
gate_paths:                     # paths that require an extra gate
  - gate: bench
    paths: ["internal/queue"]
handoff:                        # caps on handoff and spawn; 0 or absent means no limit
  max_spawned: 4
  max_offers_per_hour: 10
  close_idle_after: 30m       # close idle spawned sessions with unfinished work
intake:                         # rules for `collab intake --adopt`
  - pattern: "agent/*"
    scope: ["internal/login"]
    max: 5
```

Every key is optional. The [configuration keys](reference.md#configuration-keys) table lists each type and default.

### Which values are errors?

A `protect`, `keep`, `artifacts` or `shared` path, and each `generated` path, must be a valid repository-relative path. A value of the wrong type or an out-of-range value is a parse error that names the key.

An unknown key is a warning, not an error. The rest of the file still applies, so an older binary reads a newer file. The warning reads `.collab.yaml: line <n>: unknown key "<key>" is ignored`. `collab status` prints it at the top of its output, and in `config_warnings` of `--json`. The hooks print it on stderr. `collab doctor` reports it as `config-warning`. A syntax, type or value error is not a warning. The hooks deny on it. See [A broken `.collab.yaml`](hooks.md#a-broken-collabyaml).

### Which branch is the base?

`start` fixes the base branch for the task and records it. All live tasks share one base. While any task is live, `start` uses that base. Otherwise it reads `base` from the `.collab.yaml` in the checkout where you run it. The base branch must exist locally, must not be an `agent/` branch, and its own `.collab.yaml` must name it as `base`. `submit`, `sync` and the hooks read the config from the recorded base branch. They never read the copy in a task worktree, so a task cannot widen its own scope.

### Strict mode

`strict: true` makes the base checkout integration-only at all times. Without it, the hooks deny writes and commits in the base checkout only while a task is live. In strict mode they deny them with no task live, too. The hooks read `strict` from the committed `.collab.yaml` on the base branch. An uncommitted edit of the file in the working tree does not turn it off. The value must be `true` or `false`.

In a strict repository, a write in the base checkout is denied with this text:

```text
write to internal/login/login.go denied: this repository runs in strict mode: the base checkout (main) is integration-only; start work with `collab start <id> --scope <prefix>` and use the task worktree
```

## Install the guard and git hooks

The hooks deny a bad write or commit early. Without them, `submit` and `land` still check the scope of each task.

1. Copy the `hooks` entry of [`examples/hooks/claude-settings.json`](../examples/hooks/claude-settings.json) into your Claude Code settings. See [Claude Code hook](hooks.md#claude-code-hook).
2. Copy the git hooks into the clone:

   ```sh
   cp examples/hooks/pre-commit examples/hooks/pre-merge-commit examples/hooks/post-commit \
     "$(git rev-parse --path-format=absolute --git-common-dir)/hooks/"
   ```

3. Run the [smoke test](hooks.md#smoke-test).

## Opt in to sessions

Claude Code sessions in one clone can see each other, hand work over and open new sessions. Each step needs the step before it, and all are off by default.

| Git config key of the clone | Permits |
|---|---|
| `collab.peers` | The session sees its peers and their claims. |
| `collab.handoff` | The session sends and accepts tasks. |
| `collab.spawn` | `collab` opens new sessions and moves work when an account runs out. |

Each value is the configuration directory of one account. [Sessions](sessions.md#set-up) has the steps and the session hooks.

## Limit the accounts that can take work

Two files limit the accounts that can take work from a repository. Both are outside every repository, so a task branch cannot widen them. Without the files, every opted-in account can take work.

| File | Owner |
|---|---|
| `~/.config/claude-switcher/config.yaml`, or the path in `CLAUDE_SWITCHER_CONFIG` | [claude-switcher](https://github.com/lukaszraczylo/claude-switcher) |
| `~/.config/collab/offload.yaml` | You, for `collab` |

An account with `paths` in the claude-switcher config can take offloaded work only in those directories. The limit covers handoff, spawn and the session list. It does not stop `start`, `adopt` or `intake`. To lift the limit, name the account in `unconfined` in `~/.config/collab/offload.yaml`.

A rule in the same file names the accounts for a directory. The rule that is nearest to the main checkout applies:

```yaml
rules:
  - path: ~/work
    accounts: [default, work]
unconfined: [personal]
```

In `offload.yaml`, `default` names `$HOME/.claude`. Each other name must be an account of the claude-switcher config. A rule with `accounts: []` allows no account. An unknown key, a rule without `accounts`, two rules for one directory or an empty file is an error.

The limit applies as follows:

- `collab handoff` does not offer a task to an excluded account, and `collab spawn` does not start it.
- An excluded account cannot send, carry on or accept a task. It can decline one.
- `collab` checks the account in `CLAUDE_CONFIG_DIR` and the account that it recorded for the session.
- A takeover does not move a task to or from an excluded account.
- `collab peers` and the session hooks do not show an excluded account. An excluded account sees no peers.
- If `collab` cannot read a file, it shows no peers and refuses the offload. An empty claude-switcher config is an error. A missing `CLAUDE_SWITCHER_CONFIG` file is also an error.

`collab` ignores a rule whose path does not exist, so check the spelling of each path.

## Status line

`collab statusline` shows the state of the repository in the Claude Code status line, for example `collab: 1 rejected | landing fix-login gates 3m | queue 2 | 3 tasks | sessions 2 busy 1 idle`. It shows only non-zero parts, and `collab: idle` when all parts are zero. It fits the terminal width minus 4 columns and drops the last parts first. The parts are: rejected, conflicting and held tasks, the landing in progress, unreadable tasks, the queue, waiting offers, live tasks and sessions. It changes nothing. Outside a `collab` repository, it prints nothing.

To install it, run `collab statusline install`. It writes `.claude/settings.local.json` of the main checkout. With `--global`, it writes `settings.json` of `CLAUDE_CONFIG_DIR`, else `$HOME/.claude`, for all repositories. It keeps the other keys, and another status line stays unless you pass `--force`. A local install also stops when the project or account settings have another status line. The command does not add `.claude/settings.local.json` to `.gitignore`. It adds this key:

```json
"statusLine": {
  "type": "command",
  "command": "collab statusline",
  "refreshInterval": 5
}
```

The `refreshInterval` value is in seconds. It updates the line while the session is idle. If you set `padding`, the line can wrap on a narrow terminal.

The command prints the path of the file that it changed. A second run prints `unchanged <path>`. In a bare repository, use `--global`.
