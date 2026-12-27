package hook

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

// Git dir entries whose presence marks a merge or rebase that git itself is committing for.
const (
	markerMerge       = "MERGE_HEAD"
	markerRebaseMerge = "rebase-merge"
	markerRebaseApply = "rebase-apply"
)

// Caller is the session that runs a git hook. The zero value is a user at a terminal.
type Caller struct {
	// Session returns the session id that the clone at commonDir records for Socket, or "".
	Session func(commonDir string) string
	Socket  string
}

// CheckCommit decides whether the staged changes in the worktree at dir may be committed.
// It starts no git process unless the nearest checkout opted in with .collab.yaml or the clone has collab state.
func CheckCommit(ctx context.Context, git gitx.Runner, open Opener, dir string) (Decision, error) {
	return CheckCommitBy(ctx, git, open, dir, Caller{})
}

// CheckCommitBy is CheckCommit for a known session, which may not commit to a task that moved away from it.
func CheckCommitBy(ctx context.Context, git gitx.Runner, open Opener, dir string, caller Caller) (Decision, error) {
	p, top, enabled, err := loadGitHookPolicy(ctx, git, open, dir)
	if be, ok := asBroken(err); ok {
		return commitBroken(ctx, git, be)
	}
	if err != nil {
		return Decision{}, err
	}
	if !enabled {
		return allow(), nil
	}
	// Before the staged paths: an amend can change the branch with nothing staged.
	if d, err := p.denyMoved(ctx, git, open, top, "commit", caller); err != nil || !d.Allow {
		return d, err
	}
	staged, err := stagedPaths(ctx, git, top)
	if err != nil {
		return Decision{}, err
	}
	if len(staged) == 0 {
		return allow(), nil
	}
	if p.branchDeny == "" {
		if staged, err = ownChanges(ctx, git, top, p.base, staged); err != nil {
			return Decision{}, err
		}
	}
	var d Decision
	if p.branchDeny != "" {
		d, err = p.denyBranch(ctx, git, top, staged)
	} else {
		d = denyPaths(p, staged)
	}
	return d.withWarnings(p), err
}

func commitBroken(ctx context.Context, git gitx.Runner, be *brokenConfigError) (Decision, error) {
	staged, err := stagedPaths(ctx, git, be.top)
	if err != nil {
		return Decision{}, err
	}
	if len(staged) == 0 {
		return allow(), nil
	}
	return be.decide("commit", staged...), nil
}

// CheckMerge decides whether git may create a merge commit in the worktree at dir.
// It runs for git's pre-merge-commit hook; a fast-forward merge runs no hook, so it cannot see one.
// It starts no git process unless the nearest checkout opted in with .collab.yaml or the clone has collab state.
func CheckMerge(ctx context.Context, git gitx.Runner, open Opener, dir string) (Decision, error) {
	return CheckMergeBy(ctx, git, open, dir, Caller{})
}

// CheckMergeBy is CheckMerge for a known session, which may not merge into a task that moved away from it.
func CheckMergeBy(ctx context.Context, git gitx.Runner, open Opener, dir string, caller Caller) (Decision, error) {
	p, top, enabled, err := loadGitHookPolicy(ctx, git, open, dir)
	if be, ok := asBroken(err); ok {
		return be.decide("merge"), nil
	}
	if err != nil {
		return Decision{}, err
	}
	if !enabled {
		return allow().withWarnings(p), nil
	}
	if d, err := p.denyMoved(ctx, git, open, top, "merge", caller); err != nil || !d.Allow {
		return d, err
	}
	if p.branchDeny == "" {
		return allow().withWarnings(p), nil
	}
	return deny(fmt.Sprintf("merge denied: merges onto %s go through `collab land`; %s", p.base, p.branchDeny)).withWarnings(p), nil
}

