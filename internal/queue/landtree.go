package queue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	dirMode   = 0o750
	collabDir = "collab"
	landDir   = "land"

	porcelainWorktree = "worktree "
	porcelainBranch   = "branch "
)

// addLandTree creates the throwaway detached worktree of the submitted tip.
func (l *lander) addLandTree(ctx context.Context, t registry.Task) (string, error) {
	wt := filepath.Join(l.commonDir, collabDir, landDir, t.ID)
	if err := l.removeLandTree(ctx, wt); err != nil {
		return "", fmt.Errorf("clear stale land worktree: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(wt), dirMode); err != nil {
		return "", fmt.Errorf("create %s: %w", filepath.Dir(wt), err)
	}
	if _, err := l.git(ctx, l.commonDir, "worktree", "add", "--detach", wt, t.SubmittedSHA); err != nil {
		return "", fmt.Errorf("add land worktree: %w", err)
	}
	return wt, nil
}

// removeLandTree deletes the worktree directory and its registration. A missing worktree is fine.
func (l *lander) removeLandTree(ctx context.Context, wt string) error {
	if pathExists(wt) {
		// The directory can be a leftover that git does not know; RemoveAll below covers it.
		_, _ = l.git(ctx, l.commonDir, "worktree", "remove", "--force", "--force", wt)
	}
	rmErr := os.RemoveAll(wt)
	_, pruneErr := l.git(ctx, l.commonDir, "worktree", "prune")
	return errors.Join(wrap("remove "+wt, rmErr), wrap("prune worktrees", pruneErr))
}

func wrap(msg string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", msg, err)
}

// baseWorktree returns the checkout that has the base branch, if any.
func (l *lander) baseWorktree(ctx context.Context) (string, bool, error) {
	out, err := l.git(ctx, l.commonDir, "worktree", "list", "--porcelain")
	if err != nil {
		return "", false, fmt.Errorf("list worktrees: %w", err)
	}
	path := ""
	for line := range strings.SplitSeq(out, "\n") {
		switch {
		case strings.HasPrefix(line, porcelainWorktree):
			path = strings.TrimPrefix(line, porcelainWorktree)
		case line == porcelainBranch+l.baseRef() && pathExists(path):
			return path, true, nil
		}
	}
	return "", false, nil
}
