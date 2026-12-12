package task

import (
	"context"
	"fmt"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

// LooseScope warns about each prefix that covers no tracked path at rev but starts the name of
// one: the usual mistake of writing a file-name prefix where scope matches whole path components.
// A prefix for a new file or directory covers nothing yet and gets no warning.
func LooseScope(ctx context.Context, git gitx.Runner, dir, rev string, prefixes []string) ([]string, error) {
	out, err := git.Run(ctx, dir, "ls-tree", "-r", "--name-only", "--full-tree", rev)
	if err != nil {
		return nil, fmt.Errorf("list tracked paths at %s: %w", rev, err)
	}
	paths := strings.Split(out, "\n")
	var warnings []string
	for _, p := range prefixes {
		if near, loose := looseMatch(p, paths); loose {
			warnings = append(warnings, fmt.Sprintf(
				"scope prefix %q covers no tracked path; prefixes match whole path components, so it does not cover %q", p, near))
		}
	}
	return warnings, nil
}

// looseMatch returns the first path that p names only as a string prefix, when p covers no path.
func looseMatch(p string, paths []string) (string, bool) {
	var near string
	for _, path := range paths {
		if scope.Covers(p, path) {
			return "", false
		}
		if near == "" && strings.HasPrefix(path, p) {
			near = path
		}
	}
	return near, near != ""
}
