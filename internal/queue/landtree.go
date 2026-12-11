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

// stateDir returns <common dir>/collab/<sub>/<id>. It refuses an id that could leave <sub>.
func (l *lander) stateDir(sub, id string) (string, error) {
	if err := registry.ValidID(id); err != nil {
		return "", err
	}
	root := filepath.Join(l.commonDir, collabDir, sub)
	p := filepath.Join(root, id)
	if !within(root, p) {
		return "", fmt.Errorf("path %s is outside %s", p, root)
	}
	return p, nil
}

// within reports whether p is a strict descendant of root.
func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// addLandTree creates the throwaway detached worktree of the submitted tip.
func (l *lander) addLandTree(ctx context.Context, t registry.Task) (string, error) {
	wt, err := l.stateDir(landDir, t.ID)
	if err != nil {
		return "", err
	}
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
	if root := filepath.Join(l.commonDir, collabDir, landDir); !within(root, wt) {
		return fmt.Errorf("refuse to remove %s: outside %s", wt, root)
	}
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
