package task_test

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

// queueOrder returns the ids of the queued tasks in landing order.
func (f *fixture) queueOrder(t *testing.T) []string {
	t.Helper()
	tasks, err := f.Reg.List()
	require.NoError(t, err)
	var ids []string
	for _, q := range registry.Queued(tasks) {
		ids = append(ids, q.ID)
	}
	return ids
}

func TestQueueMove(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		id    string
		where string
		other string
		want  []string
	}{
		{"last to first", "d", task.MoveFirst, "", []string{"d", "a", "b", "c"}},
		{"first to last", "a", task.MoveLast, "", []string{"b", "c", "d", "a"}},
		{"after a later task", "a", task.MoveAfter, "c", []string{"b", "c", "a", "d"}},
		{"after an earlier task", "d", task.MoveAfter, "a", []string{"a", "d", "b", "c"}},
		{"first stays first", "a", task.MoveFirst, "", []string{"a", "b", "c", "d"}},
		{"after the task before it changes nothing", "c", task.MoveAfter, "b", []string{"a", "b", "c", "d"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, baseConfig)
			for _, id := range []string{"a", "b", "c", "d"} {
				readyTask(t, f, id)
				_, err := task.Submit(context.Background(), f.Deps, f.Dir, task.SubmitInput{ID: id})
				require.NoError(t, err)
			}
			require.Equal(t, []string{"a", "b", "c", "d"}, f.queueOrder(t), "submit order")

			got, err := task.QueueMove(context.Background(), f.Deps, f.Dir, tc.id, tc.where, tc.other)

			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.want, f.queueOrder(t))
			for _, id := range tc.want {
				assert.Equal(t, registry.StateQueued, f.get(t, id).State)
			}
		})
	}
}

func TestQueueMoveWithEqualQueuedAt(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	for _, id := range []string{"a", "b", "c"} {
		readyTask(t, f, id)
		// Deps.Now is fixed, so every task queues at the same instant and the id breaks the tie.
		_, err := task.Submit(context.Background(), f.Deps, f.Dir, task.SubmitInput{ID: id})
		require.NoError(t, err)
	}

	_, err := task.QueueMove(context.Background(), f.Deps, f.Dir, "c", task.MoveFirst, "")

	require.NoError(t, err)
	assert.Equal(t, []string{"c", "a", "b"}, f.queueOrder(t))
}

func TestQueueMoveRefusals(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	for _, id := range []string{"a", "b"} {
		readyTask(t, f, id)
		_, err := task.Submit(context.Background(), f.Deps, f.Dir, task.SubmitInput{ID: id})
		require.NoError(t, err)
	}
	f.start(t, "act", "pkg/act")
	move := func(id, where, other string) error {
		_, err := task.QueueMove(context.Background(), f.Deps, f.Dir, id, where, other)
		return err
	}

	t.Run("the landing task", func(t *testing.T) {
		f.markLanding(t, "a", os.Getpid())
		require.ErrorIs(t, move("a", task.MoveLast, ""), task.ErrLandRunning)
		assert.Equal(t, []string{"a", "b"}, f.queueOrder(t))
	})
	t.Run("a task that moves after the landing task is allowed", func(t *testing.T) {
		f.markLanding(t, "a", os.Getpid())
		require.NoError(t, move("b", task.MoveAfter, "a"))
	})
	t.Run("a stale marker does not protect", func(t *testing.T) {
		f.markLanding(t, "a", deadPID)
		require.NoError(t, move("a", task.MoveLast, ""))
		assert.Equal(t, []string{"b", "a"}, f.queueOrder(t))
	})
	t.Run("a task that is not queued", func(t *testing.T) {
		require.ErrorIs(t, move("act", task.MoveFirst, ""), task.ErrState)
	})
	t.Run("an unknown task", func(t *testing.T) {
		require.ErrorIs(t, move("nope", task.MoveFirst, ""), registry.ErrNotFound)
	})
	t.Run("after a task that is not queued", func(t *testing.T) {
		require.ErrorIs(t, move("a", task.MoveAfter, "act"), task.ErrState)
	})
	t.Run("after itself", func(t *testing.T) {
		require.Error(t, move("a", task.MoveAfter, "a"))
	})
	t.Run("after without a task", func(t *testing.T) {
		require.Error(t, move("a", task.MoveAfter, ""))
	})
	t.Run("unknown position", func(t *testing.T) {
		require.ErrorIs(t, move("a", "middle", ""), task.ErrMovePosition)
	})
	t.Run("invalid id", func(t *testing.T) {
		require.Error(t, move("../x", task.MoveFirst, ""))
	})
}

func TestQueueMoveJournals(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	for _, id := range []string{"a", "b", "c"} {
		readyTask(t, f, id)
		_, err := task.Submit(context.Background(), f.Deps, f.Dir, task.SubmitInput{ID: id})
		require.NoError(t, err)
	}
	_, err := task.QueueMove(context.Background(), f.Deps, f.Dir, "c", task.MoveAfter, "a")
	require.NoError(t, err)

	entries, err := f.Reg.Entries()
	require.NoError(t, err)
	var found []registry.Entry
	for _, e := range entries {
		if e.Event == task.EventQueueMoved {
			found = append(found, e)
		}
	}
	require.Len(t, found, 1)
	assert.Equal(t, "c", found[0].Task)
	assert.Equal(t, "after a", found[0].Fields["position"])
	assert.Equal(t, "3", found[0].Fields["from"])
	assert.Equal(t, "2", found[0].Fields["to"])
}
