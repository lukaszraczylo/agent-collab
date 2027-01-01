package queue

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/diffx"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	linkedGitDirs = "worktrees" // under the common dir, one git directory per linked worktree
	noteSep       = "; "
	blockedFormat = "held: untracked files in the base checkout %s are in the way of this task: %s; " +
		"move or remove them, then run collab land"
)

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

// holdBlocked holds a task whose fast-forward untracked or ignored files of the base checkout
// are in the way of. The task stays queued, no gate runs and the run goes on.
func (l *lander) holdBlocked(ctx context.Context, t registry.Task, baseTip, head string) (*verdict, error) {
	wt, found, err := l.baseWorktree(ctx)
	if err != nil || !found {
		return nil, err
	}
	// read-tree takes a stat-dirty file as changed, and status does not always write the index.
	_, stale := l.git(ctx, wt, "update-index", "-q", "--refresh")
	// A dry run of the fast-forward checkout, so git decides what blocks it.
	_, refused := l.git(ctx, wt, "read-tree", "-n", "-u", "-m", baseTip, head)
	// git overwrites ignored files without a word, so look for them even when the dry run passes.
	blocking, err := l.ignoredIn(ctx, wt, baseTip, head)
	if err != nil {
		return nil, err
	}
	if refused != nil {
		untracked, err := l.untrackedIn(ctx, wt, baseTip, head)
		blocking = append(blocking, untracked...)
		if err != nil || len(blocking) == 0 {
			return nil, errors.Join(fmt.Errorf("check base checkout %s: %w", wt, refused), stale, err)
		}
	}
	if len(blocking) == 0 {
		return nil, nil
	}
	list := strings.Join(blocking, pathSep)
	return &verdict{
		state: registry.StateQueued, event: EventBaseBlocked,
		detail: capHead(fmt.Sprintf(blockedFormat, wt, list), MaxDetailBytes),
		fields: map[string]string{FieldPaths: list},
	}, nil
}

// untrackedIn lists the untracked files of the base checkout wt that are in the way of a path
// that head changes.
func (l *lander) untrackedIn(ctx context.Context, wt, baseTip, head string) ([]string, error) {
	out, err := l.git(ctx, wt, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, fmt.Errorf("list untracked files of %s: %w", wt, err)
	}
	names, err := diffx.Names(ctx, l.o.Git, wt, baseTip, head)
	if err != nil {
		return nil, err
	}
	return inTheWay(splitNUL(out), names), nil
}

// ignoredIn lists the ignored files of the base checkout wt that are in the way of a path that
// head adds.
func (l *lander) ignoredIn(ctx context.Context, wt, baseTip, head string) ([]string, error) {
	added, err := gitx.DiffNames(ctx, l.o.Git, wt, "--diff-filter=A", baseTip, head, "--")
	if err != nil {
		return nil, fmt.Errorf("list paths that %s adds: %w", head, err)
	}
	if len(added) == 0 {
		return nil, nil
	}
	out, err := l.git(ctx, wt, "ls-files", "--others", "--ignored", "--exclude-standard", "-z")
	if err != nil {
		return nil, fmt.Errorf("list ignored files of %s: %w", wt, err)
	}
	return inTheWay(splitNUL(out), added), nil
}

// inTheWay lists the local paths that equal, contain or lie under one of names.
func inTheWay(local, names []string) []string {
	var blocking []string
	for _, u := range local {
		for _, n := range names {
			// Case folded, because the checkout can sit on a case-insensitive file system.
			a, b := strings.ToLower(u), strings.ToLower(n)
			if covers(a, b) || covers(b, a) {
				blocking = append(blocking, u)
				break
			}
		}
	}
	return blocking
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
	if _, err := l.git(ctx, wt, "merge", "--ff-only", "--no-overwrite-ignore", head); err != nil {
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
// It keeps both when the branch or the worktree HEAD holds commits that did not land.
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
		if err := l.checkWorktreeHead(ctx, t, head); err != nil {
			res.note = fmt.Sprintf("landed; worktree %s and branch %s kept: %v", t.Worktree, branch, err)
			return res
		}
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
		// Before the move, so a worktree that rebases the branch keeps its ref.
		if err := BranchInUse(ctx, l.o.Git, l.commonDir, branch, ""); err != nil {
			notes = append(notes, fmt.Sprintf("branch %s kept: %v", branch, err))
			break
		}
		if _, err := l.git(ctx, l.commonDir, "update-ref", ref, head, t.SubmittedSHA); err != nil {
			notes = append(notes, fmt.Sprintf("branch %s kept: %v", branch, err))
			break
		}
		fallthrough
	default:
		if err := DeleteBranch(ctx, l.o.Git, l.commonDir, branch, head); err != nil {
			notes = append(notes, fmt.Sprintf("branch %s kept: %v", branch, err))
		}
	}
	res.note = strings.Join(notes, noteSep)
	return res.withKept()
}

