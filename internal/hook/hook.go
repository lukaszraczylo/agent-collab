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

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

const (
	branchPrefix   = "refs/heads/"
	exitNotIgnored = 1
	maxListed      = 20
)

// Decision is the verdict of a check. Reason is set when Allow is false.
type Decision struct {
	Reason string
	// Warnings are config warnings to print once; they never change the verdict.
	Warnings []string
	Allow    bool
	// Broken marks a denial for a config that does not parse; COLLAB_HOOK_FAIL_OPEN turns it off.
	Broken bool
}

// Opener returns the registry stored under a git common dir.
type Opener func(commonDir string) registry.Registry

func allow() Decision { return Decision{Allow: true} }

func deny(reason string) Decision { return Decision{Reason: reason} }

// loadPolicy builds the policy of the checkout at repo from the base branch config and the live tasks.
// The .collab.yaml in the checkout is only the opt-in marker: a task can edit it, the base branch copy it cannot.
// With no live task the config comes from the checked-out branch, and only a strict base checkout yields a policy.
// ok is false when collab is not enabled there or nothing restricts the checkout.
func loadPolicy(ctx context.Context, git gitx.Runner, open Opener, repo gitx.Repo) (p policy, ok bool, err error) {
	if _, err := os.Lstat(filepath.Join(repo.Top, config.FileName)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return policy{}, false, nil
		}
		return policy{}, false, fmt.Errorf("check %s: %w", config.FileName, err)
	}
	tasks, err := open(repo.CommonDir).List()
	if err != nil {
		return policy{}, false, fmt.Errorf("list tasks: %w", err)
	}
	idle := registry.PinnedBase(tasks) == ""
	cfg, base, err := BaseConfig(ctx, git, repo.Top, repo.Branch, tasks)
	if errors.Is(err, config.ErrNotEnabled) {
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
