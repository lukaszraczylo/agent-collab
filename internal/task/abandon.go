package task

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

const (
	keptDir       = "kept"
	collabDirName = "collab"
	ignoredMarker = "!! "
	dirSuffix     = "/"
	keptDirMode   = 0o750
	maxIgnored    = 20
)

// ErrIgnored means the worktree holds ignored files that removal would delete.
var ErrIgnored = errors.New("worktree has ignored files that no keep prefix covers")

// ErrUnlanded means the task branch holds commits that are not on the base branch.
var ErrUnlanded = errors.New("task branch has commits that are not on the base branch")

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
// Ignored files that a keep prefix covers move to <git common dir>/collab/kept/<id> first.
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
	if !discard {
		if err := d.checkRemovable(ctx, dir, repo.CommonDir, t); err != nil {
			return t, Removal{}, err
		}
	}
	if t.State.Live() {
		if t, err = Abandon(ctx, d, dir, id); err != nil {
			return t, Removal{}, err
		}
	}
	rm, err := d.removeTask(ctx, dir, repo.CommonDir, t, discard)
	return t, rm, err
}

func (d Deps) checkRemovable(ctx context.Context, dir, commonDir string, t registry.Task) error {
	if err := requireBase(t); err != nil {
		return err
	}
	if worktreeExists(t.Worktree) {
		if err := requireClean(ctx, d.Git, t.Worktree); err != nil {
			return fmt.Errorf("%w; commit it, or pass --discard to drop it", err)
		}
		if err := d.checkIgnored(ctx, dir, t); err != nil {
			return err
		}
	}
	if !d.branchExists(ctx, commonDir, t.Branch) {
		return nil
	}
	out, err := d.Git.Run(ctx, commonDir, "rev-list", "--count", branchPrefix+t.Base+".."+branchPrefix+t.Branch)
	if err != nil {
		return fmt.Errorf("count commits of %s: %w", t.Branch, err)
	}
	n, err := strconv.Atoi(out)
	if err != nil {
		return fmt.Errorf("parse commit count of %s: %w", t.Branch, err)
	}
	if n > 0 {
		return fmt.Errorf("%w: %d commit(s) on %s; land them, or pass --discard to drop them", ErrUnlanded, n, t.Branch)
	}
	return nil
}

// checkIgnored refuses when the worktree holds ignored files that no keep prefix covers.
func (d Deps) checkIgnored(ctx context.Context, dir string, t registry.Task) error {
	var keep []string
	cfg, err := loadBaseConfig(ctx, d.Git, dir, t)
	switch {
	case errors.Is(err, config.ErrNotEnabled):
	case err != nil:
		return err
	default:
		keep = cfg.Keep
	}
	lost, err := d.uncoveredIgnored(ctx, t.Worktree, keep)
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

// uncoveredIgnored lists the ignored entries of wt that removal would delete, because no keep prefix covers them.
func (d Deps) uncoveredIgnored(ctx context.Context, wt string, keep []string) ([]string, error) {
	ignored, err := d.ignoredPaths(ctx, wt)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range ignored {
		rel := strings.TrimSuffix(p, dirSuffix)
		switch {
		case covered(keep, rel):
		case rel != p && hasKeepUnder(keep, rel):
			files, err := d.ignoredPaths(ctx, wt, rel)
			if err != nil {
				return nil, err
			}
			for _, f := range files {
				if !covered(keep, f) {
					out = append(out, f)
				}
			}
		default:
			out = append(out, p)
		}
	}
	return out, nil
}

// branchExists treats any rev-parse failure as a missing branch; the delete reports a real git fault.
func (d Deps) branchExists(ctx context.Context, commonDir, branch string) bool {
	_, err := d.Git.Run(ctx, commonDir, "rev-parse", "--verify", "--quiet", branchPrefix+branch)
	return err == nil
}

func worktreeExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func (d Deps) removeTask(ctx context.Context, dir, commonDir string, t registry.Task, discard bool) (Removal, error) {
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
		// checkRemovable judged the branch against the base; git branch -d would judge it against HEAD.
		if _, err := d.Git.Run(ctx, commonDir, "branch", "-D", "--", t.Branch); err != nil {
			return rm, fmt.Errorf("delete branch %s: %w", t.Branch, err)
		}
		rm.Branch = t.Branch
	}
	return rm, nil
}

// keepIgnored moves the ignored files that a keep prefix covers out of the worktree. The queue
// package does the same after a landing, but its helper is private to it, so the git calls repeat here.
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
	moves, err := d.keepPaths(ctx, t.Worktree, cfg.Keep)
	if err != nil {
		return "", fmt.Errorf("list ignored files: %w", err)
	}
	if len(moves) == 0 {
		return "", nil
	}
	dest := filepath.Join(commonDir, collabDirName, keptDir, t.ID)
	moved := false
	for _, rel := range moves {
		target := filepath.Join(dest, rel)
		err := os.MkdirAll(filepath.Dir(target), keptDirMode)
		if err == nil {
			err = os.Rename(filepath.Join(t.Worktree, rel), target)
		}
		if errors.Is(err, syscall.EXDEV) {
			err = fmt.Errorf("%w: the worktree and %s are on different devices", err, dest)
		}
		if err != nil {
			err = fmt.Errorf("keep ignored %s: %w", rel, err)
			if moved {
				return dest, err
			}
			return "", err
		}
		moved = true
	}
	return dest, nil
}

// keepPaths lists the ignored paths of wt that a keep prefix covers.
func (d Deps) keepPaths(ctx context.Context, wt string, keep []string) ([]string, error) {
	ignored, err := d.ignoredPaths(ctx, wt)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range ignored {
		rel := strings.TrimSuffix(p, dirSuffix)
		switch {
		case covered(keep, rel):
			out = append(out, rel)
		case rel != p && hasKeepUnder(keep, rel):
			// An ignored directory is listed whole; a keep prefix below it needs the files.
			files, err := d.ignoredPaths(ctx, wt, rel)
			if err != nil {
				return nil, err
			}
			for _, f := range files {
				if covered(keep, f) {
					out = append(out, f)
				}
			}
		}
	}
	return out, nil
}

func (d Deps) ignoredPaths(ctx context.Context, wt string, within ...string) ([]string, error) {
	args := []string{"--literal-pathspecs", "status", "--porcelain", "--ignored", "-z"}
	if len(within) > 0 {
		args = append(args, "--untracked-files=all", "--")
		args = append(args, within...)
	}
	out, err := d.Git.Run(ctx, wt, args...)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range splitNUL(out) {
		if p, ok := strings.CutPrefix(entry, ignoredMarker); ok {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

func covered(keep []string, rel string) bool {
	for _, k := range keep {
		if scope.Covers(k, rel) {
			return true
		}
	}
	return false
}

func hasKeepUnder(keep []string, dir string) bool {
	for _, k := range keep {
		if scope.Covers(dir, k) {
			return true
		}
	}
	return false
}
