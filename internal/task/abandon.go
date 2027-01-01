package task

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/keep"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	keptDir       = "kept"
	collabDirName = "collab"
	maxIgnored    = 20
)

// ErrIgnored means the worktree holds ignored files that removal would delete.
var ErrIgnored = errors.New("worktree has ignored files that no keep prefix covers")

// ErrUnlanded means the task branch holds commits that are not on the base branch.
var ErrUnlanded = errors.New("task branch has commits that are not on the base branch")

// ErrStranded means the detached HEAD of the task worktree holds commits that removal would strand.
var ErrStranded = errors.New("worktree has commits on a detached HEAD")

// Removal lists what Remove deleted. Empty fields mean nothing of that kind existed.
type Removal struct {
	Worktree string
	Branch   string
	// Kept is the directory that holds the ignored files a keep prefix covered.
	Kept string
}

// Abandon releases the scope of a live task. The worktree and branch stay for the operator.
// A queued task cannot be abandoned while a landing runs; Abandon then returns ErrLanding.
func Abandon(ctx context.Context, d Deps, _ string, id string) (out registry.Task, err error) {
	if err := registry.ValidID(id); err != nil {
		return registry.Task{}, err
	}
	unland, err := d.Reg.LandLock(ctx, false)
	landing := errors.Is(err, registry.ErrBusy)
	switch {
	case landing:
	case err != nil:
		return registry.Task{}, fmt.Errorf("lock landing: %w", err)
	default:
		defer func() {
			if uerr := unland(); uerr != nil {
				err = errors.Join(err, uerr)
			}
		}()
	}
	err = withLock(ctx, d.Reg, func() error {
		t, err := d.Reg.Get(id)
		if err != nil {
			return err
		}
		if !t.State.Live() {
			return fmt.Errorf("%w: task %q is %s, only a live task can be abandoned", ErrState, id, t.State)
		}
		if landing && t.State == registry.StateQueued {
			return ErrLanding
		}
		t.State = registry.StateAbandoned
		if err := d.Reg.Put(t); err != nil {
			return fmt.Errorf("store task %q: %w", id, err)
		}
		// Under the same lock, so no reap can close the offer as done first.
		defer d.withdraw(t)
		if err := d.journal(EventAbandoned, id, nil); err != nil {
			return err
		}
		out, err = d.Reg.Get(id)
		return err
	})
	return out, err
}

// Remove abandons the task if it is still live, then deletes its worktree and branch.
// It refuses uncommitted changes and commits that are not on the base unless discard is set.
// It always refuses a branch that another worktree uses.
// Ignored files that a keep prefix covers move to <git common dir>/collab/kept/<id> first,
// or to <id>.2 and up when that directory exists.
func Remove(ctx context.Context, d Deps, dir, id string, discard bool) (registry.Task, Removal, error) {
	if err := registry.ValidID(id); err != nil {
		return registry.Task{}, Removal{}, err
	}
	repo, err := gitx.Discover(ctx, d.Git, dir)
	if err != nil {
		return registry.Task{}, Removal{}, fmt.Errorf("locate repository: %w", err)
	}
	t, err := d.Reg.Get(id)
	if err != nil {
		return registry.Task{}, Removal{}, err
	}
	if !t.State.Live() && t.State != registry.StateAbandoned {
		return t, Removal{}, fmt.Errorf("%w: task %q is %s, only a live or abandoned task can be removed", ErrState, id, t.State)
	}
	// Check first, so a refusal leaves the task live and a rerun with discard still works.
	var tip string
	if discard {
		err = d.requireBranchFree(ctx, repo.CommonDir, t)
	} else {
		tip, err = d.checkRemovable(ctx, dir, repo.CommonDir, t)
	}
	if err != nil {
		return t, Removal{}, err
	}
	if t.State.Live() {
		if t, err = Abandon(ctx, d, dir, id); err != nil {
			return t, Removal{}, err
		}
	}
	rm, err := d.removeTask(ctx, dir, repo.CommonDir, t, tip, discard)
	return t, rm, err
}

