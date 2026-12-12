package task

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

// EventAdopted is the journal event of a branch registered as a task after the fact.
const EventAdopted = "adopted"

// FieldRef is the journal field that names the adopted ref.
const FieldRef = "ref"

// Sentinel errors of Adopt; callers match them with errors.Is.
var (
	ErrBadRef        = errors.New("invalid ref to adopt")
	ErrNoMergeBase   = errors.New("ref shares no history with the base branch")
	ErrNothingToLand = errors.New("ref is already merged into the base branch")
)

// AdoptInput names the task to create, the existing ref it adopts and the path prefixes it claims.
type AdoptInput struct {
	ID    string
	Ref   string
	Owner string
	Scope []string
}

// Adopt registers a branch made outside collab start as an active task on agent/<id>. It never fetches or pushes.
func Adopt(ctx context.Context, d Deps, dir string, in AdoptInput) (registry.Task, error) {
	if err := registry.ValidID(in.ID); err != nil {
		return registry.Task{}, err
	}
	if in.Ref == "" || strings.HasPrefix(in.Ref, "-") {
		return registry.Task{}, fmt.Errorf("%w: %q", ErrBadRef, in.Ref)
	}
	want, err := normalizeScope(in.Scope)
	if err != nil {
		return registry.Task{}, err
	}
	repo, err := gitx.Discover(ctx, d.Git, dir)
	if err != nil {
		return registry.Task{}, fmt.Errorf("locate clone: %w", err)
	}
	var out registry.Task
	err = withLock(ctx, d.Reg, func() error {
		var err error
		out, err = d.adoptLocked(ctx, dir, repo, in, want)
		return err
	})
	return out, err
}

func (d Deps) adoptLocked(ctx context.Context, dir string, repo gitx.Repo, in AdoptInput, want []string) (registry.Task, error) {
	tasks, err := d.Reg.List()
	if err != nil {
		return registry.Task{}, fmt.Errorf("list tasks: %w", err)
	}
	base, cfg, err := d.resolveBase(ctx, dir, repo, tasks)
	if err != nil {
		return registry.Task{}, err
	}
	if err := checkFree(tasks, in.ID, want, cfg.Shared); err != nil {
		return registry.Task{}, err
	}
	s, err := d.reserve(ctx, dir, repo, in.ID)
	if err != nil {
		return registry.Task{}, err
	}
	sha, baseSHA, err := d.mergeBase(ctx, dir, in.Ref, base)
	if err != nil {
		return registry.Task{}, err
	}
	if err := d.requireAdoptScope(ctx, dir, baseSHA, sha, want, cfg); err != nil {
		return registry.Task{}, err
	}
	return d.create(ctx, dir, repo, s, newTask{
		task: registry.Task{
			ID: in.ID, Base: base, BaseSHA: baseSHA, Owner: in.Owner, Scope: want,
		},
		startAt: sha,
		event:   EventAdopted,
		fields: map[string]string{
			FieldRef: in.Ref, FieldSHA: sha, FieldBaseSHA: baseSHA, FieldScope: strings.Join(want, scopeSep),
		},
	})
}

// mergeBase resolves ref to a commit and returns it with its merge base against the base branch tip.
func (d Deps) mergeBase(ctx context.Context, dir, ref, base string) (sha, baseSHA string, err error) {
	sha, err = d.Git.Run(ctx, dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		if gitx.ExitCode(err) == exitNegative {
			return "", "", fmt.Errorf("%w: %q is not a commit", ErrBadRef, ref)
		}
		return "", "", fmt.Errorf("resolve %s: %w", ref, err)
	}
	baseSHA, err = d.Git.Run(ctx, dir, "merge-base", sha, branchPrefix+base)
	if err != nil {
		if gitx.ExitCode(err) == exitNegative {
			return "", "", fmt.Errorf("%w: %s and %s", ErrNoMergeBase, ref, base)
		}
		return "", "", fmt.Errorf("find merge base of %s and %s: %w", ref, base, err)
	}
	if baseSHA == sha {
		return "", "", fmt.Errorf("%w: %s is an ancestor of %s", ErrNothingToLand, ref, base)
	}
	return sha, baseSHA, nil
}

// requireAdoptScope refuses a branch that changes paths outside the scope, shared paths and generated paths.
func (d Deps) requireAdoptScope(ctx context.Context, dir, baseSHA, sha string, want []string, cfg *config.Config) error {
	out, err := d.Git.Run(ctx, dir, "diff", "--name-only", "--no-renames", "-z", baseSHA, sha)
	if err != nil {
		return fmt.Errorf("list changes of %s: %w", sha, err)
	}
	generated := cfg.GeneratedPaths()
	var bad []string
	for _, p := range splitNUL(out) {
		if !scope.Allowed(p, want, cfg.Shared, generated) {
			bad = append(bad, p)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("%w: %s (scope: %s)", ErrOutOfScope, strings.Join(bad, ", "), strings.Join(want, ", "))
	}
	return nil
}
