package queue

import (
	"context"
	"fmt"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const noteSep = "; "

// fastForward moves the base branch to head. It errors when the base checkout has tracked
// changes or the base moved since the rebase.
func (l *lander) fastForward(ctx context.Context, baseTip, head string) error {
	wt, found, err := l.baseWorktree(ctx)
	if err != nil {
		return err
	}
	if !found {
		if _, err := l.git(ctx, l.commonDir, "update-ref", l.baseRef(), head, baseTip); err != nil {
			return fmt.Errorf("move %s to %s (did the base move?): %w", l.base, head, err)
		}
		return nil
	}
	dirty, err := l.git(ctx, wt, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return fmt.Errorf("status of base checkout %s: %w", wt, err)
	}
	if dirty != "" {
		return fmt.Errorf("base checkout %s has tracked changes:\n%s", wt, dirty)
	}
	if _, err := l.git(ctx, wt, "merge", "--ff-only", head); err != nil {
		return fmt.Errorf("fast-forward %s to %s (did the base move?): %w", l.base, head, err)
	}
	return nil
}

// cleanup removes the task worktree and branch after a landing. It never fails the landing;
// anything it keeps is named in the returned note.
func (l *lander) cleanup(ctx context.Context, t registry.Task, head string) string {
	if t.Worktree != "" && pathExists(t.Worktree) {
		if _, err := l.git(ctx, l.commonDir, "worktree", "remove", t.Worktree); err != nil {
			return fmt.Sprintf("landed; worktree %s and branch %s kept: %v", t.Worktree, branchOf(t), err)
		}
	}
	var notes []string
	if _, err := l.git(ctx, l.commonDir, "worktree", "prune"); err != nil {
		notes = append(notes, fmt.Sprintf("prune failed: %v", err))
	}
	branch := branchOf(t)
	if _, err := l.git(ctx, l.commonDir, "update-ref", "refs/heads/"+branch, head); err != nil {
		notes = append(notes, fmt.Sprintf("branch %s kept: %v", branch, err))
	} else if _, err := l.git(ctx, l.commonDir, "branch", "-d", branch); err != nil {
		notes = append(notes, fmt.Sprintf("branch %s kept: %v", branch, err))
	}
	return strings.Join(notes, noteSep)
}
