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
	Scope []string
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
	cfg, err := loadConfig(ctx, d.Git, repo, dir)
	if err != nil {
		return registry.Task{}, err
	}
	var out registry.Task
	err = withLock(ctx, d.Reg, func() error {
		var err error
		out, err = d.startLocked(ctx, dir, repo, cfg, in, want)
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

func (d Deps) startLocked(ctx context.Context, dir string, repo gitx.Repo, cfg *config.Config, in StartInput, want []string) (registry.Task, error) {
	tasks, err := d.Reg.List()
	if err != nil {
		return registry.Task{}, fmt.Errorf("list tasks: %w", err)
	}
	if err := checkFree(tasks, in.ID, want, cfg.Shared); err != nil {
		return registry.Task{}, err
	}
	top, path, err := worktreePath(repo, in.ID)
	if err != nil {
		return registry.Task{}, err
	}
	branch := registry.BranchFor(in.ID)
	if err := d.checkUnused(ctx, dir, branch, path); err != nil {
		return registry.Task{}, err
	}
	baseSHA, err := d.Git.Run(ctx, dir, "rev-parse", "--verify", cfg.Base+"^{commit}")
	if err != nil {
		return registry.Task{}, fmt.Errorf("resolve base %s: %w", cfg.Base, err)
	}
	if !repo.Bare {
		if err := d.ensureExcluded(ctx, top, repo.CommonDir); err != nil {
			return registry.Task{}, err
		}
	}
	if _, err := d.Git.Run(ctx, dir, "worktree", "add", "-b", branch, path, baseSHA); err != nil {
		return registry.Task{}, fmt.Errorf("create worktree %s: %w", path, err)
	}
	t := registry.Task{
		ID: in.ID, Branch: branch, BaseSHA: baseSHA, Owner: in.Owner,
		Worktree: path, State: registry.StateActive, Scope: want,
	}
	if err := d.record(t); err != nil {
		return registry.Task{}, errors.Join(err, d.rollback(ctx, dir, branch, path))
	}
	stored, err := d.Reg.Get(in.ID)
	if err != nil {
		return registry.Task{}, fmt.Errorf("read back task: %w", err)
	}
	return stored, nil
}

func (d Deps) record(t registry.Task) error {
	if err := d.Reg.Put(t); err != nil {
		return fmt.Errorf("store task %q: %w", t.ID, err)
	}
	return d.journal(EventStarted, t.ID, map[string]string{
		FieldBaseSHA: t.BaseSHA,
		FieldScope:   strings.Join(t.Scope, scopeSep),
	})
}

// rollback removes what startLocked created, so a failed start leaves no worktree or branch.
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
