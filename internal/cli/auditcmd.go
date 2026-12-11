package cli

import (
	"context"
	"fmt"

	"github.com/lukaszraczylo/agent-collab/internal/audit"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func unjournalledLine(n int) string {
	return fmt.Sprintf("%d commit(s) reached the base branch outside collab land; run `collab doctor`", n)
}

// auditBase lists the commits that skipped the queue. When tasks is nil it reads them from reg,
// ignoring task files it cannot decode. An audit failure is a warning, never an error: status and
// land must work without it.
func (a *app) auditBase(ctx context.Context, reg registry.Registry, commonDir string, tasks []registry.Task) []audit.Commit {
	if tasks == nil {
		var err error
		if tasks, _, err = reg.Scan(); err != nil {
			a.printf(a.env.Stderr, "%scannot audit base commits: %s\n", warnPrefix, oneLine(err.Error()))
			return []audit.Commit{}
		}
	}
	entries, err := reg.Entries()
	if err == nil {
		var commits []audit.Commit
		if commits, err = audit.Unjournalled(ctx, a.env.Git, commonDir, tasks, entries); err == nil {
			return nonNil(commits)
		}
	}
	a.printf(a.env.Stderr, "%scannot audit base commits: %s\n", warnPrefix, oneLine(err.Error()))
	return []audit.Commit{}
}

func nonNil(c []audit.Commit) []audit.Commit {
	if c == nil {
		return []audit.Commit{}
	}
	return c
}
