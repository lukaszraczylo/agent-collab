package task

import (
	"context"
	"errors"
	"fmt"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// SyncResult reports a rebase onto the base tip. Rebased is false when conflicts stopped it.
type SyncResult struct {
	Conflicts []FileContext
	Rebased   bool
}

// Sync rebases the task branch onto the base tip in the task worktree.
// On conflicts it leaves the rebase in progress for the worker to finish.
func Sync(ctx context.Context, d Deps, dir, id string) (SyncResult, error) {
	id, err := Locate(ctx, d.Git, dir, id)
	if err != nil {
		return SyncResult{}, err
	}
	t, err := d.Reg.Get(id)
	if err != nil {
		return SyncResult{}, err
	}
	if err := d.requireHolder(id); err != nil {
		return SyncResult{}, err
	}
	// A rebase moves the branch, and the landing bounces a queued task whose branch moved.
	if t.State == registry.StateQueued {
		return SyncResult{}, fmt.Errorf("%w: task %q is queued and sync would move its branch; run `collab unsubmit %s` first", ErrState, id, id)
	}
	if err := requireNoRebase(ctx, d.Git, t.Worktree); err != nil {
		return SyncResult{}, err
	}
	if err := d.requireOnBranch(ctx, t); err != nil {
		return SyncResult{}, err
	}
	if err := requireClean(ctx, d.Git, t.Worktree); err != nil {
		return SyncResult{}, err
	}
	if err := requireBase(t); err != nil {
		return SyncResult{}, err
	}
	return d.rebaseOnto(ctx, t, t.Base)
}

func (d Deps) rebaseOnto(ctx context.Context, t registry.Task, base string) (SyncResult, error) {
	if err := d.requireReplayable(ctx, t, base); err != nil {
		return SyncResult{}, err
	}
	_, rebaseErr := d.Git.Run(ctx, t.Worktree, "-c", "rerere.enabled=false", "-c", "rebase.updateRefs=false", "-c", "rebase.rebaseMerges=false", "rebase", "--no-autostash", base)
	if rebaseErr == nil {
		return SyncResult{Rebased: true}, nil
	}
	paths, err := d.unmerged(ctx, t.Worktree)
	if err != nil {
		return SyncResult{}, errors.Join(rebaseErr, err)
	}
	if len(paths) == 0 {
		return SyncResult{}, d.abortAfter(ctx, t.Worktree, rebaseErr)
	}
	conflicts, err := d.conflictContext(ctx, t, base, paths)
	if err != nil {
		return SyncResult{}, err
	}
	return SyncResult{Conflicts: conflicts}, nil
}

func (d Deps) unmerged(ctx context.Context, worktree string) ([]string, error) {
	out, err := d.Git.Run(ctx, worktree, "diff", "--name-only", "--diff-filter=U", "-z")
	if err != nil {
		return nil, fmt.Errorf("list unmerged paths: %w", err)
	}
	return splitNUL(out), nil
}

// abortAfter cancels a rebase that stopped without conflicts, so the worktree is not left half rebased.
func (d Deps) abortAfter(ctx context.Context, worktree string, rebaseErr error) error {
	err := fmt.Errorf("rebase failed: %w", rebaseErr)
	rb, stateErr := rebaseState(ctx, d.Git, worktree)
	if stateErr != nil {
		return errors.Join(err, stateErr)
	}
	if !rb.active {
		return err
	}
	if _, abortErr := d.Git.Run(ctx, worktree, "rebase", "--abort"); abortErr != nil {
		return errors.Join(err, fmt.Errorf("abort rebase: %w", abortErr))
	}
	return err
}
