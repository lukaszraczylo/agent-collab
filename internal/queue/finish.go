package queue

import (
	"context"
	"fmt"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const noteSep = "; "

// requireCleanBase errors when the base checkout has tracked changes. A base without a
// checkout is clean.
func (l *lander) requireCleanBase(ctx context.Context) error {
	wt, found, err := l.baseWorktree(ctx)
	if err != nil || !found {
		return err
	}
	return l.requireCleanCheckout(ctx, wt)
}

func (l *lander) requireCleanCheckout(ctx context.Context, wt string) error {
	dirty, err := l.git(ctx, wt, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return fmt.Errorf("status of base checkout %s: %w", wt, err)
	}
	if dirty != "" {
		return fmt.Errorf("base checkout %s has tracked changes:\n%s", wt, dirty)
	}
	return nil
}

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
	if err := l.requireCleanCheckout(ctx, wt); err != nil {
		return err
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
	// A cleanup that a crash stopped leaves the branch at the head or deletes it; both continue.
	// Lean: Collab.Landing.recover_complete.
	tip, err := l.git(ctx, l.commonDir, "rev-parse", "--verify", "--quiet", ref)
	gone := gitx.ExitCode(err) == exitNotFound && tip == ""
	switch {
	case gone:
	case err != nil:
		return cleanupResult{note: fmt.Sprintf("landed; worktree %s and branch %s kept: cannot resolve the branch: %v", t.Worktree, branch, err)}
	case tip != t.SubmittedSHA && tip != head:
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
	switch {
	case gone:
	case tip != head:
		if _, err := l.git(ctx, l.commonDir, "update-ref", ref, head, t.SubmittedSHA); err != nil {
			notes = append(notes, fmt.Sprintf("branch %s kept: %v", branch, err))
			break
		}
		fallthrough
	default:
		if _, err := l.git(ctx, l.commonDir, "branch", "-d", branch); err != nil {
			notes = append(notes, fmt.Sprintf("branch %s kept: %v", branch, err))
		}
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

// finishLanded completes the landings that a crash stopped after markLanded: the task is landed,
// but no landed entry closes its intent. It cleans up and writes the landed entry.
// Lean: Collab.Landing.recover_complete.
func (l *lander) finishLanded(ctx context.Context, tasks []registry.Task) ([]Outcome, error) {
	var landed []registry.Task
	for _, t := range tasks {
		if t.State == registry.StateLanded {
			landed = append(landed, t)
		}
	}
	if len(landed) == 0 {
		return nil, nil
	}
	entries, err := l.o.Reg.Entries()
	if err != nil {
		return nil, fmt.Errorf("read journal: %w", err)
	}
	var outcomes []Outcome
	for _, t := range landed {
		intent, ok := openIntent(entries, t)
		if !ok {
			continue
		}
		tl := &lander{o: l.o, commonDir: l.commonDir, base: t.Base}
		var keep []string
		if v, tip, err := tl.prepareBase(ctx, t); err != nil {
			return outcomes, err
		} else if v == nil {
			cfg, v, err := tl.loadConfig(ctx, tip)
			if err != nil {
				return outcomes, err
			}
			if v == nil {
				keep = cfg.Keep
			}
		}
		out, err := tl.completeLanding(context.WithoutCancel(ctx), t, intent.Fields[FieldBaseBefore], intent.Fields[FieldHead], keep, true, "")
		if err != nil {
			return outcomes, err
		}
		outcomes = append(outcomes, out)
	}
	return outcomes, nil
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
