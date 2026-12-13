package queue

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

var errBoom = errors.New("boom")

func newState(t *testing.T) (*aheadState, *[]AheadEvent, *registry.FS) {
	t.Helper()
	reg := registry.NewFS(t.TempDir())
	var got []AheadEvent
	return &aheadState{reg: reg, on: func(e AheadEvent) { got = append(got, e) }}, &got, reg
}

func TestAheadFinishClassifiesTheRun(t *testing.T) {
	t.Parallel()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		ctx        context.Context
		err        error
		name       string
		wantEvent  string
		wantResult string
		wantReason string
		res        AheadResult
		wantErr    bool
	}{
		{name: "green", ctx: context.Background(), res: AheadResult{VerifyResult: VerifyResult{Green: true}}, wantEvent: EventAheadFinished, wantResult: AheadGreen},
		{name: "recorded", ctx: context.Background(), res: AheadResult{VerifyResult: VerifyResult{Recorded: true}}, wantEvent: EventAheadSkipped, wantReason: SkipHasRecord},
		{name: "conflict", ctx: context.Background(), res: AheadResult{Conflict: true}, wantEvent: EventAheadFinished, wantResult: AheadRed, wantReason: reasonConflict},
		{name: "gate failed", ctx: context.Background(), res: AheadResult{VerifyResult: VerifyResult{Detail: "gate failed: make\nlog"}}, wantEvent: EventAheadFinished, wantResult: AheadRed, wantReason: "gate failed: make"},
		{name: "cancelled", ctx: cancelled, err: context.Canceled, wantEvent: EventAheadFinished, wantResult: AheadCancelled},
		{name: "infra error", ctx: context.Background(), err: errBoom, wantEvent: EventAheadFinished, wantResult: AheadRed, wantReason: reasonInfra + "boom", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, got, reg := newState(t)
			run := &aheadRun{task: "b", behind: "a", head: "abc"}

			err := s.finish(tc.ctx, run, tc.res, tc.err, 1500*time.Millisecond)

			assert.Equal(t, tc.wantErr, err != nil && errors.Is(err, errBoom))
			require.Len(t, *got, 1)
			e := (*got)[0]
			assert.Equal(t, tc.wantEvent, e.Event)
			assert.Equal(t, tc.wantResult, e.Result)
			assert.Equal(t, tc.wantReason, e.Reason)
			entries, jerr := reg.Entries()
			require.NoError(t, jerr)
			require.Len(t, entries, 1)
			assert.Equal(t, "b", entries[0].Task)
			assert.Equal(t, "a", entries[0].Fields[FieldBehind])
			assert.Equal(t, "abc", entries[0].Fields[FieldBaseTip])
		})
	}
}

func TestAheadCancelAndAwait(t *testing.T) {
	t.Parallel()
	// live is a run whose goroutine ends when its context does, as the real one does.
	live := func() (*aheadRun, context.Context) {
		ctx, cancel := context.WithCancel(context.Background())
		run := &aheadRun{cancel: cancel, done: make(chan struct{}), task: "b", head: "h"}
		go func() {
			<-ctx.Done()
			close(run.done)
		}()
		return run, ctx
	}
	t.Run("cancel stops the run and waits", func(t *testing.T) {
		t.Parallel()
		s, _, _ := newState(t)
		run, ctx := live()
		s.run = run

		require.NoError(t, s.cancel())

		assert.Nil(t, s.run)
		assert.Error(t, ctx.Err())
		<-run.done
	})
	t.Run("cancel without a run", func(t *testing.T) {
		t.Parallel()
		s, _, _ := newState(t)
		require.NoError(t, s.cancel())
	})
	t.Run("await returns the error of a finished run", func(t *testing.T) {
		t.Parallel()
		s, _, _ := newState(t)
		run := &aheadRun{cancel: func() {}, done: make(chan struct{}), err: errBoom}
		close(run.done)
		s.run = run

		require.ErrorIs(t, s.await(context.Background(), time.Minute), errBoom)
		assert.Nil(t, s.run)
	})
	t.Run("await cancels a run that outlasts the limit", func(t *testing.T) {
		t.Parallel()
		s, _, _ := newState(t)
		run, ctx := live()
		s.run = run

		require.NoError(t, s.await(context.Background(), 20*time.Millisecond))

		assert.Error(t, ctx.Err(), "the run must be cancelled")
		assert.Nil(t, s.run)
	})
	t.Run("await cancels the run when the caller stops", func(t *testing.T) {
		t.Parallel()
		s, _, _ := newState(t)
		run, ctx := live()
		s.run = run
		stop, halt := context.WithCancel(context.Background())
		halt()

		require.NoError(t, s.await(stop, 0))

		assert.Error(t, ctx.Err())
	})
}

func TestAheadStartSkipsWhenBusy(t *testing.T) {
	t.Parallel()
	s, got, reg := newState(t)
	s.run = &aheadRun{task: "b"}
	l := &lander{ahead: s, o: Options{Reg: reg}, seen: map[string]bool{}}
	cfg := &config.Config{VerifyAhead: config.AheadAuto, ReuseGreen: config.ReuseOn, Gates: []string{"true"}}

	l.startAhead(context.Background(), registry.Task{ID: "a"}, cfg, "head")

	require.Len(t, *got, 1)
	assert.Equal(t, EventAheadSkipped, (*got)[0].Event)
	assert.Equal(t, SkipBusy, (*got)[0].Reason)
	assert.NotNil(t, s.run, "the live run stays")
}

func TestAheadNextAfter(t *testing.T) {
	t.Parallel()
	queued := func(id string, at int) registry.Task {
		return registry.Task{ID: id, State: registry.StateQueued, SubmittedSHA: id, QueuedAt: time.Unix(int64(at), 0)}
	}
	tests := []struct {
		seen   map[string]bool
		name   string
		want   string
		ids    []string
		tasks  []registry.Task
		wantOK bool
	}{
		{name: "queue order", tasks: []registry.Task{queued("a", 1), queued("b", 2), queued("c", 3)}, seen: map[string]bool{"a@a": true}, want: "b", wantOK: true},
		{name: "skips tasks already tried", tasks: []registry.Task{queued("a", 1), queued("b", 2), queued("c", 3)}, seen: map[string]bool{"a@a": true, "b@b": true}, want: "c", wantOK: true},
		{name: "last task", tasks: []registry.Task{queued("a", 1)}, seen: map[string]bool{"a@a": true}},
		{name: "named order wins", ids: []string{"c", "a", "b"}, tasks: []registry.Task{queued("a", 1), queued("b", 2), queued("c", 3)}, want: "b", wantOK: true},
		{name: "named last", ids: []string{"b", "a"}, tasks: []registry.Task{queued("a", 1), queued("b", 2)}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := registry.NewFS(t.TempDir())
			for _, tk := range tc.tasks {
				require.NoError(t, reg.Put(tk))
			}
			l := &lander{o: Options{Reg: reg, IDs: tc.ids}, seen: tc.seen}

			got, ok := l.nextAfter(registry.Task{ID: "a"})

			assert.Equal(t, tc.wantOK, ok)
			assert.Equal(t, tc.want, got.ID)
		})
	}
}
