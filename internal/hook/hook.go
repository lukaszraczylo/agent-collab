// Package hook decides whether the editor hook or the git pre-commit hook lets a change through.
// Both layers are advisory; the merge queue checks scope again.
package hook

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

const (
	branchPrefix   = "refs/heads/"
	exitNotIgnored = 1
	exitNoCommit   = 1
	maxListed      = 20
	// stateDir is where the registry keeps its files under the git common directory.
	stateDir = "collab"
)

// Decision is the verdict of a check. Reason is set when Allow is false.
type Decision struct {
	Reason string
	// Warnings are config warnings to print once; they never change the verdict.
	Warnings []string
	Allow    bool
	// Broken marks a denial for a config that does not parse or a corrupt task record; COLLAB_HOOK_FAIL_OPEN turns it off.
	Broken bool
}

// Opener returns the registry stored under a git common dir.
type Opener func(commonDir string) registry.Registry

func allow() Decision { return Decision{Allow: true} }

func deny(reason string) Decision { return Decision{Reason: reason} }

// loadPolicy is basePolicy for a checkout that holds the opt-in marker.
// The .collab.yaml in the checkout is only that marker: a task can edit it, the base branch copy it cannot.
func loadPolicy(ctx context.Context, git gitx.Runner, open Opener, repo gitx.Repo) (p policy, ok bool, err error) {
	if _, err := os.Lstat(filepath.Join(repo.Top, config.FileName)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return policy{}, false, nil
		}
		return policy{}, false, fmt.Errorf("check %s: %w", config.FileName, err)
	}
	return basePolicy(ctx, git, open, repo)
}

// basePolicy builds the policy of the checkout at repo from the base branch config and the live tasks.
// With no live task the config comes from the checked-out branch, and only a strict base checkout yields a policy.
// ok is false when collab is not enabled there or nothing restricts the checkout.
func basePolicy(ctx context.Context, git gitx.Runner, open Opener, repo gitx.Repo) (p policy, ok bool, err error) {
	tasks, err := open(repo.CommonDir).List()
	if errors.Is(err, registry.ErrCorrupt) {
		return policy{}, false, &brokenRecordError{top: repo.Top, err: err}
	}
	if err != nil {
		return policy{}, false, fmt.Errorf("list tasks: %w", err)
	}
	idle := registry.PinnedBase(tasks) == ""
	cfg, base, err := BaseConfig(ctx, git, repo.Top, repo.Branch, tasks)
	if errors.Is(err, config.ErrNotEnabled) || err != nil && idle && unborn(ctx, git, repo.Top) {
		return policy{}, false, nil
	}
	if err != nil {
		return policy{}, false, loadError(repo.Top, base, err)
	}
	if idle && (!cfg.Strict || cfg.Base != base) {
		return policy{}, false, nil
	}
	branch := repo.Branch
	if branch == "" {
		if branch, err = task.RebaseBranch(ctx, git, repo.Top); err != nil {
			return policy{}, false, fmt.Errorf("find rebased branch: %w", err)
		}
	}
	return newPolicy(branch, base, cfg, tasks), true, nil
}

// unborn reports whether HEAD has no commit, as before the first one.
func unborn(ctx context.Context, git gitx.Runner, top string) bool {
	_, err := git.Run(ctx, top, "rev-parse", "--verify", "--quiet", "HEAD")
	return gitx.ExitCode(err) == exitNoCommit
}

// BaseConfig loads the config from the base branch: the one the live tasks pin, else checkedOut.
// The error is config.ErrNotEnabled when there is no such branch or it holds no config.
// base is set whenever a branch was read, also on error.
func BaseConfig(ctx context.Context, git gitx.Runner, dir, checkedOut string, tasks []registry.Task) (cfg *config.Config, base string, err error) {
	if base = registry.PinnedBase(tasks); base == "" {
		base = checkedOut
	}
	if base == "" {
		return nil, "", config.ErrNotEnabled
	}
	cfg, err = config.LoadRef(ctx, git, dir, branchPrefix+base)
	return cfg, base, err
}

