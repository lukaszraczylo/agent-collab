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

// heldByOther names a live task other than in.Task whose scope covers path, unless path is shared
// or generated. Lean: Collab.Policy.exclusive.
func heldByOther(in check.Input, path string) (string, bool) {
	if scope.Allowed(path, sharedPaths(in), generatedPaths(in)) {
		return "", false
	}
	for _, c := range in.Others {
		if scope.Allowed(path, c.Prefixes) {
			return c.Owner, true
		}
	}
	return "", false
}

func allowed(in check.Input, path string) bool {
	return scope.Allowed(path, in.Task.Scope, sharedPaths(in), generatedPaths(in))
}
