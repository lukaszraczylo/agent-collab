// Package leftover holds the post-rebase checks for conflict markers, scope and the ratchet.
package leftover

import (
	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

// generatedPaths and sharedPaths tolerate a nil config so a check never panics on partial input.
func generatedPaths(in check.Input) []string {
	if in.Config == nil {
		return nil
	}
	return in.Config.GeneratedPaths()
}

func sharedPaths(in check.Input) []string {
	if in.Config == nil {
		return nil
	}
	return in.Config.Shared
}

// OverlapCause says why two live claims both cover path, which the exact shared and generated lists
// do not. Lean: Collab.Policy.refusal_without_drift_is_spelling.
func OverlapCause(path string, shared, generated []string) string {
	if scope.AllowedFold(path, shared, generated) {
		return "a shared or generated entry matches it only in another letter case, so spell the path as that entry does"
	}
	return "the shared paths changed after the tasks started"
}

// heldByOther names a live task other than in.Task whose scope covers path in any letter case, unless
// path is shared or generated. Lean: Collab.Policy.exclusive.
func heldByOther(in check.Input, path string) (string, bool) {
	if scope.Allowed(path, sharedPaths(in), generatedPaths(in)) {
		return "", false
	}
	for _, c := range in.Others {
		if scope.AllowedFold(path, c.Prefixes) {
			return c.Owner, true
		}
	}
	return "", false
}

func allowed(in check.Input, path string) bool {
	return scope.Allowed(path, in.Task.Scope, sharedPaths(in), generatedPaths(in))
}
