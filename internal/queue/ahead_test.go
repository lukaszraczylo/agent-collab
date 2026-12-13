package queue_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/green"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

var errNoLoad = errors.New("no load average")

// aheadEnv is an env with verify_ahead on and a recorder for the ahead events.
type aheadEnv struct {
	*env
	got []queue.AheadEvent
	mu  sync.Mutex
}

func newAheadEnv(t *testing.T, extraCfg string, load func() (float64, error)) *aheadEnv {
	t.Helper()
	cfg := "base: main\nreuse_green: on\nverify_ahead: auto\nverify_ahead_max_load: 4\n" + extraCfg + "gates:\n  - 'true'\n"
	a := &aheadEnv{env: newEnv(t, cfg, nil)}
	a.opts.Load = load
	a.opts.OnAhead = func(e queue.AheadEvent) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.got = append(a.got, e)
	}
	return a
}

func (a *aheadEnv) seen(name string) []queue.AheadEvent {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []queue.AheadEvent
	for _, e := range a.got {
		if e.Event == name {
			out = append(out, e)
		}
	}
	return out
}

func load(v float64) func() (float64, error) { return func() (float64, error) { return v, nil } }

func TestAheadLoadLimit(t *testing.T) {
	t.Parallel()
	tests := []struct {
		load       func() (float64, error)
		name       string
		wantReason string
		wantRun    bool
	}{
		{name: "below the limit", load: load(3.99), wantRun: true},
		{name: "at the limit", load: load(4), wantReason: queue.SkipLoad},
		{name: "above the limit", load: load(12.5), wantReason: queue.SkipLoad},
		{name: "unknown load fails safe", load: func() (float64, error) { return 0, errNoLoad }, wantReason: queue.SkipLoad},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := newAheadEnv(t, "", tc.load)
			a.addTask("a", map[string]string{"a.txt": "a\n"})
			a.addTask("b", map[string]string{"b.txt": "b\n"})

			out := a.mustLand()

			require.Len(t, out, 2)
			assert.Equal(t, registry.StateLanded, out[1].State)
			started, skipped := a.seen(queue.EventAheadStarted), a.seen(queue.EventAheadSkipped)
			if tc.wantRun {
				require.Len(t, started, 1)
				assert.Equal(t, "b", started[0].Task)
				assert.Equal(t, "a", started[0].Behind)
				assert.Len(t, a.events(queue.EventAheadStarted), 1, "journalled")
				return
			}
			assert.Empty(t, started)
			require.NotEmpty(t, skipped)
			assert.Contains(t, skipped[0].Reason, tc.wantReason)
			assert.Empty(t, a.events(queue.EventAheadStarted))
			assert.NotEmpty(t, a.events(queue.EventAheadSkipped))
		})
	}
}

func TestAheadSkipReasons(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		cfg    string
		reason string
		tasks  []string
	}{
		{name: "no next task", cfg: "", tasks: []string{"a"}, reason: queue.SkipNoNext},
		{name: "reuse off", cfg: "reuse_green: off\n", tasks: []string{"a", "b"}, reason: queue.SkipReuseOff},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := newAheadEnv(t, "", load(0))
			if tc.cfg != "" {
				a.repo.Write(".collab.yaml", "base: main\n"+tc.cfg+"verify_ahead: auto\ngates:\n  - 'true'\n")
				a.repo.Commit("reuse off", ".collab.yaml")
			}
			for _, id := range tc.tasks {
				a.addTask(id, map[string]string{id + ".txt": id + "\n"})
			}

			a.mustLand()

			assert.Empty(t, a.seen(queue.EventAheadStarted))
			skipped := a.seen(queue.EventAheadSkipped)
			require.NotEmpty(t, skipped)
			assert.Equal(t, tc.reason, skipped[0].Reason)
		})
	}
}

func TestAheadOffByDefault(t *testing.T) {
	t.Parallel()
	a := newAheadEnv(t, "", load(0))
	a.repo.Write(".collab.yaml", "base: main\nreuse_green: on\ngates:\n  - 'true'\n")
	a.repo.Commit("ahead off", ".collab.yaml")
	a.addTask("a", map[string]string{"a.txt": "a\n"})
	a.addTask("b", map[string]string{"b.txt": "b\n"})

	a.mustLand()

	assert.Empty(t, a.seen(queue.EventAheadStarted))
	assert.Empty(t, a.seen(queue.EventAheadSkipped))
	assert.Empty(t, a.events(queue.EventAheadStarted))
}

func TestAheadCancelledWhenLandingFails(t *testing.T) {
	t.Parallel()
	a := newAheadEnv(t, "", load(0))
	a.repo.Write(".collab.yaml", "base: main\nreuse_green: on\nverify_ahead: auto\nverify_ahead_max_load: 4\ngates:\n  - 'if [ \"$COLLAB_PHASE\" = verify ]; then sleep 60; else exit 1; fi'\n")
	a.repo.Commit("gate", ".collab.yaml")
	a.addTask("a", map[string]string{"a.txt": "a\n"})
	a.addTask("b", map[string]string{"b.txt": "b\n"})

	out, err := a.land(context.Background())

	require.NoError(t, err)
	require.Len(t, out, 2)
	assert.Equal(t, registry.StateRejected, out[0].State)
	finished := a.seen(queue.EventAheadFinished)
	require.Len(t, finished, 1)
	assert.Equal(t, queue.AheadCancelled, finished[0].Result)
	a.requireNoLandDirs()
}

func TestVerifyAheadSkipRecordedRunsNoGate(t *testing.T) {
	t.Parallel()
	g := newGreenEnv(t, "on", "")
	a := g.addTask("a", map[string]string{"a.txt": "a\n"})
	g.addTask("b", map[string]string{"b.txt": "b\n"})
	g.setTask("b", func(t *registry.Task) { t.State = registry.StateActive })
	g.markLanding("a", a.SubmittedSHA)
	first, err := g.ahead("b")
	require.NoError(t, err)
	require.True(t, first.Green, first.Detail)
	require.Equal(t, 1, g.runs())

	o := g.verifyOpts("b", green.PhaseVerify)
	o.SkipRecorded = true
	second, err := queue.VerifyAhead(context.Background(), o)

	require.NoError(t, err)
	assert.True(t, second.Recorded)
	assert.False(t, second.Green)
	assert.Equal(t, first.Key, second.Key)
	assert.Equal(t, 1, g.runs(), "a recorded key needs no gate run")
	g.requireNoLandDirs()
}
