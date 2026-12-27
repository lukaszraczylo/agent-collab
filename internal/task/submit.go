package task

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/green"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

const minSupersedeCommit = 7

// ErrNotGreen means require_green is set and no green record matches the head.
var ErrNotGreen = errors.New("no green record for this head")

var supersedeCommit = regexp.MustCompile(`^[0-9a-fA-F]{` + fmt.Sprint(minSupersedeCommit) + `,}$`)

// SubmitInput selects the task to queue; an empty ID means the branch checked out in dir.
type SubmitInput struct {
	ID         string
	Supersedes []registry.Supersede
}

// Submit validates a finished task and marks it queued for the merge queue.
func Submit(ctx context.Context, d Deps, dir string, in SubmitInput) (registry.Task, error) {
	supersedes, err := normalizeSupersedes(in.Supersedes)
	if err != nil {
		return registry.Task{}, err
	}
	id, err := Locate(ctx, d.Git, dir, in.ID)
	if err != nil {
		return registry.Task{}, err
	}
	var out registry.Task
	err = withLock(ctx, d.Reg, func() error {
		t, err := d.Reg.Get(id)
		if err != nil {
			return err
		}
		if err := requireSubmittable(t); err != nil {
			return err
		}
		if err := d.requireHolder(id); err != nil {
			return err
		}
		cfg, err := loadBaseConfig(ctx, d.Git, dir, t)
		if err != nil {
			return err
		}
		sha, err := d.verifyReady(ctx, t, cfg)
		if err != nil {
			return err
		}
		if cfg.RequireGreen {
			if err := d.requireGreen(ctx, t, cfg, sha); err != nil {
				return err
			}
		}
		out, err = d.queue(t, sha, supersedes)
		return err
	})
	return out, err
}

func requireSubmittable(t registry.Task) error {
	switch t.State {
	case registry.StateActive, registry.StateConflict, registry.StateRejected:
		return nil
	default:
		return fmt.Errorf("%w: task %q is %s, expected active, conflict or rejected", ErrState, t.ID, t.State)
	}
}

// verifyReady runs the git checks and returns the branch tip to submit.
func (d Deps) verifyReady(ctx context.Context, t registry.Task, cfg *config.Config) (string, error) {
	if err := requireNoRebase(ctx, d.Git, t.Worktree); err != nil {
		return "", err
	}
	if err := d.requireOnBranch(ctx, t); err != nil {
		return "", err
	}
	if err := requireClean(ctx, d.Git, t.Worktree); err != nil {
		return "", err
	}
	if err := d.requireCommits(ctx, t, t.Base); err != nil {
		return "", err
	}
	if err := d.requireInScope(ctx, t, cfg); err != nil {
		return "", err
	}
	sha, err := d.Git.Run(ctx, t.Worktree, "rev-parse", "--verify", branchPrefix+t.Branch)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", t.Branch, err)
	}
	return sha, nil
}

// requireOnBranch refuses a worktree with another HEAD: its commits are not on the task branch,
// and the landing removes the worktree.
func (d Deps) requireOnBranch(ctx context.Context, t registry.Task) error {
	head, err := d.Git.Run(ctx, t.Worktree, "rev-parse", "--symbolic-full-name", "HEAD")
	if err != nil {
		return fmt.Errorf("resolve HEAD of %s: %w", t.Worktree, err)
	}
	if head != branchPrefix+t.Branch {
		return fmt.Errorf("%w: %s does not have %s checked out; keep any commits of HEAD on that branch, then check it out",
			ErrState, t.Worktree, t.Branch)
	}
	return nil
}

