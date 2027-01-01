package task

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

const (
	worktreesDir = ".worktrees"
	bareTreesDir = "trees"
	excludeEntry = "/" + worktreesDir + "/"
	excludeProbe = worktreesDir + "/x"
	gitDirName   = ".git"
	infoDirName  = "info"
	excludeName  = "exclude"
	infoDirMode  = 0o750
	excludeMode  = 0o600
	exitNegative = 1 // git answers "no" to a yes-or-no query
)

// StartInput names a new task, its owner and the path prefixes it claims.
type StartInput struct {
	ID    string
	Owner string
	// Socket is that of the starting session when it is the owner.
	Socket string
	Scope  []string
	// Gates names the extra gates that the task asks for.
	Gates []string
	// AllowProtected approves changes to protected paths from the start.
	AllowProtected bool
}

// Start claims the scope and creates the task worktree on branch agent/<id>. It never fetches or pushes.
func Start(ctx context.Context, d Deps, dir string, in StartInput) (registry.Task, error) {
	if err := registry.ValidID(in.ID); err != nil {
		return registry.Task{}, err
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
		out, err = d.startLocked(ctx, dir, repo, in, want)
		return err
	})
	return out, err
}

func normalizeScope(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, errors.New("a task needs at least one scope prefix")
	}
	out := make([]string, 0, len(in))
	for _, p := range in {
		n, err := scope.Normalize(p)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}

func (d Deps) startLocked(ctx context.Context, dir string, repo gitx.Repo, in StartInput, want []string) (registry.Task, error) {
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
	slot, err := d.reserve(ctx, dir, repo, in.ID)
	if err != nil {
		return registry.Task{}, err
	}
	baseSHA, err := d.Git.Run(ctx, dir, "rev-parse", "--verify", branchPrefix+base+"^{commit}")
	if err != nil {
		return registry.Task{}, fmt.Errorf("resolve base %s: %w", base, err)
	}
	out, err := d.create(ctx, dir, repo, slot, newTask{
		task: registry.Task{
			ID: in.ID, Base: base, BaseSHA: baseSHA, Owner: in.Owner, Socket: in.Socket, Scope: want, Gates: gates, AllowProtected: in.AllowProtected,
		},
		startAt: baseSHA,
		event:   EventStarted,
		fields:  map[string]string{FieldBaseSHA: baseSHA, FieldScope: strings.Join(want, scopeSep)},
	})
	if err != nil || !in.AllowProtected {
		return out, err
	}
	return out, d.journal(EventProtectApproved, out.ID, map[string]string{FieldOwner: out.Owner})
}

// slot is the branch and worktree location reserved for a new task.
type slot struct {
	top, path, branch string
}

// newTask is a task record plus the commit its branch starts at and the journal entry that announces it.
type newTask struct {
	fields  map[string]string
	startAt string
	event   string
	task    registry.Task
}

// reserve picks the branch and worktree location of task id and checks that both are unused.
func (d Deps) reserve(ctx context.Context, dir string, repo gitx.Repo, id string) (slot, error) {
	top, path, err := worktreePath(repo, id)
	if err != nil {
		return slot{}, err
	}
	branch := registry.BranchFor(id)
	if err := d.checkUnused(ctx, dir, branch, path); err != nil {
		return slot{}, err
	}
	return slot{top: top, path: path, branch: branch}, nil
}

// create makes the worktree on the new branch at nt.startAt and stores the active task record.
// A failed record leaves no worktree or branch.
func (d Deps) create(ctx context.Context, dir string, repo gitx.Repo, s slot, nt newTask) (registry.Task, error) {
	if !repo.Bare {
		if err := d.ensureExcluded(ctx, s.top, repo.CommonDir); err != nil {
			return registry.Task{}, err
		}
	}
	if _, err := d.Git.Run(ctx, dir, "worktree", "add", "-b", s.branch, s.path, nt.startAt); err != nil {
		return registry.Task{}, fmt.Errorf("create worktree %s: %w", s.path, err)
	}
	d.CommonDir = repo.CommonDir
	if err := d.dropOffer(nt.task.ID); err != nil {
		return registry.Task{}, errors.Join(err, d.rollback(ctx, dir, s.branch, s.path))
	}
	t := nt.task
	t.Branch, t.Worktree, t.State = s.branch, s.path, registry.StateActive
	if err := d.record(t, nt.event, nt.fields); err != nil {
		return registry.Task{}, errors.Join(err, d.rollback(ctx, dir, s.branch, s.path))
	}
	stored, err := d.Reg.Get(t.ID)
	if err != nil {
		return registry.Task{}, fmt.Errorf("read back task: %w", err)
	}
	return stored, nil
}

// resolveBase picks the base branch and returns its committed config.
// Live tasks fix the base; otherwise the checkout where start runs names it.
func (d Deps) resolveBase(ctx context.Context, dir string, repo gitx.Repo, tasks []registry.Task) (string, *config.Config, error) {
	base := registry.PinnedBase(tasks)
	if base == "" {
		var err error
		if base, err = checkoutBase(repo); err != nil {
			return "", nil, err
		}
	}
	cfg, err := d.validateBase(ctx, dir, base)
	if err != nil {
		return "", nil, err
	}
	return base, cfg, nil
}

