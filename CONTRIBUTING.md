# Contributing

This page explains how to build, test and commit a change to `collab`. For the design, read [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).

## Requirements

- Go, at the version in `go.mod`.
- git 2.43 or later.
- `golangci-lint` and `gosec`, for `make lint`.
- `elan` and a prebuilt Mathlib cache, for `make lean`.
- Docker, for `make test-git-floor`.

## Build

```sh
make build
```

The command writes `bin/collab`. `make install` copies it to `$BINDIR/collab`. The default `BINDIR` is `GOBIN`, then `$(go env GOPATH)/bin`.

## Test and lint

```sh
make test
make lint
make check
```

- `make test` runs `go test -race ./...`.
- `make lint` runs `golangci-lint run ./...` and `gosec -quiet -tests ./...`.
- `make check` runs both. Run it before each commit.

`make test-git-floor` runs the tests against git 2.43 in a container.

## Lean models

```sh
cd lean4 && lake exe cache get
make lean
```

`make lean` builds the models in `lean4/`, audits their axioms, and runs `lean4/scripts/check_currency.sh`. The script fails when a Go file that a model cites changed and nothing under `lean4/` changed. See [The Lean currency rule](docs/ARCHITECTURE.md#the-lean-currency-rule). Run `make lean` when you change such a file.

## Commit style

- Write conventional commits: `feat(scope):`, `fix(scope):`, `perf(scope):`, `test(scope):`, `docs:`, `style:`, `chore:`, `ci:`, `refactor:`, `build:` or `revert:`. `semver.yaml` reads these prefixes to pick the next version.
- Sign every commit.
- Put one logical change in each commit. Put format-only changes in a separate `style:` commit.
- Write the body in plain, active sentences of 25 words or fewer.
- Do not write a line that starts with `Semver-Major:` unless the change must start a major release. That line is the only trigger for a major version.

## Documentation

Write in active voice, with sentences of 25 words or fewer, and use British spelling. State only what the code does. Update the existing page instead of adding a parallel one.

## How this repository uses `collab`

The repository dogfoods `collab`. Its [`.collab.yaml`](.collab.yaml) sets these rules:

| Key | Value | Effect |
|---|---|---|
| `base` | `main` | Tasks land on `main`. |
| `gates` | `make check` | Every landing runs the tests and the linters on the rebased tree. |
| `ratchet` | `deadcode -test ./...` | A landing that adds an output line of `deadcode` fails. |
| `shared` | `internal/cli/cli.go`, `internal/cli/help.go` | Several tasks can add a command to these files. |

To work on the repository with several agents, give each task its own scope:

```sh
cd "$(collab start my-change --scope internal/queue)"
# edit, commit
collab sync
collab verify
collab submit
```

Then run `collab land` in the base checkout. `land` never pushes. The directory `.worktrees/` holds the task worktrees, and git ignores it.
