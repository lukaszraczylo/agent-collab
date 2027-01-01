package task

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// EventAdopted is the journal event of a branch registered as a task after the fact.
const EventAdopted = "adopted"

const (
	adoptRefPrefix = "refs/collab/adopt/"
	adoptRefBytes  = 8
)

const adoptFix = "widen --scope, or drop the path from the branch"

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
	// Remote, when set, makes Adopt fetch the branch Ref from that remote and adopt the fetched tip.
	Remote string
	Scope  []string
	// Gates names the extra gates that the task asks for.
	Gates []string
}

// Adopt registers a branch made outside collab start as an active task on agent/<id>.
// It fetches only when Remote is set, and never pushes.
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
	label := in.Ref
	if in.Remote != "" {
		label = in.Remote + " " + in.Ref
		if in.Ref, err = d.fetchBranch(ctx, dir, in.Remote, in.Ref); err != nil {
			return registry.Task{}, err
		}
	}
	var out registry.Task
	err = withLock(ctx, d.Reg, func() error {
		var err error
		out, err = d.adoptLocked(ctx, dir, repo, in, want, label)
		return err
	})
	return out, err
}

// fetchBranch fetches one branch of a remote and returns the commit it points at.
// It fetches into a ref of its own, because another fetch can overwrite FETCH_HEAD.
func (d Deps) fetchBranch(ctx context.Context, dir, remote, branch string) (sha string, err error) {
	if remote == "" || strings.HasPrefix(remote, "-") || branch == "" || strings.HasPrefix(branch, "-") {
		return "", fmt.Errorf("%w: remote %q branch %q", ErrBadRef, remote, branch)
	}
	id := make([]byte, adoptRefBytes)
	if _, err := rand.Read(id); err != nil {
		return "", fmt.Errorf("name the fetch ref: %w", err)
	}
	ref := adoptRefPrefix + hex.EncodeToString(id)
	spec := "+" + branchPrefix + branch + ":" + ref
	// Also after a failed or interrupted fetch, which can leave the ref.
	defer func() {
		if _, derr := d.Git.Run(context.WithoutCancel(ctx), dir, "update-ref", "-d", ref); derr != nil {
			err = errors.Join(err, fmt.Errorf("delete %s: %w", ref, derr))
		}
	}()
	if _, err := d.Git.Run(ctx, dir, "fetch", "--quiet", "--no-tags", "--refmap=", "--", remote, spec); err != nil {
		return "", fmt.Errorf("fetch %s from %s: %w", branch, remote, err)
	}
	sha, err = d.Git.Run(ctx, dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("resolve %s from %s: %w", branch, remote, err)
	}
	return sha, nil
}

func (d Deps) adoptLocked(ctx context.Context, dir string, repo gitx.Repo, in AdoptInput, want []string, label string) (registry.Task, error) {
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
	gates, err := cfg.SelectGates(in.Gates, nil)
	if err != nil {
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
	if err := d.requirePathsAllowed(ctx, dir, baseSHA+".."+sha, sha, want, cfg, adoptFix); err != nil {
		return registry.Task{}, err
	}
	return d.create(ctx, dir, repo, s, newTask{
		task: registry.Task{
			ID: in.ID, Base: base, BaseSHA: baseSHA, Owner: in.Owner, Scope: want, Gates: gates,
		},
		startAt: sha,
		event:   EventAdopted,
		fields: map[string]string{
			FieldRef: label, FieldSHA: sha, FieldBaseSHA: baseSHA, FieldScope: strings.Join(want, scopeSep),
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