func checkoutBase(repo gitx.Repo) (string, error) {
	if repo.Top == "" {
		return defaultBase, nil
	}
	local, err := config.LoadFile(repo.Top)
	if err != nil {
		return "", fmt.Errorf("load config: %w", err)
	}
	return local.Base, nil
}

// validateBase accepts a local branch whose own committed config names it as the base.
func (d Deps) validateBase(ctx context.Context, dir, base string) (*config.Config, error) {
	switch {
	case strings.HasPrefix(base, "-"):
		return nil, fmt.Errorf("%w: %q starts with a dash", ErrBadBase, base)
	case strings.HasPrefix(base, agentPrefix):
		return nil, fmt.Errorf("%w: %q is a task branch", ErrBadBase, base)
	}
	if _, err := d.Git.Run(ctx, dir, "rev-parse", "--verify", "--quiet", branchPrefix+base); err != nil {
		if gitx.ExitCode(err) == exitNegative {
			return nil, fmt.Errorf("%w: branch %q does not exist", ErrBadBase, base)
		}
		return nil, fmt.Errorf("check base %s: %w", base, err)
	}
	cfg, err := config.LoadRef(ctx, d.Git, dir, branchPrefix+base)
	if err != nil {
		return nil, fmt.Errorf("load config from %s: %w", base, err)
	}
	if cfg.Base != base {
		return nil, fmt.Errorf("%w: %s on %q names base %q", ErrBadBase, config.FileName, base, cfg.Base)
	}
	return cfg, nil
}

func (d Deps) record(t registry.Task, event string, fields map[string]string) error {
	if err := d.Reg.Put(t); err != nil {
		return fmt.Errorf("store task %q: %w", t.ID, err)
	}
	if err := d.journal(event, t.ID, fields); err != nil {
		// The caller rolls the worktree back, so the record must not hold the scope.
		t.State = registry.StateAbandoned
		return errors.Join(err, d.Reg.Put(t))
	}
	return nil
}

// rollback removes what create made, so a failed start or adopt leaves no worktree or branch.
func (d Deps) rollback(ctx context.Context, dir, branch, path string) error {
	_, rmErr := d.Git.Run(ctx, dir, "worktree", "remove", "--force", path)
	_, brErr := d.Git.Run(ctx, dir, "branch", "-D", branch)
	return errors.Join(rmErr, brErr)
}

func checkFree(tasks []registry.Task, id string, want, shared []string) error {
	for _, t := range tasks {
		if t.ID == id && t.State.Live() {
			return fmt.Errorf("%w: task %q is %s", ErrExists, id, t.State)
		}
	}
	clashes := scope.Clashes(want, registry.Claims(tasks, ""), shared)
	if len(clashes) == 0 {
		return nil
	}
	lines := make([]string, len(clashes))
	for i, c := range clashes {
		lines[i] = fmt.Sprintf("%q overlaps %q held by task %q", c.Prefix, c.OtherPrefix, c.Other)
	}
	return fmt.Errorf("%w: %s", ErrScopeClash, strings.Join(lines, "; "))
}

// worktreePath returns the main checkout top (empty for bare layouts) and the task worktree path.
func worktreePath(repo gitx.Repo, id string) (top, path string, err error) {
	if repo.Bare {
		return "", filepath.Join(repo.CommonDir, bareTreesDir, id), nil
	}
	if filepath.Base(repo.CommonDir) != gitDirName {
		return "", "", fmt.Errorf("unsupported layout: git dir %s does not end in %s", repo.CommonDir, gitDirName)
	}
	top = filepath.Dir(repo.CommonDir)
	return top, filepath.Join(top, worktreesDir, id), nil
}

func (d Deps) checkUnused(ctx context.Context, dir, branch, path string) error {
	_, err := d.Git.Run(ctx, dir, "rev-parse", "--verify", "--quiet", branchPrefix+branch)
	switch {
	case err == nil:
		return fmt.Errorf("%w: branch %s exists", ErrExists, branch)
	case gitx.ExitCode(err) != exitNegative:
		return fmt.Errorf("check branch %s: %w", branch, err)
	}
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("%w: %s exists", ErrExists, path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("check %s: %w", path, err)
	}
	return nil
}

// ensureExcluded hides .worktrees/ through info/exclude, never through the tracked .gitignore.
func (d Deps) ensureExcluded(ctx context.Context, top, commonDir string) error {
	_, err := d.Git.Run(ctx, top, "check-ignore", "-q", "--", excludeProbe)
	switch {
	case err == nil:
		return nil
	case gitx.ExitCode(err) != exitNegative:
		return fmt.Errorf("check %s is ignored: %w", worktreesDir, err)
	}
	return appendExclude(filepath.Join(commonDir, infoDirName), excludeEntry)
}

func appendExclude(infoDir, entry string) error {
	if err := os.MkdirAll(infoDir, infoDirMode); err != nil {
		return fmt.Errorf("create %s: %w", infoDir, err)
	}
	path := filepath.Join(infoDir, excludeName)
	existing, err := os.ReadFile(path) // #nosec G304 -- fixed name under the git common dir
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if len(existing) > 0 && !strings.HasSuffix(string(existing), "\n") {
		entry = "\n" + entry
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, excludeMode) // #nosec G304 -- fixed name under the git common dir
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	if _, err := f.WriteString(entry + "\n"); err != nil {
		return errors.Join(fmt.Errorf("write %s: %w", path, err), f.Close())
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	return nil
}