// denyMoved denies a caller whose task moved to another session. The task is the one of the
// worktree at top, which also covers a detached HEAD, else the one of the checked-out branch.
func (p policy) denyMoved(ctx context.Context, git gitx.Runner, open Opener, top, action string, caller Caller) (Decision, error) {
	if caller.Socket == "" {
		return allow(), nil
	}
	repo, err := gitx.Discover(ctx, git, top)
	if err != nil {
		return Decision{}, fmt.Errorf("discover %s: %w", top, err)
	}
	session := ""
	if caller.Session != nil {
		session = caller.Session(repo.CommonDir)
	}
	resolved, err := resolvePath(top)
	if err != nil {
		return Decision{}, err
	}
	id, why, err := releasedTask(open, repo, resolved, session, caller.Socket)
	if err != nil {
		return Decision{}, err
	}
	// A released task is closed to its receivers only: the sender commits there to continue it.
	if id != "" && why != movedAway {
		held, err := receivedBy(task.Deps{CommonDir: repo.CommonDir}, id, session, caller.Socket)
		if err != nil {
			return Decision{}, err
		}
		if !held {
			id = ""
		}
	}
	if id == "" && p.own != nil {
		moved, err := task.MovedFrom(task.Deps{CommonDir: repo.CommonDir}, p.own.ID, session, caller.Socket)
		if err != nil {
			return Decision{}, err
		}
		if moved {
			id, why = p.own.ID, movedAway
		}
	}
	if id == "" {
		return allow(), nil
	}
	return deny(fmt.Sprintf("%s denied: task %q %s. Stop work on it", action, id, why)).withWarnings(p), nil
}

// receivedBy reports whether the caller holds or held the offer of task id.
func receivedBy(deps task.Deps, id, session, socket string) (bool, error) {
	offers, err := task.Offers(deps)
	for _, o := range offers {
		if o.Task == id {
			return o.ReceivedBy(session, socket) || o.MovedFrom(session, socket), nil
		}
	}
	return false, err
}

func stagedPaths(ctx context.Context, git gitx.Runner, top string) ([]string, error) {
	out, err := git.Run(ctx, top, "diff", "--cached", "--name-only", "--no-renames", "-z")
	if err != nil {
		return nil, fmt.Errorf("list staged paths: %w", err)
	}
	var paths []string
	for p := range strings.SplitSeq(out, "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// ownChanges drops the staged paths that a merge of the base branch brings in unchanged.
// It keeps every path while no merge is in progress, or when the merged commit is not on base.
func ownChanges(ctx context.Context, git gitx.Runner, top, base string, staged []string) ([]string, error) {
	// An exit status means no merge, a commit outside base, or nothing that shows it is inside.
	if _, err := git.Run(ctx, top, "merge-base", "--is-ancestor", markerMerge, branchPrefix+base); err != nil {
		if gitx.ExitCode(err) > 0 {
			return staged, nil
		}
		return nil, fmt.Errorf("check the merged commit: %w", err)
	}
	out, err := git.Run(ctx, top, "diff", "--cached", "--name-only", "--no-renames", "-z", markerMerge)
	if err != nil {
		return nil, fmt.Errorf("compare with the merged commit: %w", err)
	}
	differs := map[string]bool{}
	for p := range strings.SplitSeq(out, "\x00") {
		differs[p] = true
	}
	var own []string
	for _, p := range staged {
		if differs[p] {
			own = append(own, p)
		}
	}
	return own, nil
}

// denyBranch blocks a direct commit on the base branch, except one git makes during a merge or rebase.
func (p policy) denyBranch(ctx context.Context, git gitx.Runner, top string, staged []string) (Decision, error) {
	busy, err := integrationInProgress(ctx, git, top)
	if err != nil {
		return Decision{}, err
	}
	if busy {
		return allow(), nil
	}
	return deny(fmt.Sprintf("commit denied: %s; staged: %s", p.branchDeny, capped(staged, ", "))), nil
}

func denyPaths(p policy, staged []string) Decision {
	var offenders []string
	for _, rel := range staged {
		if reason := p.verdict(rel); reason != "" {
			offenders = append(offenders, rel+": "+reason)
		}
	}
	if len(offenders) == 0 {
		return allow()
	}
	return deny("commit denied, staged paths not allowed here:\n" + capped(offenders, "\n"))
}

// capped joins at most maxListed items and counts the rest.
func capped(items []string, sep string) string {
	if len(items) <= maxListed {
		return strings.Join(items, sep)
	}
	return fmt.Sprintf("%s%sand %d more", strings.Join(items[:maxListed], sep), sep, len(items)-maxListed)
}

func integrationInProgress(ctx context.Context, git gitx.Runner, top string) (bool, error) {
	out, err := git.Run(ctx, top, "rev-parse", "--path-format=absolute",
		"--git-path", markerMerge, "--git-path", markerRebaseMerge, "--git-path", markerRebaseApply)
	if err != nil {
		return false, fmt.Errorf("find merge state: %w", err)
	}
	for path := range strings.SplitSeq(out, "\n") {
		if _, err := os.Lstat(path); err == nil {
			return true, nil
		}
	}
	return false, nil
}