// checkRemovable returns the branch tip that it judged, or "" when the branch does not exist.
func (d Deps) checkRemovable(ctx context.Context, dir, commonDir string, t registry.Task) (string, error) {
	if err := requireBase(t); err != nil {
		return "", err
	}
	if worktreeExists(t.Worktree) {
		if err := requireClean(ctx, d.Git, t.Worktree); err != nil {
			return "", fmt.Errorf("%w; commit it, or pass --discard to drop it", err)
		}
		if err := d.checkIgnored(ctx, dir, t); err != nil {
			return "", err
		}
		if err := d.requireHeadKept(ctx, t); err != nil {
			return "", err
		}
	}
	if !d.branchExists(ctx, commonDir, t.Branch) {
		return "", nil
	}
	if err := d.requireBranchFree(ctx, commonDir, t); err != nil {
		return "", err
	}
	tip, err := d.Git.Run(ctx, commonDir, "rev-parse", "--verify", branchPrefix+t.Branch)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", t.Branch, err)
	}
	out, err := d.Git.Run(ctx, commonDir, "rev-list", "--count", branchPrefix+t.Base+".."+tip)
	if err != nil {
		return "", fmt.Errorf("count commits of %s: %w", t.Branch, err)
	}
	n, err := strconv.Atoi(out)
	if err != nil {
		return "", fmt.Errorf("parse commit count of %s: %w", t.Branch, err)
	}
	if n > 0 {
		return "", fmt.Errorf("%w: %d commit(s) on %s; land them, or pass --discard to drop them", ErrUnlanded, n, t.Branch)
	}
	return tip, nil
}

// requireHeadKept refuses a detached HEAD with commits that no surviving branch, tag or remote ref holds.
func (d Deps) requireHeadKept(ctx context.Context, t registry.Task) error {
	_, err := d.Git.Run(ctx, t.Worktree, "symbolic-ref", "--quiet", "HEAD")
	if err == nil {
		return nil
	}
	if gitx.ExitCode(err) != exitNegative {
		return fmt.Errorf("read HEAD of %s: %w", t.Worktree, err)
	}
	n, err := d.Git.Run(ctx, t.Worktree, "rev-list", "--count", "HEAD", "--not",
		"--exclude="+t.Branch, "--branches", "--tags", "--remotes")
	if err != nil {
		return fmt.Errorf("count commits of the detached HEAD of %s: %w", t.Worktree, err)
	}
	if n != "0" {
		return fmt.Errorf("%w: %s commit(s) in %s; put them on a branch, or pass --discard to drop them", ErrStranded, n, t.Worktree)
	}
	return nil
}

// requireBranchFree refuses a task branch that another worktree uses, before anything changes.
// The delete checks again.
func (d Deps) requireBranchFree(ctx context.Context, commonDir string, t registry.Task) error {
	if !d.branchExists(ctx, commonDir, t.Branch) {
		return nil
	}
	var removing string
	if worktreeExists(t.Worktree) {
		removing = t.Worktree
	}
	err := queue.BranchInUse(ctx, d.Git, commonDir, t.Branch, removing)
	if err != nil && removing == "" && d.staleCheckout(ctx, commonDir, t) {
		// Not "git worktree prune", which also drops entries that alone hold detached commits.
		return fmt.Errorf("%w; the directory of the task worktree is gone: run git worktree remove %q, then run this command again", err, t.Worktree)
	}
	return err
}

// staleCheckout reports a prunable entry at the task worktree path with the task branch checked out.
func (d Deps) staleCheckout(ctx context.Context, commonDir string, t registry.Task) bool {
	out, err := d.Git.Run(ctx, commonDir, "worktree", "list", "--porcelain")
	if err != nil {
		return false
	}
	for entry := range strings.SplitSeq(out, "\n\n") {
		lines := strings.Split(entry, "\n")
		if lines[0] == "worktree "+t.Worktree {
			return slices.Contains(lines, "branch "+branchPrefix+t.Branch) &&
				slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "prunable") })
		}
	}
	return false
}

