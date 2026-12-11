package queue

import (
	"context"
	"fmt"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const noteSep = "; "

// fastForward moves the base branch to head. It errors when the base checkout has tracked
// changes or the base is no longer at baseTip.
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
	// merge --ff-only has no compare-and-swap, so check the tip right before it.
	tip, err := l.git(ctx, l.commonDir, "rev-parse", "--verify", l.baseRef())
	if err != nil {
		return fmt.Errorf("resolve %s before fast-forward: %w", l.base, err)
	}
	if tip != baseTip {
		return fmt.Errorf("base %s moved from %s to %s during the run", l.base, baseTip, tip)
	}
	if _, err := l.git(ctx, wt, "merge", "--ff-only", head); err != nil {
		return fmt.Errorf("fast-forward %s to %s (did the base move?): %w", l.base, head, err)
	}
	return nil
}

// cleanupResult is what cleanup says about a landing: a note when it kept something, and the
// directory that holds ignored files it moved aside.
type cleanupResult struct {
	note string
	kept string
}

// cleanup removes the task worktree and branch after a landing. It never fails the landing.
// It keeps both when the branch moved after submit, so later commits stay reachable.
func (l *lander) cleanup(ctx context.Context, t registry.Task, head string, keep []string) cleanupResult {
	branch := branchOf(t)
	ref := "refs/heads/" + branch
	tip, err := l.git(ctx, l.commonDir, "rev-parse", "--verify", "--quiet", ref)
	switch {
	case err != nil:
		return cleanupResult{note: fmt.Sprintf("landed; worktree %s and branch %s kept: cannot resolve the branch: %v", t.Worktree, branch, err)}
	case tip != t.SubmittedSHA:
		return cleanupResult{note: fmt.Sprintf("landed; worktree %s and branch %s kept: the branch moved to %s after submit", t.Worktree, branch, tip)}
	}
	var res cleanupResult
	if t.Worktree != "" && pathExists(t.Worktree) {
		var err error
		if res.kept, err = l.keepIgnored(ctx, t, keep); err != nil {
			res.note = fmt.Sprintf("landed; worktree %s and branch %s kept: %v", t.Worktree, branch, err)
			return res.withKept()
		}
		if _, err := l.git(ctx, l.commonDir, "worktree", "remove", t.Worktree); err != nil {
			res.note = fmt.Sprintf("landed; worktree %s and branch %s kept: %v", t.Worktree, branch, err)
			return res.withKept()
		}
	}
	var notes []string
	if _, err := l.git(ctx, l.commonDir, "worktree", "prune"); err != nil {
		notes = append(notes, fmt.Sprintf("prune failed: %v", err))
	}
	if _, err := l.git(ctx, l.commonDir, "update-ref", ref, head, t.SubmittedSHA); err != nil {
		notes = append(notes, fmt.Sprintf("branch %s kept: %v", branch, err))
	} else if _, err := l.git(ctx, l.commonDir, "branch", "-d", branch); err != nil {
		notes = append(notes, fmt.Sprintf("branch %s kept: %v", branch, err))
	}
	res.note = strings.Join(notes, noteSep)
	return res.withKept()
}

// withKept names the directory of moved files in the note.
func (r cleanupResult) withKept() cleanupResult {
	if r.kept == "" {
		return r
	}
	if r.note != "" {
		r.note += noteSep
	}
	r.note += "ignored files kept in " + r.kept
	return r
}

// recoverLanding finishes the bookkeeping of a landing that stopped after the fast-forward.
// It reports false when no landing of this submission reached the base.
func (l *lander) recoverLanding(ctx context.Context, t registry.Task, baseTip string, keep []string) (Outcome, bool, error) {
	entries, err := l.o.Reg.Entries()
	if err != nil {
		return Outcome{}, false, fmt.Errorf("read journal: %w", err)
	}
	intent, ok := openIntent(entries, t)
	if !ok {
		return Outcome{}, false, nil
	}
	head := intent.Fields[FieldHead]
	onBase, err := l.reachable(ctx, head, baseTip)
	if err != nil || !onBase {
		return Outcome{}, false, err
	}
	ctx = context.WithoutCancel(ctx)
	out, err := l.finishLanding(ctx, t, intent.Fields[FieldBaseBefore], head, keep, true)
	return out, err == nil, err
}

// openIntent returns the newest landing intent of this submission that no later landed entry closes.
func openIntent(entries []registry.Entry, t registry.Task) (registry.Entry, bool) {
	var found registry.Entry
	open := false
	for _, e := range entries {
		if e.Task != t.ID {
			continue
		}
		switch {
		case e.Event == EventLanded:
			open = false
		case e.Event == EventLandingIntent && e.Fields[FieldSubmitted] == t.SubmittedSHA && e.Fields[FieldHead] != "":
			found, open = e, true
		}
	}
	return found, open
}

// reachable reports whether commit is the base tip or one of its ancestors. A commit that git
// cannot resolve is not on the base.
func (l *lander) reachable(ctx context.Context, commit, baseTip string) (bool, error) {
	if commit == baseTip {
		return true, nil
	}
	_, err := l.git(ctx, l.commonDir, "merge-base", "--is-ancestor", commit, baseTip)
	if err == nil {
		return true, nil
	}
	if gitx.ExitCode(err) > 0 {
		return false, nil
	}
	return false, fmt.Errorf("check %s against %s: %w", commit, baseTip, err)
}