// DeleteBranch deletes branch only while it is at tip and no worktree uses it. Use it when tip
// is known to be safe to drop; git branch -d would judge the branch against HEAD.
func DeleteBranch(ctx context.Context, git gitx.Runner, commonDir, branch, tip string) error {
	if err := BranchInUse(ctx, git, commonDir, branch, ""); err != nil {
		return err
	}
	if _, err := git.Run(ctx, commonDir, "update-ref", "-d", "refs/heads/"+branch, tip); err != nil {
		return err
	}
	// Drop the branch settings, as git branch -d does; git fails when there are none.
	_, _ = git.Run(ctx, commonDir, "config", "--remove-section", "branch."+branch)
	return nil
}

// BranchInUse errors when a worktree has branch checked out, or is rebasing or bisecting it.
// It ignores the worktree at removing, which the caller is about to remove; "" ignores none.
func BranchInUse(ctx context.Context, git gitx.Runner, commonDir, branch, removing string) error {
	ref := "refs/heads/" + branch
	out, err := git.Run(ctx, commonDir, "worktree", "list", "--porcelain")
	if err != nil {
		return fmt.Errorf("list worktrees: %w", err)
	}
	path := ""
	for line := range strings.SplitSeq(out, "\n") {
		switch {
		case strings.HasPrefix(line, porcelainWorktree):
			path = strings.TrimPrefix(line, porcelainWorktree)
		case line == porcelainBranch+ref && !sameFile(path, removing):
			return fmt.Errorf("%s is checked out in a worktree", branch)
		}
	}
	return branchHeld(ctx, git, commonDir, branch, removing)
}

// branchHeld finds a stopped rebase or a bisect of branch. Git lists such a worktree as
// detached, so only the state files in its git directory name the branch.
func branchHeld(ctx context.Context, git gitx.Runner, commonDir, branch, removing string) error {
	var own string
	if removing != "" {
		var err error
		if own, err = git.Run(ctx, removing, "rev-parse", "--absolute-git-dir"); err != nil {
			return fmt.Errorf("locate the git directory of %s: %w", removing, err)
		}
	}
	linked := filepath.Join(commonDir, linkedGitDirs)
	entries, err := os.ReadDir(linked)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("list worktree git directories: %w", err)
	}
	dirs := []string{commonDir}
	for _, e := range entries {
		// A stray file such as .DS_Store holds no state and cannot be read as a directory.
		if !e.IsDir() {
			continue
		}
		dirs = append(dirs, filepath.Join(linked, e.Name()))
	}
	ref := "refs/heads/" + branch
	// The line of each file that names the branch; BISECT_START holds the short name.
	states := map[string]string{
		"rebase-merge/head-name":   ref,
		"rebase-merge/update-refs": ref,
		"rebase-apply/head-name":   ref,
		"BISECT_START":             branch,
	}
	for _, dir := range dirs {
		if sameFile(dir, own) {
			continue
		}
		for name, want := range states {
			data, err := os.ReadFile(filepath.Join(dir, name)) // #nosec G304 -- git state file under the common dir
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return fmt.Errorf("read git state: %w", err)
			}
			if slices.Contains(strings.Split(string(data), "\n"), want) {
				return fmt.Errorf("%s is being rebased or bisected in a worktree (%s)", branch, filepath.Join(dir, name))
			}
		}
	}
	return nil
}

// sameFile reports whether both paths exist and name one file.
func sameFile(a, b string) bool {
	ai, errA := os.Stat(a)
	bi, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ai, bi)
}

