package leftover

import (
	"context"
	"fmt"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/diffx"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
)

// ScopeName is the Check.Name of the scope check.
const ScopeName = "scope"

type scopeCheck struct {
	git gitx.Runner
}

// Scope returns the check that rejects paths outside the task scope, the shared paths and the generated paths.
func Scope(git gitx.Runner) check.Check {
	return scopeCheck{git: git}
}

// Name implements check.Check.
func (scopeCheck) Name() string { return ScopeName }

// Run implements check.Check. It reports every changed, added or deleted path outside the allowed lists.
func (s scopeCheck) Run(ctx context.Context, in check.Input) ([]check.Finding, error) {
	names, err := diffx.Names(ctx, s.git, in.Dir, in.BaseTip, in.Head)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ScopeName, err)
	}
	var findings []check.Finding
	for _, p := range names {
		if !allowed(in, p) {
			findings = append(findings, check.Finding{
				Check:  ScopeName,
				Path:   p,
				Detail: "path is outside the task scope, the shared paths and the generated paths",
			})
			continue
		}
		if holder, held := heldByOther(in, p); held {
			findings = append(findings, check.Finding{
				Check: ScopeName,
				Path:  p,
				Detail: fmt.Sprintf("path is also in the scope of live task %q; %s",
					holder, OverlapCause(p, sharedPaths(in), generatedPaths(in))),
			})
		}
	}
	return findings, nil
}
