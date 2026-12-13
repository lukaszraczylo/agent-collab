# Hook review notes

Reviewed cited files for the fail-closed and protected-path change.

- `internal/hook/worktree.go`: only `enabled` and `CheckWorktree` changed. `enabled` now wraps a
  config parse error in `brokenConfigError`, and `CheckWorktree` turns it into a denial.
  `commandWords`, `worktreeAddDir` and `WorktreeAddDirs` did not change, so `Collab/Shell.lean` still holds.
- `internal/hook/shell.go`: unchanged.
- `internal/hook/policy.go`: unchanged. The protected-path check lives in `internal/hook/protect.go` and
  runs before `policy.judge`; it only adds denials, so `Collab.Policy` (what `judgeOwn` allows) is not weakened.
  It is not modelled.
- Fail-closed rule (`internal/hook/broken.go`) is not modelled: it denies every path except `.collab.yaml`,
  which cannot grant a write that `judgeOwn` denies when the config parses.
