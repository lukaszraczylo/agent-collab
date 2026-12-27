package hook_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func TestCheckCommitMergeOfBase(t *testing.T) {
	t.Parallel()
	// setup returns a task worktree stopped in a resolved, uncommitted merge of ref.
	setup := func(t *testing.T, ref string) (*env, string) {
		t.Helper()
		e := newEnv(t)
		e.Write("pkg/a/x.go", "base\n")
		e.Write("cmd/old.go", "old\n")
		e.Commit("seed", "pkg/a/x.go", "cmd/old.go")
		wt := e.task(t, "a", registry.StateActive, "pkg/a")
		e.Write(".worktrees/a/pkg/a/x.go", "task\n")
		e.RunIn(wt, "commit", "-qam", "task edit")
		e.Run("branch", "side")
		e.Write("pkg/a/x.go", "main\n")
		e.Write("cmd/new.go", "new\n")
		e.Run("rm", "-q", "cmd/old.go")
		e.Commit("main edit", "pkg/a/x.go", "cmd/new.go")
		side := filepath.Join(e.Dir, ".worktrees", "side")
		e.Run("worktree", "add", "-q", side, "side")
		e.Write(".worktrees/side/cmd/side.go", "side\n")
		e.RunIn(side, "add", "cmd/side.go")
		e.RunIn(side, "commit", "-qm", "side edit")
		_, err := e.Git.Run(t.Context(), wt, "merge", "--no-ff", "--no-commit", ref)
		if ref == "main" {
			require.Error(t, err, "the merge must stop on a conflict")
			e.Write(".worktrees/a/pkg/a/x.go", "both\n")
			e.RunIn(wt, "add", "pkg/a/x.go")
		} else {
			require.NoError(t, err)
		}
		return e, wt
	}
	t.Run("good resolved merge of the base", func(t *testing.T) {
		t.Parallel()
		e, wt := setup(t, "main")
		d := checkCommit(t, e, wt)
		assert.True(t, d.Allow, d.Reason)
	})
	t.Run("bad own change slipped into the merge", func(t *testing.T) {
		t.Parallel()
		e, wt := setup(t, "main")
		e.stage(t, wt, "cmd/new.go")
		d := checkCommit(t, e, wt)
		assert.False(t, d.Allow)
		assert.Contains(t, d.Reason, "cmd/new.go")
	})
	t.Run("bad merge of a branch that is not on the base", func(t *testing.T) {
		t.Parallel()
		e, wt := setup(t, "side")
		d := checkCommit(t, e, wt)
		assert.False(t, d.Allow)
		assert.Contains(t, d.Reason, "cmd/side.go")
	})
}
