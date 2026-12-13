package queue

import (
	"context"
	"fmt"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
)

// guardBase returns the base that the revert guard measures its window from. The stored task base
// is not trusted alone: the guard uses the older of it and the merge base of the branch and the
// base tip, so the window can only widen. A difference is kept for the journal.
// Lean: Collab.Guard.window_base_widens.
func (l *lander) guardBase(ctx context.Context, wt, stored, baseTip string) (string, error) {
	tip, err := l.git(ctx, wt, "rev-parse", headRef)
	if err != nil {
		return "", fmt.Errorf("resolve task tip: %w", err)
	}
	computed, err := l.git(ctx, l.commonDir, "merge-base", tip, baseTip)
	if gitx.ExitCode(err) > 0 {
		return stored, nil
	}
	if err != nil {
		return "", fmt.Errorf("find merge base of %s and %s: %w", tip, baseTip, err)
	}
	if computed == stored {
		return stored, nil
	}
	l.baseMismatch = stored + ".." + computed
	if stored == "" {
		return computed, nil
	}
	if _, err := l.git(ctx, l.commonDir, "merge-base", "--is-ancestor", stored, computed); err == nil {
		return stored, nil
	}
	return computed, nil
}
