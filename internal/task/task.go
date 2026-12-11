// Package task runs the worker side of a collab task: start, submit, abandon and sync.
package task

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// Journal events written by this package.
const (
	EventStarted   = "started"
	EventSubmitted = "submitted"
	EventAbandoned = "abandoned"
)

// Journal field names written by this package.
const (
	FieldBaseSHA = "base_sha"
	FieldScope   = "scope"
	FieldSHA     = "sha"
)

// The merge queue writes this event; Sync reads it to attribute base commits.
const (
	eventLanded     = "landed"
	fieldBaseBefore = "base_before"
	fieldBaseAfter  = "base_after"
)

const (
	defaultBase  = "main"
	branchPrefix = "refs/heads/"
	scopeSep     = ","
)

// Sentinel errors; callers match them with errors.Is.
var (
	ErrScopeClash       = errors.New("scope clashes with a live task")
	ErrDirty            = errors.New("worktree has uncommitted changes")
	ErrNoCommits        = errors.New("task branch has no commits of its own")
	ErrOutOfScope       = errors.New("changes outside the task scope")
	ErrNotTaskBranch    = errors.New("not on an agent/<id> branch")
	ErrExists           = errors.New("task already exists")
	ErrState            = errors.New("task is in the wrong state")
	ErrSupersede        = errors.New("invalid supersedes entry")
	ErrRebaseInProgress = errors.New("a rebase is already in progress")
)

// Deps are the collaborators of every task operation.
type Deps struct {
	Git gitx.Runner
	Reg registry.Registry
	// Now supplies QueuedAt; nil means time.Now.
	Now func() time.Time
}

func (d Deps) now() time.Time {
	if d.Now == nil {
		return time.Now()
	}
	return d.Now()
}

func (d Deps) journal(event, id string, fields map[string]string) error {
	if err := d.Reg.Journal(registry.Entry{Event: event, Task: id, Fields: fields}); err != nil {
		return fmt.Errorf("journal %s: %w", event, err)
	}
	return nil
}

func withLock(ctx context.Context, reg registry.Registry, fn func() error) (err error) {
	unlock, err := reg.Lock(ctx)
	if err != nil {
		return fmt.Errorf("lock registry: %w", err)
	}
	defer func() {
		if uerr := unlock(); uerr != nil {
			err = errors.Join(err, uerr)
		}
	}()
	return fn()
}

// loadConfig reads the base name from the checkout at repo.Top, then the config from the base branch.
func loadConfig(ctx context.Context, git gitx.Runner, repo gitx.Repo, dir string) (*config.Config, error) {
	base := defaultBase
	if repo.Top != "" {
		local, err := config.LoadFile(repo.Top)
		if err != nil {
			return nil, fmt.Errorf("load config: %w", err)
		}
		base = local.Base
	}
	cfg, err := config.LoadRef(ctx, git, dir, base)
	if err != nil {
		return nil, fmt.Errorf("load config from %s: %w", base, err)
	}
	return cfg, nil
}

// locate resolves the clone layout and the task id, inferring the id from the checked out branch.
func locate(ctx context.Context, git gitx.Runner, dir, id string) (gitx.Repo, string, error) {
	repo, err := gitx.Discover(ctx, git, dir)
	if err != nil {
		return gitx.Repo{}, "", fmt.Errorf("locate clone: %w", err)
	}
	if id != "" {
		if err := registry.ValidID(id); err != nil {
			return gitx.Repo{}, "", err
		}
		return repo, id, nil
	}
	branch := repo.Branch
	if branch == "" {
		rb, err := rebaseState(ctx, git, dir)
		if err != nil {
			return gitx.Repo{}, "", err
		}
		branch = rb.branch
	}
	inferred, ok := registry.IDFromBranch(branch)
	if !ok {
		return gitx.Repo{}, "", fmt.Errorf("%w: %q", ErrNotTaskBranch, branch)
	}
	return repo, inferred, nil
}

type rebase struct {
	branch string
	active bool
}

// rebaseState reports an unfinished rebase in the worktree at dir and the branch it rebases.
func rebaseState(ctx context.Context, git gitx.Runner, dir string) (rebase, error) {
	out, err := git.Run(ctx, dir, "rev-parse", "--path-format=absolute",
		"--git-path", "rebase-merge", "--git-path", "rebase-apply")
	if err != nil {
		return rebase{}, fmt.Errorf("find rebase state: %w", err)
	}
	for p := range strings.SplitSeq(out, "\n") {
		if _, err := os.Stat(p); err != nil {
			continue
		}
		rb := rebase{active: true}
		if name, err := os.ReadFile(filepath.Join(p, "head-name")); err == nil { // #nosec G304 -- path reported by git for this worktree
			rb.branch = strings.TrimPrefix(strings.TrimSpace(string(name)), branchPrefix)
		}
		return rb, nil
	}
	return rebase{}, nil
}

func requireNoRebase(ctx context.Context, git gitx.Runner, dir string) error {
	rb, err := rebaseState(ctx, git, dir)
	if err != nil {
		return err
	}
	if rb.active {
		return fmt.Errorf("%w in %s: finish it with git rebase --continue or cancel it with git rebase --abort", ErrRebaseInProgress, dir)
	}
	return nil
}

func requireClean(ctx context.Context, git gitx.Runner, worktree string) error {
	out, err := git.Run(ctx, worktree, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return fmt.Errorf("check %s is clean: %w", worktree, err)
	}
	if out == "" {
		return nil
	}
	lines := strings.Split(out, "\n")
	return fmt.Errorf("%w: %s", ErrDirty, strings.Join(lines, ", "))
}

// splitNUL splits git -z output into its non-empty fields.
func splitNUL(s string) []string {
	var out []string
	for f := range strings.SplitSeq(s, "\x00") {
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}
