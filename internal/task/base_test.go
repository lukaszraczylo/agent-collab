package task_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

const (
	devConfig   = "base: dev\nshared:\n  - go.mod\n"
	wideConfig  = "base: agent/b\nshared:\n  - other\n"
	startNoBase = "start the task again"
	lockWait    = 10 * time.Second
)

// branchWithConfig creates branch name with cfg committed as .collab.yaml and returns to main.
func branchWithConfig(f *fixture, name, cfg string) {
	f.Run("checkout", "-b", name)
	f.Write(config.FileName, cfg)
	f.Commit("config of "+name, config.FileName)
	f.Run("checkout", "main")
}

func startErr(f *fixture, id string) error {
	_, err := task.Start(context.Background(), f.Deps, f.Dir, task.StartInput{ID: id, Owner: "t", Scope: []string{"pkg/" + id}})
	return err
}

func TestStartRecordsBase(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	got := f.start(t, "a", "pkg/a")
	assert.Equal(t, "main", got.Base)
	assert.Equal(t, "main", f.get(t, "a").Base)
}

func TestStartBaseFromCheckoutFile(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	branchWithConfig(f, "dev", devConfig)
	f.Write(config.FileName, devConfig)
	got := f.start(t, "a", "pkg/a")
	assert.Equal(t, "dev", got.Base)
	assert.Equal(t, f.Run("rev-parse", "dev"), got.BaseSHA)
}

func TestStartBaseValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		local   string
		wantErr string
	}{
		{"agent branch", "base: agent/b\n", "agent"},
		{"leading dash", "base: -x\n", "-x"},
		{"missing branch", "base: nope\n", "nope"},
		{"config names another base", "base: dev\n", "dev"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, baseConfig)
			f.Run("branch", "dev", "main")
			f.Write(config.FileName, tc.local)
			err := startErr(f, "a")
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
			assert.False(t, exists(f.Dir+"/.worktrees/a"), "no worktree after a refused start")
			tasks, lerr := f.Reg.List()
			require.NoError(t, lerr)
			assert.Empty(t, tasks)
		})
	}
}

func TestStartLiveTaskPinsBase(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	branchWithConfig(f, "dev", devConfig)
	f.start(t, "a", "pkg/a")
	f.Write(config.FileName, devConfig)
	got := f.start(t, "b", "pkg/b")
	assert.Equal(t, "main", got.Base, "a live task fixes the base for every later task")
}

func TestSubmitSyncIgnoreEditedConfigInWorktree(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	tk := f.start(t, "a", "pkg/a")
	f.commitIn(t, tk.Worktree, "widen", map[string]string{
		config.FileName: wideConfig, "other/y.go": "package other\n", "pkg/a/x.go": "package x\n",
	})

	_, err := task.Submit(context.Background(), f.Deps, tk.Worktree, task.SubmitInput{ID: "a"})
	require.ErrorIs(t, err, task.ErrOutOfScope, "the edited shared list does not widen the scope")
	assert.Contains(t, err.Error(), "other/y.go")

	res, err := task.Sync(context.Background(), f.Deps, tk.Worktree, "a")
	require.NoError(t, err, "sync rebases onto the recorded base, not the edited one")
	assert.True(t, res.Rebased)
}

func TestSubmitSyncNeedBaseOnRecord(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	tk := f.start(t, "a", "pkg/a")
	f.commitIn(t, tk.Worktree, "work", map[string]string{"pkg/a/x.go": "package x\n"})
	tk.Base = ""
	f.put(t, tk)

	_, err := task.Submit(context.Background(), f.Deps, tk.Worktree, task.SubmitInput{ID: "a"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), startNoBase)

	_, err = task.Sync(context.Background(), f.Deps, tk.Worktree, "a")
	require.Error(t, err)
	assert.Contains(t, err.Error(), startNoBase)
}

func TestAbandonDuringLanding(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	hold := func(t *testing.T) {
		t.Helper()
		unlock, err := testrepo.Patient{FS: registry.NewFS(f.Common)}.LandLock(context.Background(), false)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, unlock()) })
	}
	abandon := func(id string) (registry.Task, error) {
		return task.Abandon(context.Background(), f.Deps, f.Dir, id)
	}

	t.Run("queued task is refused while a landing runs", func(t *testing.T) {
		readyTask(t, f, "q")
		_, err := task.Submit(context.Background(), f.Deps, f.Dir, task.SubmitInput{ID: "q"})
		require.NoError(t, err)
		hold(t)
		_, err = abandon("q")
		require.Error(t, err)
		assert.True(t, errors.Is(err, task.ErrLanding), "got %v", err)
		assert.Equal(t, registry.StateQueued, f.get(t, "q").State)
	})
	t.Run("active task can be abandoned while a landing runs", func(t *testing.T) {
		f.start(t, "act", "pkg/act")
		hold(t)
		got, err := abandon("act")
		require.NoError(t, err)
		assert.Equal(t, registry.StateAbandoned, got.State)
	})
}

func TestAbandonQueuedWhenIdle(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	readyTask(t, f, "q")
	_, err := task.Submit(context.Background(), f.Deps, f.Dir, task.SubmitInput{ID: "q"})
	require.NoError(t, err)
	got, err := task.Abandon(context.Background(), f.Deps, f.Dir, "q")
	require.NoError(t, err)
	assert.Equal(t, registry.StateAbandoned, got.State)
	// A concurrent fork can hold the descriptor for a moment, so wait instead of failing on ErrBusy.
	ctx, cancel := context.WithTimeout(context.Background(), lockWait)
	defer cancel()
	unlock, err := f.Reg.LandLock(ctx, true)
	require.NoError(t, err, "abandon releases the land lock")
	require.NoError(t, unlock())
}
