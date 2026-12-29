// Package check defines the contract between the merge queue and the checks it
// runs on a task after the rebase onto the base tip.
package check

import (
	"context"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

// Input describes one landing candidate.
type Input struct {
	Config    *config.Config
	Others    []scope.Claim // live claims of the other tasks
	Dir       string        // worktree that holds the rebased tree
	CommonDir string        // git common dir, for caches that outlive Dir
	BaseSHA   string        // revert-guard window start: the task base, or an older merge base at landing
	BaseTip   string        // base tip the task is rebased onto
	Head      string        // rebased head
	Task      registry.Task
}

// Finding is one reason to reject a landing.
type Finding struct {
	Check  string // Check.Name of the reporter
	Path   string
	Detail string
	Commit string // landed commit the finding refers to, when there is one
	Reason string // recorded reason, set only when Waived
	Line   int    // 1-based, 0 when the finding is not about one line
	Waived bool   // the task declared the finding; it is journaled and does not reject
}

// Check inspects a rebased task. An error means the check could not run.
type Check interface {
	Name() string
	Run(ctx context.Context, in Input) ([]Finding, error)
}

// Blocking returns the findings that reject a landing.
func Blocking(findings []Finding) []Finding {
	var out []Finding
	for _, f := range findings {
		if !f.Waived {
			out = append(out, f)
		}
	}
	return out
}
