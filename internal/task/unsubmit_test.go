package task_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

const deadPID = 999999999

// markLanding writes the marker of a landing in progress, as a land run does.
func (f *fixture) markLanding(t *testing.T, id string, pid int) {
	t.Helper()
	data, err := json.Marshal(queue.Current{Task: id, Phase: queue.PhaseGates, PID: pid, Started: time.Now()})
	require.NoError(t, err)
	path := queue.CurrentPath(f.Common)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), dirMode))
	require.NoError(t, os.WriteFile(path, data, fileMode))
}

func TestUnsubmit(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	unsubmit := func(id string) (registry.Task, error) {
		return task.Unsubmit(context.Background(), f.Deps, f.Dir, id)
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
	t.Run("bad: the task that is landing right now is refused", func(t *testing.T) {
		queue("busy")
		f.markLanding(t, "busy", os.Getpid())
		unlock, err := testrepo.Patient{FS: registry.NewFS(f.Common)}.LandLock(context.Background(), false)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, unlock()) })

		_, err = unsubmit("busy")

		require.ErrorIs(t, err, task.ErrLandRunning)
		assert.Equal(t, registry.StateQueued, f.get(t, "busy").State)
	})
	t.Run("good: another queued task goes while a land run works", func(t *testing.T) {
		queue("next")
		f.markLanding(t, "busy", os.Getpid())
		unlock, err := testrepo.Patient{FS: registry.NewFS(f.Common)}.LandLock(context.Background(), false)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, unlock()) })

		got, err := unsubmit("next")

		require.NoError(t, err)
		assert.Equal(t, registry.StateActive, got.State)
		assert.Equal(t, registry.StateQueued, f.get(t, "busy").State)
	})
	t.Run("good: a marker whose process is gone does not protect its task", func(t *testing.T) {
		queue("stale")
		f.markLanding(t, "stale", deadPID)

		got, err := unsubmit("stale")

		require.NoError(t, err)
		assert.Equal(t, registry.StateActive, got.State)
	})
}
