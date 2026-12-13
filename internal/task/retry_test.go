package task_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

func TestRetry(t *testing.T) {
	t.Parallel()
	errGate := errors.New("gate runner broke")
	tests := []struct {
		verify     func(context.Context, string) (bool, error)
		setup      func(t *testing.T, f *fixture, tk registry.Task)
		name       string
		wantErr    error
		wantStop   task.RetryStage
		wantState  registry.State
		wantStages []task.RetryStage
	}{
		{
			name:       "good rejected task passes all three steps",
			setup:      rejectTask,
			verify:     func(context.Context, string) (bool, error) { return true, nil },
			wantStages: []task.RetryStage{task.StageSync, task.StageVerify, task.StageSubmit},
			wantState:  registry.StateQueued,
		},
		{
			name:       "bad failed verify never submits",
			setup:      rejectTask,
			verify:     func(context.Context, string) (bool, error) { return false, nil },
			wantStages: []task.RetryStage{task.StageSync, task.StageVerify},
			wantStop:   task.StageVerify, wantState: registry.StateRejected,
		},
		{
			name:       "bad verify error stops before submit",
			setup:      rejectTask,
			verify:     func(context.Context, string) (bool, error) { return false, errGate },
			wantStages: []task.RetryStage{task.StageSync, task.StageVerify},
			wantErr:    errGate, wantState: registry.StateRejected,
		},
		{
			name: "bad sync conflict stops before verify",
			setup: func(t *testing.T, f *fixture, tk registry.Task) {
				f.commitIn(t, tk.Worktree, "mine", map[string]string{"pkg/a/x.go": "package mine\n"})
				f.commitIn(t, f.Dir, "theirs", map[string]string{"pkg/a/x.go": "package theirs\n"})
				rejectTask(t, f, tk)
			},
			verify:     func(context.Context, string) (bool, error) { t.Fatal("verify must not run"); return false, nil },
			wantStages: []task.RetryStage{task.StageSync},
			wantStop:   task.StageSync, wantState: registry.StateRejected,
		},
		{
			name: "bad queued task refuses sync",
			setup: func(t *testing.T, f *fixture, tk registry.Task) {
				_, err := submit(f, f.Dir, task.SubmitInput{ID: tk.ID})
				require.NoError(t, err)
			},
			verify:     func(context.Context, string) (bool, error) { return true, nil },
			wantStages: []task.RetryStage{task.StageSync},
			wantErr:    task.ErrState, wantState: registry.StateQueued,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, baseConfig)
			tk := readyTask(t, f, "a")
			tt.setup(t, f, tk)
			var stages []task.RetryStage

			res, err := task.Retry(context.Background(), f.Deps, tk.Worktree, task.RetryInput{
				Verify: tt.verify, Step: func(s task.RetryStage) { stages = append(stages, s) },
			})

			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.wantStop, res.Stopped)
			}
			assert.Equal(t, tt.wantStages, stages)
			assert.Equal(t, tt.wantState, f.get(t, "a").State)
		})
	}
}

// rejectTask marks the task as the queue would after a failed landing.
func rejectTask(t *testing.T, f *fixture, tk registry.Task) {
	t.Helper()
	cur := f.get(t, tk.ID)
	cur.State, cur.Detail = registry.StateRejected, "gate failed"
	f.put(t, cur)
}

func TestRetryKeepsSupersedes(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	tk := readyTask(t, f, "a")
	cur := f.get(t, tk.ID)
	cur.State = registry.StateRejected
	cur.Supersedes = []registry.Supersede{{Commit: "abcdef0", Path: "pkg/a/x.go", Reason: "moved"}}
	f.put(t, cur)

	res, err := task.Retry(context.Background(), f.Deps, tk.Worktree, task.RetryInput{
		Verify: func(context.Context, string) (bool, error) { return true, nil },
	})

	require.NoError(t, err)
	assert.Equal(t, cur.Supersedes, res.Task.Supersedes)
}

func TestRetryNeedsVerify(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	tk := readyTask(t, f, "a")

	_, err := task.Retry(context.Background(), f.Deps, tk.Worktree, task.RetryInput{})

	require.ErrorIs(t, err, task.ErrNoVerify)
}