// requireGreen refuses a head that has no green record for the current base tip and gate list.
func (d Deps) requireGreen(ctx context.Context, t registry.Task, cfg *config.Config, sha string) error {
	repo, err := gitx.Discover(ctx, d.Git, t.Worktree)
	if err != nil {
		return fmt.Errorf("locate clone: %w", err)
	}
	tree, err := d.Git.Run(ctx, t.Worktree, "rev-parse", "--verify", sha+"^{tree}")
	if err != nil {
		return fmt.Errorf("resolve tree of %s: %w", sha, err)
	}
	baseTip, err := d.Git.Run(ctx, t.Worktree, "rev-parse", "--verify", branchPrefix+t.Base)
	if err != nil {
		return fmt.Errorf("resolve base %s: %w", t.Base, err)
	}
	changed, err := gitx.ChangedPaths(ctx, d.Git, t.Worktree, baseTip, sha)
	if err != nil {
		return err
	}
	gates, err := cfg.GatesFor(t.Gates, changed)
	if err != nil {
		return err
	}
	found, err := green.Open(repo.CommonDir).Has(green.Key{Tree: tree, BaseTip: baseTip, Gates: green.GatesHash(gates)})
	if err != nil {
		return fmt.Errorf("look up green record: %w", err)
	}
	if !found {
		return fmt.Errorf("%w: require_green is set and %s has no record on %s; run collab sync, then collab verify",
			ErrNotGreen, t.Branch, t.Base)
	}
	return nil
}

func (d Deps) requireCommits(ctx context.Context, t registry.Task, base string) error {
	out, err := d.Git.Run(ctx, t.Worktree, "rev-list", "--count", base+".."+branchPrefix+t.Branch)
	if err != nil {
		return fmt.Errorf("count commits of %s: %w", t.Branch, err)
	}
	if out == "0" {
		return fmt.Errorf("%w: %s has nothing beyond %s", ErrNoCommits, t.Branch, base)
	}
	return nil
}

// requireInScope uses the three-dot diff, so commits that other tasks landed since the merge base do not count.
func (d Deps) requireInScope(ctx context.Context, t registry.Task, cfg *config.Config) error {
	fix := "collab scope add " + t.ID + " <prefix>, or revert the path"
	return d.requirePathsAllowed(ctx, t.Worktree, t.Base+"..."+branchPrefix+t.Branch, t.Branch, t.Scope, cfg, fix)
}

// requirePathsAllowed refuses a diff range that changes paths outside the scope, shared paths and generated paths.
// The label names the change in a git error; fix tells the worker what to do about a refused path.
func (d Deps) requirePathsAllowed(ctx context.Context, dir, diffRange, label string, want []string, cfg *config.Config, fix string) error {
	out, err := d.Git.Run(ctx, dir, "diff", "--name-only", "--no-renames", "-z", diffRange)
	if err != nil {
		return fmt.Errorf("list changes of %s: %w", label, err)
	}
	generated := cfg.GeneratedPaths()
	var bad []string
	for _, p := range splitNUL(out) {
		if !scope.Allowed(p, want, cfg.Shared, generated) {
			bad = append(bad, p)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("%w: %s (scope: %s); fix: %s", ErrOutOfScope, strings.Join(bad, ", "), strings.Join(want, ", "), fix)
	}
	return nil
}

func (d Deps) queue(t registry.Task, sha string, supersedes []registry.Supersede) (registry.Task, error) {
	t.State = registry.StateQueued
	t.QueuedAt = d.now()
	t.SubmittedSHA = sha
	t.Detail = ""
	t.Supersedes = supersedes
	if err := d.Reg.Put(t); err != nil {
		return registry.Task{}, fmt.Errorf("store task %q: %w", t.ID, err)
	}
	if err := d.journal(EventSubmitted, t.ID, map[string]string{FieldSHA: sha}); err != nil {
		return registry.Task{}, err
	}
	return d.Reg.Get(t.ID)
}

func normalizeSupersedes(in []registry.Supersede) ([]registry.Supersede, error) {
	var out []registry.Supersede
	for i, s := range in {
		if !supersedeCommit.MatchString(s.Commit) {
			return nil, fmt.Errorf("%w: entry %d needs a commit of at least %d hex characters, got %q", ErrSupersede, i, minSupersedeCommit, s.Commit)
		}
		p, err := scope.Normalize(s.Path)
		if err != nil {
			return nil, fmt.Errorf("%w: entry %d: %w", ErrSupersede, i, err)
		}
		if strings.TrimSpace(s.Reason) == "" {
			return nil, fmt.Errorf("%w: entry %d (%s) needs a reason", ErrSupersede, i, s.Commit)
		}
		out = append(out, registry.Supersede{Commit: s.Commit, Path: p, Reason: s.Reason})
	}
	return out, nil
}
