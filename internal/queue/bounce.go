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

// bouncedAt is a bounce that names the submitted commit, the branch tip it found and the cause.
func bouncedAt(reason, cause, old, tip string) *verdict {
	v := bounced(reason)
	v.fields[FieldTip] = tip
	v.fields[FieldOldTip], v.fields[FieldNewTip], v.fields[FieldCause] = old, tip, cause
	return v
}

// movedTip bounces a task whose branch left the submitted commit: a commit on top is a plain
// commit, anything else rewrote the branch.
func (l *lander) movedTip(ctx context.Context, t registry.Task, tip string) *verdict {
	cause := CauseRewrite
	if _, err := l.git(ctx, l.commonDir, "merge-base", "--is-ancestor", t.SubmittedSHA, tip); err == nil {
		cause = CauseCommit
	}
	reason := fmt.Sprintf("branch tip moved %s..%s %s", shortTree(t.SubmittedSHA), shortTree(tip), DetailChangedAfterSubmit)
	return bouncedAt(reason, cause, t.SubmittedSHA, tip)
}

// bounce returns a verdict when the task moved after submit, and nil when it can land.
func (l *lander) bounce(ctx context.Context, t registry.Task, baseTip string) (*verdict, error) {
	branch := branchOf(t)
	tip, err := l.git(ctx, l.commonDir, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	switch {
	case gitx.ExitCode(err) == exitNotFound:
		if l.onBase(ctx, t.SubmittedSHA, baseTip) {
			return recovered(branch, baseTip), nil
		}
		return bounced(fmt.Sprintf("branch %s is missing; start the task again", branch)), nil
	case err != nil:
		return nil, fmt.Errorf("resolve branch %s: %w", branch, err)
	}
	if tip != t.SubmittedSHA {
		return l.movedTip(ctx, t, tip), nil
	}
	if t.Worktree == "" || !pathExists(t.Worktree) {
		return nil, nil
	}
	status, err := l.git(ctx, t.Worktree, "status", "--porcelain")
	if err != nil {
		return bounced(fmt.Sprintf("worktree %s is unreadable: %v", t.Worktree, err)), nil
	}
	if status != "" {
		return bouncedAt("worktree has uncommitted changes; commit or discard them, then submit again:\n"+
			capHead(status, MaxDetailBytes), CauseDirty, t.SubmittedSHA, tip), nil
	}
	return nil, nil
}

// onBase reports whether sha is already part of the base history.
func (l *lander) onBase(ctx context.Context, sha, baseTip string) bool {
	if sha == "" {
		return false
	}
	_, err := l.git(ctx, l.commonDir, "merge-base", "--is-ancestor", sha, baseTip)
	return err == nil
}

// recovered ends a task whose landing was cut short after the base moved.
func recovered(branch, baseTip string) *verdict {
	detail := fmt.Sprintf("recovered: branch %s is gone and its commits are on the base", branch)
	return &verdict{
		state: registry.StateLanded, event: EventLanded, detail: detail, head: baseTip,
		fields: map[string]string{FieldBaseAfter: baseTip, FieldHead: baseTip, FieldReason: detail},
	}
}

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
