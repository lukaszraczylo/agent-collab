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

func allowed(in check.Input, path string) bool {
	return scope.Allowed(path, in.Task.Scope, sharedPaths(in), generatedPaths(in))
}
