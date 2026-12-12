package task_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

const retryPause = 10 * time.Millisecond

func TestUnsubmit(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	// A forked child can hold the lock descriptor for a moment after an unlock, so an idle
	// repository may report busy briefly; retry until the lock is free.
	unsubmit := func(id string) (registry.Task, error) {
		deadline := time.Now().Add(lockWait)
		for {
			got, err := task.Unsubmit(context.Background(), f.Deps, f.Dir, id)
			if !errors.Is(err, task.ErrLandRunning) || time.Now().After(deadline) {
				return got, err
			}
			time.Sleep(retryPause)
		}
	}
	queue := func(id string) {
		t.Helper()
		readyTask(t, f, id)
		_, err := task.Submit(context.Background(), f.Deps, f.Dir, task.SubmitInput{ID: id})
		require.NoError(t, err)
	}

	t.Run("good: queued task becomes active and is journaled", func(t *testing.T) {
		queue("q")
		got, err := unsubmit("q")
		require.NoError(t, err)
		assert.Equal(t, registry.StateActive, got.State)
		assert.True(t, got.QueuedAt.IsZero())
		assert.Equal(t, registry.StateActive, f.get(t, "q").State)
		var found bool
		entries, err := f.Reg.Entries()
		require.NoError(t, err)
		for _, e := range entries {
			found = found || (e.Event == task.EventUnsubmitted && e.Task == "q")
		}
		assert.True(t, found, "unsubmitted entry missing")
	})
	t.Run("bad: active task is refused", func(t *testing.T) {
		f.start(t, "act", "pkg/act")
		_, err := unsubmit("act")
		require.ErrorIs(t, err, task.ErrState)
	})
	t.Run("bad: unknown task", func(t *testing.T) {
		_, err := unsubmit("nope")
		require.ErrorIs(t, err, registry.ErrNotFound)
	})
	t.Run("bad: invalid id", func(t *testing.T) {
		_, err := unsubmit("../x")
		require.Error(t, err)
	})
	t.Run("bad: refused while a landing runs", func(t *testing.T) {
		queue("busy")
		unlock, err := registry.NewFS(f.Common).LandLock(context.Background(), false)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, unlock()) })
		_, err = task.Unsubmit(context.Background(), f.Deps, f.Dir, "busy")
		require.ErrorIs(t, err, task.ErrLandRunning)
		assert.Equal(t, registry.StateQueued, f.get(t, "busy").State)
	})
}
