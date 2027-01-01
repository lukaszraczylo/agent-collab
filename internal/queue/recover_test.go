package queue_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

var errCrash = errors.New("injected crash")

// afterGit runs after on every git call once the real runner returned.
type afterGit struct {
	gitx.Runner
	after func(args []string)
}

func (a afterGit) Run(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := a.Runner.Run(ctx, dir, args...)
	if err == nil {
		a.after(args)
	}
	return out, err
}

// crashReg fails the next registry lock after arm is set, as a killed process would stop.
type crashReg struct {
	registry.Registry
	armed atomic.Bool
}

func (c *crashReg) Lock(ctx context.Context) (func() error, error) {
	if c.armed.CompareAndSwap(true, false) {
		return nil, errCrash
	}
	return c.Registry.Lock(ctx)
}

func isFastForward(args []string) bool {
	return len(args) > 1 && args[0] == "merge" && args[1] == "--ff-only"
}

// crashAfterFastForward makes the next Land stop with an error right after the base moved.
func (e *env) crashAfterFastForward() {
	e.t.Helper()
	reg := &crashReg{Registry: testrepo.Patient{FS: e.reg}}
	e.opts.Reg = reg
	e.opts.Git = afterGit{Runner: e.repo.Git, after: func(args []string) {
		if isFastForward(args) {
			reg.armed.Store(true)
		}
	}}
}

// restoreDeps puts the real registry and git runner back.
func (e *env) restoreDeps() {
	e.opts.Reg = testrepo.Patient{FS: e.reg}
	e.opts.Git = e.repo.Git
}

// gateCfg appends a gate that logs each run to a file, and returns the config and a run counter.
func gateCfg(t *testing.T, cfg string) (string, func() int) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "gate.log")
	cfg += "gates:\n  - 'echo ran >> " + log + "'\n"
	return cfg, func() int {
		data, err := os.ReadFile(log) // #nosec G304 -- test temp dir
		if os.IsNotExist(err) {
			return 0
		}
		require.NoError(t, err)
		return strings.Count(string(data), "ran\n")
	}
}

func TestLandRecoversInterruptedLanding(t *testing.T) {
	t.Parallel()
	cases := []struct {
		setup   func(e *env)
		seed    map[string]string
		files   map[string]string
		name    string
		cfg     string
		advance bool // commit on the base after the crash
	}{
		{
			name: "rebase needed", cfg: plainCfg,
			files: map[string]string{"a.txt": "a\n"},
			setup: func(e *env) { e.commitOnMain("move base", map[string]string{"m.txt": "m\n"}) },
		},
		{
			name: "regenerate commit changes patch ids", cfg: generatedCfg, seed: generatedSeed(),
			files: map[string]string{"src/c.txt": "c\n"},
		},
		{
			name: "base advanced after the crash", cfg: plainCfg,
			files:   map[string]string{"a.txt": "a\n"},
			advance: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg, gateRuns := gateCfg(t, tc.cfg)
			e := newEnv(t, cfg, tc.seed)
			e.addTask("a", tc.files)
			if tc.setup != nil {
				tc.setup(e)
			}
			e.crashAfterFastForward()
			_, err := e.land(context.Background())
			require.ErrorIs(t, err, errCrash)
			require.Equal(t, registry.StateQueued, e.task("a").State)
			require.Equal(t, 1, gateRuns())
			tip := e.baseSHA()
			if tc.advance {
				tip = e.commitOnMain("later work", map[string]string{"later.txt": "l\n"})
			}
			e.restoreDeps()

			out := e.mustLand()

			require.Len(t, out, 1)
			assert.Equal(t, registry.StateLanded, out[0].State)
			assert.Contains(t, out[0].Detail, "recovered")
			assert.Equal(t, registry.StateLanded, e.task("a").State)
			assert.Equal(t, tip, e.baseSHA(), "recovery must not move the base")
			assert.Equal(t, 1, gateRuns(), "gates must not run again")
			assert.NoDirExists(t, e.worktreePath("a"))
			assert.False(t, e.branchExists("a"))
			landed := e.events(queue.EventLanded)
			require.Len(t, landed, 1)
			assert.Equal(t, "true", landed[0].Fields[queue.FieldRecovered])
			assert.Equal(t, out[0].Head, landed[0].Fields[queue.FieldHead])
			e.requireLinearHistory()
			e.requireNoLandDirs()
		})
	}
}

func TestLandIgnoresIntentWhoseHeadIsNotOnTheBase(t *testing.T) {
	t.Parallel()
	cfg, gateRuns := gateCfg(t, plainCfg)
	e := newEnv(t, cfg, nil)
	e.addTask("a", map[string]string{"a.txt": "a\n"})
	before := e.baseSHA()
	e.opts.Git = &failOnce{Runner: e.repo.Git, match: isFastForward}

	_, err := e.land(context.Background())
	require.Error(t, err)
	require.Equal(t, before, e.baseSHA())
	require.Len(t, e.events(queue.EventLandingIntent), 1)
	e.restoreDeps()

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateLanded, out[0].State)
	assert.NotContains(t, out[0].Detail, "recovered")
	assert.Equal(t, 2, gateRuns(), "the task runs its gates again")
	assert.True(t, e.onBase("a.txt"))
	landed := e.events(queue.EventLanded)
	require.Len(t, landed, 1)
	assert.Empty(t, landed[0].Fields[queue.FieldRecovered])
	assert.Len(t, e.events(queue.EventLandingIntent), 2)
}

func TestLandWritesIntentBeforeFastForward(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	task := e.addTask("a", map[string]string{"a.txt": "a\n"})
	before := e.baseSHA()
	e.opts.Reg = failJournal{Registry: testrepo.Patient{FS: e.reg}, event: queue.EventLandingIntent}

	_, err := e.land(context.Background())

	require.ErrorIs(t, err, errCrash)
	assert.Equal(t, before, e.baseSHA(), "no fast-forward without a journalled intent")
	assert.Equal(t, registry.StateQueued, e.task("a").State)
	e.restoreDeps()
	e.mustLand()
	intent := e.events(queue.EventLandingIntent)
	require.Len(t, intent, 1)
	assert.Equal(t, task.SubmittedSHA, intent[0].Fields[queue.FieldSubmitted])
	assert.Equal(t, before, intent[0].Fields[queue.FieldBaseBefore])
	assert.Equal(t, e.baseSHA(), intent[0].Fields[queue.FieldHead])
}

// failOnce fails the first git call that match accepts, without running it.
type failOnce struct {
	gitx.Runner
	match func(args []string) bool
	done  atomic.Bool
}

func (f *failOnce) Run(ctx context.Context, dir string, args ...string) (string, error) {
	if f.match(args) && f.done.CompareAndSwap(false, true) {
		return "", errCrash
	}
	return f.Runner.Run(ctx, dir, args...)
}

// failJournal fails journal writes of one event.
type failJournal struct {
	registry.Registry
	event string
}

func (f failJournal) Journal(e registry.Entry) error {
	if e.Event == f.event {
		return errCrash
	}
	return f.Registry.Journal(e)
}
