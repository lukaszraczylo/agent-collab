# Security policy

## Report a vulnerability

Use GitHub private vulnerability reporting. Open the repository on GitHub, select the Security tab, then select "Report a vulnerability". Do not open a public issue for a vulnerability.

Include the `collab version` output, your git version, the `.collab.yaml` file, and the steps that reproduce the problem.

## Scope

In scope:

- A task branch changes the commands that `collab land` runs. The base branch must decide them.
- A task widens its own scope, or skips a landing check, without a waiver.
- `collab` reads or writes a path outside the repository and its state directory, `<git common dir>/collab/`.
- A crafted path, branch name, task id or config value makes `collab` run an unintended command or git option.

Out of scope:

- Code that runs because you listed it in `gates`, `ratchet` or `regenerate` in `.collab.yaml` on the base branch. That is the design.
- A process that runs as you and changes the base branch, the state directory, the hooks, or commits with `--no-verify`. See the trust model below.
- A bypass of the hooks by a process that runs as the same user. The hooks are advisory.
- Problems in git, Claude Code, or other tools that `collab` calls.

## Trust model

- The `gates`, `ratchet` and `regenerate` commands in `.collab.yaml` run as shell commands, as you, unsandboxed, with your environment. They run on every `collab land` and they run the task's code.
- The commands come from the base branch, not from the task branch.
- Use `collab` only in repositories that you trust.
- `collab` coordinates cooperating agents. It is not a security boundary.
- A process that runs as you can move the base branch, edit `<git common dir>/collab`, change hooks, or commit with `--no-verify`.

See [README.md](README.md#trust-model) for details.
