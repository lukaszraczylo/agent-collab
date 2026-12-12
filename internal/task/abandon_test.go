package task_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

const keepConfig = baseConfig + "keep:\n  - bin/\n"

func remove(f *fixture, id string, discard bool) (registry.Task, task.Removal, error) {
	return task.Remove(context.Background(), f.Deps, f.Dir, id, discard)
}

func (f *fixture) branchExists(branch string) bool {
	_, err := f.Git.Run(context.Background(), f.Dir, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	return err == nil
}

func TestRemove(t *testing.T) {
	t.Parallel()

	t.Run("good clean task leaves no worktree and no branch", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		tk := f.start(t, "a", "pkg/a")
		got, rm, err := remove(f, "a", false)
		require.NoError(t, err)
		assert.Equal(t, registry.StateAbandoned, got.State)
		assert.Equal(t, registry.StateAbandoned, f.get(t, "a").State)
		assert.Equal(t, task.Removal{Worktree: tk.Worktree, Branch: tk.Branch}, rm)
		assert.NoDirExists(t, tk.Worktree)
		assert.False(t, f.branchExists(tk.Branch))
		assert.NotContains(t, f.Run("worktree", "list", "--porcelain"), tk.Worktree)
	})

	t.Run("good abandoned task is removed", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		tk := f.start(t, "a", "pkg/a")
		_, err := task.Abandon(context.Background(), f.Deps, f.Dir, "a")
		require.NoError(t, err)
		_, rm, err := remove(f, "a", false)
		require.NoError(t, err)
		assert.Equal(t, tk.Worktree, rm.Worktree)
		assert.NoDirExists(t, tk.Worktree)
		assert.False(t, f.branchExists(tk.Branch))
	})

	t.Run("bad unlanded commits are refused and the task stays live", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		tk := readyTask(t, f, "a")
		_, _, err := remove(f, "a", false)
		require.ErrorIs(t, err, task.ErrUnlanded)
		assert.Equal(t, registry.StateActive, f.get(t, "a").State)
		assert.DirExists(t, tk.Worktree)
		assert.True(t, f.branchExists(tk.Branch))
	})

	t.Run("good discard drops unlanded commits", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		tk := readyTask(t, f, "a")
		_, rm, err := remove(f, "a", true)
		require.NoError(t, err)
		assert.Equal(t, task.Removal{Worktree: tk.Worktree, Branch: tk.Branch}, rm)
		assert.NoDirExists(t, tk.Worktree)
		assert.False(t, f.branchExists(tk.Branch))
	})

	t.Run("bad uncommitted changes are refused, discard drops them", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		tk := f.start(t, "a", "pkg/a")
		require.NoError(t, os.WriteFile(filepath.Join(tk.Worktree, "f.txt"), []byte("changed\n"), fileMode))
		_, _, err := remove(f, "a", false)
		require.ErrorIs(t, err, task.ErrDirty)
		assert.DirExists(t, tk.Worktree)
		_, _, err = remove(f, "a", true)
		require.NoError(t, err)
		assert.NoDirExists(t, tk.Worktree)
	})

	t.Run("good keep moves covered ignored files aside", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, keepConfig)
		tk := f.start(t, "a", "pkg/a")
		require.NoError(t, os.MkdirAll(filepath.Join(tk.Worktree, "bin"), dirMode))
		require.NoError(t, os.WriteFile(filepath.Join(tk.Worktree, "bin", "tool"), []byte("built\n"), fileMode))
		_, rm, err := remove(f, "a", false)
		require.NoError(t, err)
		want := filepath.Join(f.Common, "collab", "kept", "a")
		assert.Equal(t, want, rm.Kept)
		got, err := os.ReadFile(filepath.Join(want, "bin", "tool")) // #nosec G304 -- path under the test repo
		require.NoError(t, err)
		assert.Equal(t, "built\n", string(got))
		assert.NoDirExists(t, tk.Worktree)
	})

	t.Run("bad landed task cannot be removed", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		tk := f.start(t, "a", "pkg/a")
		tk.State = registry.StateLanded
		f.put(t, tk)
		_, _, err := remove(f, "a", false)
		require.ErrorIs(t, err, task.ErrState)
		assert.DirExists(t, tk.Worktree)
	})
}