// loadGitHookPolicy is loadCheckoutPolicy for git's hooks, which must not switch off when the
// marker is removed from a checkout whose HEAD holds it.
func loadGitHookPolicy(ctx context.Context, git gitx.Runner, open Opener, dir string) (p policy, top string, ok bool, err error) {
	if optedIn(dir) {
		return loadCheckoutPolicy(ctx, git, open, dir)
	}
	if !usedCollab(dir) {
		return policy{}, "", false, nil
	}
	repo, err := gitx.Discover(ctx, git, dir)
	if errors.Is(err, gitx.ErrNotRepo) {
		return policy{}, "", false, nil
	}
	if err != nil {
		return policy{}, "", false, fmt.Errorf("discover %s: %w", dir, err)
	}
	if repo.Top == "" {
		return policy{}, "", false, nil
	}
	// Fails on a branch without a commit and where the marker never was.
	if _, err := git.Run(ctx, repo.Top, "cat-file", "-e", "HEAD:"+config.FileName); err != nil {
		if gitx.ExitCode(err) > 0 {
			return policy{}, "", false, nil
		}
		return policy{}, "", false, fmt.Errorf("check %s at HEAD: %w", config.FileName, err)
	}
	p, ok, err = basePolicy(ctx, git, open, repo)
	if err != nil || !ok {
		return policy{}, "", false, err
	}
	return p, repo.Top, true, nil
}

// usedCollab reports whether the clone that holds dir has collab state. It starts no process,
// and reports true when it cannot tell.
func usedCollab(dir string) bool {
	resolved, err := resolvePath(dir)
	if err != nil {
		return true
	}
	top, found := findCheckout(resolved)
	if !found {
		return false
	}
	common, err := commonDir(top)
	if err != nil {
		return true
	}
	_, err = os.Lstat(filepath.Join(common, stateDir))
	return !errors.Is(err, fs.ErrNotExist)
}

// FindCommonDir returns the git common directory of the repository that holds the absolute path dir.
// It starts no process. found is false outside a repository.
func FindCommonDir(dir string) (common string, found bool, err error) {
	resolved, err := resolvePath(dir)
	if err != nil {
		return "", false, err
	}
	// git skips a .git entry that leads to no HEAD.
	for top, ok := findCheckout(resolved); ok; top, ok = findCheckout(filepath.Dir(top)) {
		common, err = commonDir(top)
		if err != nil || fileExists(filepath.Join(common, "HEAD")) {
			return common, err == nil, err
		}
		if top == filepath.Dir(top) {
			break
		}
	}
	// A bare repository has no .git entry.
	for cur := resolved; cur != filepath.Dir(cur); cur = filepath.Dir(cur) {
		if fileExists(filepath.Join(cur, "HEAD")) && fileExists(filepath.Join(cur, "objects")) &&
			fileExists(filepath.Join(cur, "refs")) {
			return cur, true, nil
		}
	}
	return "", false, nil
}

// commonDir reads the git common directory of the checkout at top from its .git entry.
func commonDir(top string) (string, error) {
	gitDir := filepath.Join(top, gitEntry)
	info, err := os.Stat(gitDir)
	if err != nil || info.IsDir() {
		return gitDir, err
	}
	link, err := os.ReadFile(gitDir) // #nosec G304 -- the .git file of the checkout
	if err != nil {
		return "", err
	}
	target, ok := strings.CutPrefix(strings.TrimSpace(string(link)), "gitdir: ")
	if !ok {
		return "", fmt.Errorf("%s holds no gitdir", gitDir)
	}
	gitDir = absFrom(top, target)
	common, err := os.ReadFile(filepath.Join(gitDir, "commondir")) // #nosec G304 G703 -- fixed name under the git dir
	if errors.Is(err, fs.ErrNotExist) {
		return gitDir, nil
	}
	if err != nil {
		return "", err
	}
	return absFrom(gitDir, strings.TrimSpace(string(common))), nil
}

func absFrom(dir, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(dir, path)
}

// loadCheckoutPolicy resolves the checkout that holds dir and loads its policy.
// It starts no git process unless that checkout opted in with .collab.yaml.
func loadCheckoutPolicy(ctx context.Context, git gitx.Runner, open Opener, dir string) (p policy, top string, ok bool, err error) {
	if !optedIn(dir) {
		return policy{}, "", false, nil
	}
	repo, err := gitx.Discover(ctx, git, dir)
	if errors.Is(err, gitx.ErrNotRepo) {
		return policy{}, "", false, nil
	}
	if err != nil {
		return policy{}, "", false, fmt.Errorf("discover %s: %w", dir, err)
	}
	if repo.Top == "" {
		return policy{}, "", false, nil
	}
	p, ok, err = loadPolicy(ctx, git, open, repo)
	if err != nil || !ok {
		return policy{}, "", false, err
	}
	return p, repo.Top, true, nil
}

func isIgnored(ctx context.Context, git gitx.Runner, top, rel string) (bool, error) {
	_, err := git.Run(ctx, top, "check-ignore", "-q", "--", rel)
	switch {
	case err == nil:
		return true, nil
	case gitx.ExitCode(err) == exitNotIgnored:
		return false, nil
	default:
		return false, fmt.Errorf("check-ignore %s: %w", rel, err)
	}
}