// checkIgnored refuses when the worktree holds ignored files that no keep prefix covers.
func (d Deps) checkIgnored(ctx context.Context, dir string, t registry.Task) error {
	var prefixes []string
	cfg, err := loadBaseConfig(ctx, d.Git, dir, t)
	switch {
	case errors.Is(err, config.ErrNotEnabled):
	case err != nil:
		return err
	default:
		prefixes = cfg.Keep
	}
	_, lost, err := keep.Split(ctx, d.Git, t.Worktree, prefixes)
	if err != nil {
		return fmt.Errorf("list ignored files: %w", err)
	}
	if len(lost) == 0 {
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d would be deleted:", len(lost))
	for _, p := range lost[:min(len(lost), maxIgnored)] {
		b.WriteString("\n  " + p)
	}
	if more := len(lost) - maxIgnored; more > 0 {
		fmt.Fprintf(&b, "\n  and %d more", more)
	}
	b.WriteString("\npass --discard to drop them")
	return fmt.Errorf("%w: %s", ErrIgnored, b.String())
}

// branchExists treats any rev-parse failure as a missing branch; the delete reports a real git fault.
func (d Deps) branchExists(ctx context.Context, commonDir, branch string) bool {
	_, err := d.Git.Run(ctx, commonDir, "rev-parse", "--verify", "--quiet", branchPrefix+branch)
	return err == nil
}

// deleteBranch forces the delete with discard. Otherwise the branch must still be at the tip
// that checkRemovable judged against the base; git branch -d would judge it against HEAD.
func (d Deps) deleteBranch(ctx context.Context, commonDir, branch, tip string, discard bool) error {
	if discard {
		_, err := d.Git.Run(ctx, commonDir, "branch", "-D", "--", branch)
		return err
	}
	if tip == "" {
		return errors.New("the branch appeared after the safety check")
	}
	return queue.DeleteBranch(ctx, d.Git, commonDir, branch, tip)
}

func worktreeExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func (d Deps) removeTask(ctx context.Context, dir, commonDir string, t registry.Task, tip string, discard bool) (Removal, error) {
	var rm Removal
	if worktreeExists(t.Worktree) {
		kept, err := d.keepIgnored(ctx, dir, commonDir, t)
		rm.Kept = kept
		if err != nil {
			return rm, err
		}
		args := []string{"worktree", "remove"}
		if discard {
			args = append(args, "--force")
		}
		if _, err := d.Git.Run(ctx, commonDir, append(args, "--", t.Worktree)...); err != nil {
			return rm, fmt.Errorf("remove worktree %s: %w", t.Worktree, err)
		}
		rm.Worktree = t.Worktree
	}
	if d.branchExists(ctx, commonDir, t.Branch) {
		if err := d.deleteBranch(ctx, commonDir, t.Branch, tip, discard); err != nil {
			return rm, fmt.Errorf("delete branch %s: %w", t.Branch, err)
		}
		rm.Branch = t.Branch
	}
	return rm, nil
}

// keepIgnored moves the ignored files that a keep prefix covers out of the worktree.
func (d Deps) keepIgnored(ctx context.Context, dir, commonDir string, t registry.Task) (string, error) {
	cfg, err := loadBaseConfig(ctx, d.Git, dir, t)
	if errors.Is(err, config.ErrNotEnabled) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if len(cfg.Keep) == 0 {
		return "", nil
	}
	moves, _, err := keep.Split(ctx, d.Git, t.Worktree, cfg.Keep)
	if err != nil {
		return "", fmt.Errorf("list ignored files: %w", err)
	}
	return keep.Move(filepath.Join(commonDir, collabDirName, keptDir), t.ID, t.Worktree, moves)
}
