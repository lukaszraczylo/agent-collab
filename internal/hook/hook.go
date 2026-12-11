// Package hook decides whether the editor hook or the git pre-commit hook lets a change through.
// Both layers are advisory; the merge queue checks scope again.
package hook

import (
	"context"
	"errors"
	"fmt"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	exitNotIgnored = 1
	maxListed      = 20
)

// Decision is the verdict of a check. Reason is set when Allow is false.
type Decision struct {
	Reason string
	Allow  bool
}

// Opener returns the registry stored under a git common dir.
type Opener func(commonDir string) registry.Registry

func allow() Decision { return Decision{Allow: true} }

func deny(reason string) Decision { return Decision{Reason: reason} }

// loadPolicy builds the policy of the checkout at repo from its config and live tasks.
// ok is false when collab is not enabled there.
func loadPolicy(open Opener, repo gitx.Repo) (p policy, ok bool, err error) {
	cfg, err := config.LoadFile(repo.Top)
	if errors.Is(err, config.ErrNotEnabled) {
		return policy{}, false, nil
	}
	if err != nil {
		return policy{}, false, fmt.Errorf("load config: %w", err)
	}
	tasks, err := open(repo.CommonDir).List()
	if err != nil {
		return policy{}, false, fmt.Errorf("list tasks: %w", err)
	}
	return newPolicy(repo.Branch, cfg, tasks), true, nil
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
