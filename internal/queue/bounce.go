package queue

import (
	"context"
	"fmt"
	"os"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const exitNotFound = 1

func branchOf(t registry.Task) string {
	if t.Branch != "" {
		return t.Branch
	}
	return registry.BranchFor(t.ID)
}

func bounced(reason string) *verdict {
	return &verdict{
		state: registry.StateActive, event: EventBounced, detail: reason,
		fields: map[string]string{FieldReason: reason},
	}
}

// bounce returns a verdict when the task moved after submit, and nil when it can land.
func (l *lander) bounce(ctx context.Context, t registry.Task) (*verdict, error) {
	branch := branchOf(t)
	tip, err := l.git(ctx, l.commonDir, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	switch {
	case gitx.ExitCode(err) == exitNotFound:
		return bounced(fmt.Sprintf("branch %s is missing; start the task again", branch)), nil
	case err != nil:
		return nil, fmt.Errorf("resolve branch %s: %w", branch, err)
	}
	if tip != t.SubmittedSHA {
		return bounced(DetailChangedAfterSubmit), nil
	}
	if t.Worktree == "" || !pathExists(t.Worktree) {
		return nil, nil
	}
	status, err := l.git(ctx, t.Worktree, "status", "--porcelain")
	if err != nil {
		return bounced(fmt.Sprintf("worktree %s is unreadable: %v", t.Worktree, err)), nil
	}
	if status != "" {
		return bounced("worktree has uncommitted changes; commit or discard them, then submit again:\n" +
			capHead(status, MaxDetailBytes)), nil
	}
	return nil, nil
}

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
