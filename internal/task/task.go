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
	"github.com/lukaszraczylo/agent-collab/internal/offload"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// Journal events written by this package.
const (
	EventStarted      = "started"
	EventSubmitted    = "submitted"
	EventAbandoned    = "abandoned"
	EventScopeChanged = "scope-changed"
	EventUnsubmitted  = "unsubmitted"
	// EventProtectApproved records the coordinator's approval to change protected paths.
	EventProtectApproved = "protect-approved"
)

// Journal field names written by this package.
const (
	FieldBaseSHA = "base_sha"
	FieldScope   = "scope"
	FieldSHA     = "sha"
	FieldOwner   = "owner"
)

// The merge queue writes this event; Sync reads it to attribute base commits.
const (
	eventLanded     = "landed"
	fieldBaseBefore = "base_before"
	fieldBaseAfter  = "base_after"
)

const (
	defaultBase  = "main"
	agentPrefix  = "agent/"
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
	ErrBadBase          = errors.New("invalid base branch")
	ErrLanding          = errors.New("a landing is in progress; run abandon again when it finishes")
)

// Deps are the collaborators of every task operation.
type Deps struct {
	Git gitx.Runner
	Reg registry.Registry
	// Now supplies QueuedAt; nil means time.Now.
	Now func() time.Time
	// Notify receives each offer that Abandon withdraws, or the reason why it cannot withdraw one.
	Notify func(Offer, error)
	// Running reports whether the process of a session socket runs; nil means peers.Running.
	Running func(socket string) bool
	// CommonDir is the git common directory; only the offer and spawn operations need it.
	CommonDir string
	// Caller is the session id of the calling session, empty outside one.
	Caller string
	// CallerSocket is the messaging socket of the calling session; it counts when Caller is empty.
	CallerSocket string
	// Offload limits the peers that can receive an offer; the zero value allows all.
	Offload offload.List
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

func requireBase(t registry.Task) error {
	if t.Base == "" {
		return fmt.Errorf("%w: task %q has no recorded base branch; abandon it and start the task again", ErrState, t.ID)
	}
	return nil
}

// loadBaseConfig reads the config of the task's base branch; the task worktree never supplies it.
func loadBaseConfig(ctx context.Context, git gitx.Runner, dir string, t registry.Task) (*config.Config, error) {
	if err := requireBase(t); err != nil {
		return nil, err
	}
	cfg, err := config.LoadRef(ctx, git, dir, branchPrefix+t.Base)
	if err != nil {
		return nil, fmt.Errorf("load config from %s: %w", t.Base, err)
	}
	return cfg, nil
}

// limits reads the handoff caps from the base branch; a repository without collab has none.
func (d Deps) limits(ctx context.Context, dir string) (config.HandoffLimits, error) {
	repo, err := gitx.Discover(ctx, d.Git, dir)
	if err != nil {
		return config.HandoffLimits{}, fmt.Errorf("locate clone: %w", err)
	}
	tasks, err := d.Reg.List()
	if err != nil {
		return config.HandoffLimits{}, fmt.Errorf("list tasks: %w", err)
	}
	_, cfg, err := d.resolveBase(ctx, dir, repo, tasks)
	if errors.Is(err, config.ErrNotEnabled) {
		return config.HandoffLimits{}, nil
	}
	if err != nil {
		return config.HandoffLimits{}, err
	}
	return cfg.Handoff, nil
}

// Limits returns the handoff limits of the base branch of the clone at dir.
func Limits(ctx context.Context, d Deps, dir string) (config.HandoffLimits, error) {
	return d.limits(ctx, dir)
}

// Locate resolves the task id, inferring it from the checked out branch or the branch being rebased.
func Locate(ctx context.Context, git gitx.Runner, dir, id string) (string, error) {
	repo, err := gitx.Discover(ctx, git, dir)
	if err != nil {
		return "", fmt.Errorf("locate clone: %w", err)
	}
	if id != "" {
		if err := registry.ValidID(id); err != nil {
			return "", err
		}
		return id, nil
	}
	branch := repo.Branch
	if branch == "" {
		branch, err = RebaseBranch(ctx, git, dir)
		if err != nil {
			return "", err
		}
	}
	inferred, ok := registry.IDFromBranch(branch)
	if !ok {
		return "", fmt.Errorf("%w: %q", ErrNotTaskBranch, branch)
	}
	return inferred, nil
}

// RebaseBranch returns the branch that an unfinished rebase in the worktree at dir rebases, "" when none runs.
func RebaseBranch(ctx context.Context, git gitx.Runner, dir string) (string, error) {
	rb, err := rebaseState(ctx, git, dir)
	if err != nil {
		return "", err
	}
	return rb.branch, nil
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