// checkWorktreeHead errors when removing the task worktree could strand the commit at its HEAD.
func (l *lander) checkWorktreeHead(ctx context.Context, t registry.Task, head string) error {
	ref, err := l.git(ctx, t.Worktree, "symbolic-ref", "--quiet", "HEAD")
	if err != nil && gitx.ExitCode(err) != exitNegative {
		return fmt.Errorf("cannot read HEAD: %w", err)
	}
	if ref == "refs/heads/"+branchOf(t) {
		return nil
	}
	at, err := l.git(ctx, t.Worktree, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return fmt.Errorf("cannot resolve HEAD: %w", err)
	}
	for _, landed := range []string{t.SubmittedSHA, head} {
		ok, err := l.reachable(ctx, at, landed)
		if err != nil || ok {
			return err
		}
	}
	return fmt.Errorf("HEAD is at %s, which did not land", at)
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
	entries, skipped, err := l.readEntries()
	if err != nil {
		return nil, fmt.Errorf("read journal: %w", err)
	}
	var outcomes []Outcome
	for _, t := range landed {
		intent, ok, foreign := openIntent(entries, t)
		if foreign != "" {
			if err := l.warnForeignIntent(t, foreign); err != nil {
				return outcomes, err
			}
			continue
		}
		if !ok {
			if skipped > 0 && !hasEvent(entries, t.ID, EventLanded) {
				if err := l.warn(t.ID, fmt.Sprintf(unreadableNote, skipped, t.ID)); err != nil {
					return outcomes, err
				}
			}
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
	entries, skipped, err := l.readEntries()
	if err != nil {
		return Outcome{}, false, fmt.Errorf("read journal: %w", err)
	}
	intent, ok, foreign := openIntent(entries, t)
	if foreign != "" {
		return Outcome{}, false, l.warnForeignIntent(t, foreign)
	}
	if !ok {
		if skipped > 0 {
			err = l.warn(t.ID, fmt.Sprintf(unreadableNote, skipped, t.ID))
		}
		return Outcome{}, false, err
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
// foreign is the submitted sha of a newer intent that belongs to another submission of the task,
// which no later landed, rejected, conflict or bounced entry closed; recovery must not trust it.
func openIntent(entries []registry.Entry, t registry.Task) (found registry.Entry, open bool, foreign string) {
	for _, e := range entries {
		if e.Task != t.ID {
			continue
		}
		switch {
		case e.Event == EventLanded:
			open, foreign = false, ""
		case e.Event == EventRejected || e.Event == EventConflict || e.Event == EventBounced:
			foreign = ""
		case e.Event == EventLandingIntent && e.Fields[FieldHead] != "" && e.Fields[FieldSubmitted] == t.SubmittedSHA:
			found, open, foreign = e, true, ""
		case e.Event == EventLandingIntent && e.Fields[FieldHead] != "":
			foreign = e.Fields[FieldSubmitted]
		}
	}
	return found, open && foreign == "", foreign
}

func hasEvent(entries []registry.Entry, task, event string) bool {
	for _, e := range entries {
		if e.Task == task && e.Event == event {
			return true
		}
	}
	return false
}

// entryReader is implemented by a registry that counts the journal lines it cannot decode.
type entryReader interface {
	ReadEntries() ([]registry.Entry, int, error)
}

// readEntries returns the journal and the number of lines that did not decode.
func (l *lander) readEntries() ([]registry.Entry, int, error) {
	if r, ok := l.o.Reg.(entryReader); ok {
		return r.ReadEntries()
	}
	entries, err := l.o.Reg.Entries()
	return entries, 0, err
}

func (l *lander) warnForeignIntent(t registry.Task, intentSHA string) error {
	return l.warn(t.ID, fmt.Sprintf("landing intent of task %s names submission %s, but the task is at %s; recovery does not use it",
		t.ID, intentSHA, t.SubmittedSHA))
}

// warn reports a problem to the caller and writes it to the journal; the run goes on.
func (l *lander) warn(task, msg string) error {
	if l.o.OnWarn != nil {
		l.o.OnWarn(msg)
	}
	entry := registry.Entry{Event: EventRecoveryWarning, Task: task, Fields: map[string]string{FieldDetail: capHead(msg, MaxDetailBytes)}}
	if err := l.o.Reg.Journal(entry); err != nil {
		return fmt.Errorf("journal %s: %w", EventRecoveryWarning, err)
	}
	return nil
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
