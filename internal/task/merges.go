package task

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

const (
	exitMergeConflict = 1
	// plainMergeParents is the number of parents that merge-tree can merge again.
	plainMergeParents = 2
)

// requireReplayable refuses a branch with a merge commit that holds content of its own, such as
// an added file or a conflict resolution, because a linear rebase drops it.
func (d Deps) requireReplayable(ctx context.Context, t registry.Task, base string) error {
	out, err := d.Git.Run(ctx, t.Worktree, "rev-list", "--min-parents=2", "--parents", base+"..HEAD")
	if err != nil {
		return fmt.Errorf("list merge commits: %w", err)
	}
	if out == "" {
		return nil
	}
	cfg, err := loadBaseConfig(ctx, d.Git, t.Worktree, t)
	if err != nil {
		return err
	}
	var lost []string
	for line := range strings.SplitSeq(out, "\n") {
		ids := strings.Fields(line)
		commit, parents := ids[0], ids[1:]
		if len(parents) != plainMergeParents {
			return fmt.Errorf("%w: merge commit %s has more than two parents, and a rebase cannot keep it", ErrState, commit)
		}
		// Exit 1 means a conflict; the tree it prints then differs in the conflicted files.
		merged, err := d.Git.Run(ctx, t.Worktree, "merge-tree", "--write-tree", "--no-messages", parents[0], parents[1])
		if err != nil && gitx.ExitCode(err) != exitMergeConflict {
			return fmt.Errorf("merge the parents of %s: %w", commit, err)
		}
		tree, _, _ := strings.Cut(merged, "\n")
		diff, err := d.Git.Run(ctx, t.Worktree, "diff", "--name-only", "--no-renames", "-z", tree, commit)
		if err != nil {
			return fmt.Errorf("list the own changes of %s: %w", commit, err)
		}
		for _, p := range splitNUL(diff) {
			// Generated files are rebuilt.
			if !scope.Allowed(p, nil, nil, cfg.GeneratedPaths()) && !slices.Contains(lost, p) {
				lost = append(lost, p)
			}
		}
	}
	if len(lost) == 0 {
		return nil
	}
	return fmt.Errorf("%w: a merge commit holds changes that a rebase would drop: %s; replace the branch commits "+
		"with plain ones (git reset --soft $(git merge-base HEAD %s), then git commit)", ErrState, strings.Join(lost, ", "), base)
}
