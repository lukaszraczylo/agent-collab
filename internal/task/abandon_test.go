package task_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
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

// beforeRemove runs run just before git removes a worktree.
type beforeRemove struct {
	gitx.Runner
	run func()
}

func (b beforeRemove) Run(ctx context.Context, dir string, args ...string) (string, error) {
	if len(args) > 1 && args[0] == "worktree" && args[1] == "remove" {
		b.run()
	}
	return b.Runner.Run(ctx, dir, args...)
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

	t.Run("good keep of a reused id keeps both contents", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, keepConfig)
		for _, round := range []string{"first", "second"} {
			tk := f.start(t, "a", "pkg/a")
			require.NoError(t, os.MkdirAll(filepath.Join(tk.Worktree, "bin"), dirMode))
			require.NoError(t, os.WriteFile(filepath.Join(tk.Worktree, "bin", "tool"), []byte(round), fileMode))
			_, _, err := remove(f, "a", false)
			require.NoError(t, err)
		}
		for dir, want := range map[string]string{"a": "first", "a.2": "second"} {
			got, err := os.ReadFile(filepath.Join(f.Common, "collab", "kept", dir, "bin", "tool")) // #nosec G304 -- path under the test repo
			require.NoError(t, err)
			assert.Equal(t, want, string(got))
		}
	})

	t.Run("bad commit made after the safety check keeps the branch", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		tk := f.start(t, "a", "pkg/a")
		var late string
		f.Deps.Git = beforeRemove{Runner: f.Git, run: func() {
			late = f.commitIn(t, tk.Worktree, "late", map[string]string{"pkg/a/late.go": "package a\n"})
		}}
		_, rm, err := remove(f, "a", false)
		require.ErrorContains(t, err, "delete branch")
		assert.Empty(t, rm.Branch)
		assert.Equal(t, late, f.Run("rev-parse", "refs/heads/"+tk.Branch))
	})

	t.Run("bad branch checked out elsewhere is kept", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		tk := f.start(t, "a", "pkg/a")
		f.RunIn(tk.Worktree, "switch", "--detach")
		f.Run("switch", tk.Branch)
		_, _, err := remove(f, "a", false)
		require.ErrorContains(t, err, "checked out")
		_, _, err = remove(f, "a", true)
		require.ErrorContains(t, err, "checked out")
		assert.True(t, f.branchExists(tk.Branch))
		assert.DirExists(t, tk.Worktree)
		assert.Equal(t, registry.StateActive, f.get(t, "a").State)
	})

	t.Run("bad deleted worktree names the command that frees the branch", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		tk := f.start(t, "a", "pkg/a")
		require.NoError(t, os.RemoveAll(tk.Worktree))
		_, _, err := remove(f, "a", true)
		require.ErrorContains(t, err, "git worktree remove")
		assert.Equal(t, registry.StateActive, f.get(t, "a").State)
		f.Run("worktree", "remove", tk.Worktree)
		_, rm, err := remove(f, "a", true)
		require.NoError(t, err)
		assert.Equal(t, tk.Branch, rm.Branch)
	})

	t.Run("bad commit on a detached HEAD is refused, discard drops it", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		tk := f.start(t, "a", "pkg/a")
		f.RunIn(tk.Worktree, "switch", "--detach")
		head := f.commitIn(t, tk.Worktree, "loose", map[string]string{"pkg/a/x.go": "package a\n"})
		_, _, err := remove(f, "a", false)
		require.ErrorIs(t, err, task.ErrStranded)
		assert.Equal(t, registry.StateActive, f.get(t, "a").State)
		assert.Equal(t, head, f.RunIn(tk.Worktree, "rev-parse", "HEAD"))
		_, _, err = remove(f, "a", true)
		require.NoError(t, err)
		assert.NoDirExists(t, tk.Worktree)
	})

	t.Run("good detached HEAD on a commit of another branch is removed", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		tk := f.start(t, "a", "pkg/a")
		f.outsideBranch(t, "other", "main", map[string]string{"other/x.txt": "x\n"})
		f.RunIn(tk.Worktree, "switch", "--detach", "other")
		_, _, err := remove(f, "a", false)
		require.NoError(t, err)
		assert.NoDirExists(t, tk.Worktree)
	})

	t.Run("good landed branch is removed while the main checkout is on another branch", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		tk := readyTask(t, f, "a")
		f.Run("switch", "-c", "other")
		f.Run("branch", "-f", tk.Base, tk.Branch)
		_, rm, err := remove(f, "a", false)
		require.NoError(t, err)
		assert.Equal(t, task.Removal{Worktree: tk.Worktree, Branch: tk.Branch}, rm)
		assert.NoDirExists(t, tk.Worktree)
		assert.False(t, f.branchExists(tk.Branch))
	})

	t.Run("bad ignored files outside keep are refused before any change", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, keepConfig)
		tk := f.start(t, "a", "pkg/a")
		require.NoError(t, os.WriteFile(filepath.Join(f.Common, "info", "exclude"), []byte("tmp/\n"), fileMode))
		for _, rel := range []string{"bin/tool", "tmp/cache.txt"} {
			require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(tk.Worktree, rel)), dirMode))
			require.NoError(t, os.WriteFile(filepath.Join(tk.Worktree, rel), []byte("x\n"), fileMode))
		}
		_, _, err := remove(f, "a", false)
		require.ErrorIs(t, err, task.ErrIgnored)
		assert.Contains(t, err.Error(), "tmp/")
		assert.NotContains(t, err.Error(), "bin/tool")
		assert.Equal(t, registry.StateActive, f.get(t, "a").State)
		assert.FileExists(t, filepath.Join(tk.Worktree, "bin", "tool"))
		assert.NoDirExists(t, filepath.Join(f.Common, "collab", "kept"))

		_, rm, err := remove(f, "a", true)
		require.NoError(t, err)
		assert.Equal(t, tk.Worktree, rm.Worktree)
		assert.NoDirExists(t, tk.Worktree)
	})

	t.Run("bad the list of ignored files is capped", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		tk := f.start(t, "a", "pkg/a")
		require.NoError(t, os.WriteFile(filepath.Join(f.Common, "info", "exclude"), []byte("*.log\n"), fileMode))
		const total = 25
		for i := range total {
			name := filepath.Join(tk.Worktree, "f"+strconv.Itoa(i)+".log")
			require.NoError(t, os.WriteFile(name, []byte("x\n"), fileMode))
		}
		_, _, err := remove(f, "a", false)
		require.ErrorIs(t, err, task.ErrIgnored)
		assert.Contains(t, err.Error(), "and 5 more")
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
