package hook_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func TestCheckCommitRemovedMarker(t *testing.T) {
	t.Parallel()
	t.Run("bad git rm of the config in a task worktree", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		wt := e.task(t, "a", registry.StateActive, "pkg/a")
		e.RunIn(wt, "rm", "-q", ".collab.yaml")
		assert.False(t, checkCommit(t, e, wt).Allow)
	})
	t.Run("bad unstaged removal does not open other paths", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		wt := e.task(t, "a", registry.StateActive, "pkg/a")
		require.NoError(t, os.Remove(filepath.Join(wt, ".collab.yaml")))
		e.stage(t, wt, "cmd/x.go")
		assert.False(t, checkCommit(t, e, wt).Allow)
	})
	t.Run("bad git rm on the base while a task is live", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.task(t, "a", registry.StateActive, "pkg/a")
		e.RunIn(e.Dir, "rm", "-q", ".collab.yaml")
		assert.False(t, checkCommit(t, e, e.Dir).Allow)
	})
	t.Run("bad merge on the base after removing the config", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.task(t, "a", registry.StateActive, "pkg/a")
		require.NoError(t, os.Remove(filepath.Join(e.Dir, ".collab.yaml")))
		assert.False(t, checkMerge(t, e, e.Dir).Allow)
	})
	t.Run("good branch that never had the config", func(t *testing.T) {
		t.Parallel()
		e := newPlain(t)
		e.Run("branch", "old")
		e.Write(".collab.yaml", cfgYAML)
		e.Commit("collab config", ".collab.yaml")
		e.task(t, "a", registry.StateActive, "pkg/a")
		wt := filepath.Join(e.Dir, ".worktrees", "old")
		e.Run("worktree", "add", "-q", wt, "old")
		e.stage(t, wt, "pkg/a/x.go")
		assert.True(t, checkCommit(t, e, wt).Allow)
	})
}
