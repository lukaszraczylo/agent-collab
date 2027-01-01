package queue_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const plainCfg = "base: main\n"

func TestLandSingleTask(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	task := e.addTask("t1", map[string]string{"a.txt": "a\n"})
	before := e.commitOnMain("move base", map[string]string{"m.txt": "m\n"})

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, "t1", out[0].Task)
	assert.Equal(t, registry.StateLanded, out[0].State)
	after := e.baseSHA()
	assert.Equal(t, after, out[0].Head)
	assert.NotEqual(t, task.SubmittedSHA, after, "head must be the rebased commit")
	assert.Equal(t, before, e.git(e.common, "rev-parse", after+"^"))
	e.requireLinearHistory()
	e.requireGitClean()
	assert.FileExists(t, filepath.Join(e.repo.Dir, "a.txt"))
	assert.FileExists(t, filepath.Join(e.repo.Dir, "m.txt"))
	assert.NoDirExists(t, task.Worktree)
	assert.False(t, e.branchExists("t1"))
	e.requireNoLandDirs()
	assert.Equal(t, registry.StateLanded, e.task("t1").State)
	assert.True(t, e.task("t1").QueuedAt.IsZero())

	ev := e.events(queue.EventLanded)
	require.Len(t, ev, 1)
	assert.Equal(t, "t1", ev[0].Task)
	assert.Equal(t, before, ev[0].Fields[queue.FieldBaseBefore])
	assert.Equal(t, after, ev[0].Fields[queue.FieldBaseAfter])
	assert.Equal(t, after, ev[0].Fields[queue.FieldHead])
}

func TestLandNothingQueued(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	before := e.baseSHA()
	out := e.mustLand()
	assert.Empty(t, out)
	assert.Equal(t, before, e.baseSHA())
}

func TestLandTwoTasksInQueueOrder(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	e.addTask("alpha", map[string]string{"alpha.txt": "a\n"})
	e.addTask("zeta", map[string]string{"zeta.txt": "z\n"})
	e.queueAt("zeta", time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))

	out := e.mustLand()

	require.Len(t, out, 2)
	assert.Equal(t, "zeta", out[0].Task)
	assert.Equal(t, "alpha", out[1].Task)
	assert.Equal(t, registry.StateLanded, out[0].State)
	assert.Equal(t, registry.StateLanded, out[1].State)
	assert.Equal(t, out[0].Head, e.git(e.common, "rev-parse", out[1].Head+"^"), "second task rebased onto the first")
	assert.Equal(t, out[1].Head, e.baseSHA())
	e.requireLinearHistory()
	e.requireNoLandDirs()
}

func TestLandConflict(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, map[string]string{"shared.txt": "one\ntwo\nthree\n"})
	e.addTask("first", map[string]string{"shared.txt": "one\nFIRST\nthree\n"})
	second := e.addTask("second", map[string]string{"shared.txt": "one\nSECOND\nthree\n", "other.txt": "x\n"})

	out := e.mustLand()

	require.Len(t, out, 2)
	assert.Equal(t, registry.StateLanded, out[0].State)
	assert.Equal(t, registry.StateConflict, out[1].State)
	assert.Contains(t, out[1].Detail, "shared.txt")
	assert.NotContains(t, out[1].Detail, "other.txt")
	assert.Equal(t, out[0].Head, e.baseSHA(), "a conflicting task must not move the base")
	assert.DirExists(t, second.Worktree)
	assert.True(t, e.branchExists("second"))
	assert.Equal(t, second.SubmittedSHA, e.git(second.Worktree, "rev-parse", "HEAD"))
	assert.Empty(t, e.git(second.Worktree, "status", "--porcelain"))
	assert.Equal(t, registry.StateConflict, e.task("second").State)
	assert.Contains(t, e.task("second").Detail, "shared.txt")
	ev := e.events(queue.EventConflict)
	require.Len(t, ev, 1)
	assert.Contains(t, ev[0].Fields[queue.FieldFiles], "shared.txt")
	e.requireNoLandDirs()
}

func TestLandBrokenAfterCleanMerge(t *testing.T) {
	t.Parallel()
	cfg := "base: main\ngates:\n  - '! grep -q oldName use.txt || grep -q oldName def.txt'\n"
	e := newEnv(t, cfg, map[string]string{"def.txt": "oldName\n", "use.txt": "nothing\n"})
	e.addTask("rename", map[string]string{"def.txt": "newName\n"})
	user := e.addTask("user", map[string]string{"use.txt": "oldName\n"})

	out := e.mustLand()

	require.Len(t, out, 2)
	assert.Equal(t, registry.StateLanded, out[0].State)
	assert.Equal(t, registry.StateRejected, out[1].State)
	assert.Contains(t, out[1].Detail, "oldName")
	assert.Equal(t, out[0].Head, e.baseSHA())
	assert.DirExists(t, user.Worktree)
	assert.True(t, e.branchExists("user"))
	ev := e.events(queue.EventRejected)
	require.Len(t, ev, 1)
	assert.Contains(t, ev[0].Fields[queue.FieldGate], "oldName")
}

func TestLandGateFailure(t *testing.T) {
	t.Parallel()
	gate := "test ! -f trigger.txt || { echo START; yes x | head -n 5000; echo END; exit 3; }"
	e := newEnv(t, "base: main\ngates:\n  - '"+gate+"'\n", nil)
	e.addTask("bad", map[string]string{"trigger.txt": "t\n"})
	before := e.baseSHA()

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateRejected, out[0].State)
	assert.Contains(t, out[0].Detail, gate)
	assert.Contains(t, out[0].Detail, "END")
	_, output, _ := strings.Cut(out[0].Detail, "\n")
	assert.NotContains(t, output, "START", "only the tail of the output is kept")
	assert.Less(t, len(out[0].Detail), queue.MaxDetailBytes+len(gate)+64)
	assert.Equal(t, before, e.baseSHA())
	ev := e.events(queue.EventRejected)
	require.Len(t, ev, 1)
	assert.Equal(t, gate, ev[0].Fields[queue.FieldGate])
	assert.Contains(t, ev[0].Fields[queue.FieldDetail], "END")
}

func TestLandGatesRunInOrderStopAtFirstFailure(t *testing.T) {
	t.Parallel()
	cfg := "base: main\ngates:\n  - 'echo first-ran; exit 1'\n  - 'echo second-ran'\n"
	e := newEnv(t, cfg, nil)
	e.addTask("t1", map[string]string{"a.txt": "a\n"})
	out := e.mustLand()
	require.Len(t, out, 1)
	assert.Contains(t, out[0].Detail, "first-ran")
	assert.NotContains(t, out[0].Detail, "second-ran")
}

func TestLandChecks(t *testing.T) {
	t.Parallel()

	t.Run("blocking finding rejects", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		fc := &fakeCheck{name: "guard", findings: []check.Finding{
			{Check: "guard", Path: "a.txt", Line: 12, Detail: "deleted a landed line"},
			{Check: "guard", Path: "b.txt", Detail: strings.Repeat("long ", 3000)},
		}}
		e.opts.Checks = []check.Check{fc}
		e.addTask("t1", map[string]string{"a.txt": "a\n"})
		before := e.baseSHA()

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateRejected, out[0].State)
		assert.Contains(t, out[0].Detail, "guard")
		assert.Contains(t, out[0].Detail, "a.txt")
		assert.Contains(t, out[0].Detail, "12")
		assert.Contains(t, out[0].Detail, "deleted a landed line")
		assert.LessOrEqual(t, len(out[0].Detail), queue.MaxDetailBytes)
		assert.Equal(t, before, e.baseSHA())
		ev := e.events(queue.EventRejected)
		require.Len(t, ev, 1)
		assert.Equal(t, "guard", ev[0].Fields[queue.FieldCheck])
		e.requireNoLandDirs()
	})

	t.Run("waived finding lands and is journaled", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.opts.Checks = []check.Check{&fakeCheck{name: "guard", findings: []check.Finding{
			{Check: "guard", Path: "a.txt", Commit: "abc123", Reason: "rewrite", Waived: true},
		}}}
		e.addTask("t1", map[string]string{"a.txt": "a\n"})

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateLanded, out[0].State)
		ev := e.events(queue.EventWaived)
		require.Len(t, ev, 1)
		assert.Equal(t, "t1", ev[0].Task)
		assert.Equal(t, map[string]string{
			queue.FieldCheck: "guard", queue.FieldPath: "a.txt",
			queue.FieldCommit: "abc123", queue.FieldReason: "rewrite",
		}, ev[0].Fields)
	})

	t.Run("input describes the rebased tree", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		fc := &fakeCheck{name: "guard"}
		e.opts.Checks = []check.Check{fc}
		task := e.addTask("t1", map[string]string{"a.txt": "a\n"})
		tip := e.commitOnMain("move base", map[string]string{"m.txt": "m\n"})

		out := e.mustLand()

		require.Len(t, out, 1)
		require.Len(t, fc.seen, 1)
		in := fc.seen[0]
		assert.Equal(t, e.landDir("t1"), in.Dir)
		assert.Equal(t, e.common, in.CommonDir)
		assert.Equal(t, task.BaseSHA, in.BaseSHA)
		assert.Equal(t, tip, in.BaseTip)
		assert.Equal(t, out[0].Head, in.Head)
		assert.Equal(t, "t1", in.Task.ID)
		require.NotNil(t, in.Config)
		assert.Equal(t, "main", in.Config.Base)
	})

	t.Run("check error rejects the task and the run goes on", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		boom := errors.New("cannot read blame")
		e.opts.Checks = []check.Check{&fakeCheck{name: "guard", err: boom}}
		e.addTask("t1", map[string]string{"a.txt": "a\n"})
		before := e.baseSHA()

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateRejected, out[0].State)
		assert.Contains(t, out[0].Detail, boom.Error())
		assert.Equal(t, registry.StateRejected, e.task("t1").State)
		assert.Equal(t, before, e.baseSHA())
		e.requireNoLandDirs()
	})

	t.Run("rejected blocking findings skip the gates", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "base: main\ngates:\n  - 'echo gate-ran; exit 1'\n", nil)
		e.opts.Checks = []check.Check{&fakeCheck{name: "guard", findings: []check.Finding{{Check: "guard", Path: "a.txt", Detail: "bad"}}}}
		e.addTask("t1", map[string]string{"a.txt": "a\n"})
		out := e.mustLand()
		require.Len(t, out, 1)
		assert.NotContains(t, out[0].Detail, "gate-ran")
	})
}

func TestLandBounce(t *testing.T) {
	t.Parallel()

	cases := []struct {
		mutate func(e *env, task registry.Task)
		name   string
		reason string
	}{
		{
			name:   "branch tip moved after submit",
			reason: queue.DetailChangedAfterSubmit,
			mutate: func(e *env, task registry.Task) {
				e.commitIn(task.Worktree, "late", map[string]string{"late.txt": "l\n"})
			},
		},
		{
			name:   "tracked change in the task worktree",
			reason: "uncommitted",
			mutate: func(e *env, task registry.Task) {
				require.NoError(e.t, os.WriteFile(filepath.Join(task.Worktree, "a.txt"), []byte("edited\n"), fileMode))
			},
		},
		{
			name:   "untracked file in the task worktree",
			reason: "uncommitted",
			mutate: func(e *env, task registry.Task) {
				require.NoError(e.t, os.WriteFile(filepath.Join(task.Worktree, "stray.txt"), []byte("s\n"), fileMode))
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, plainCfg, nil)
			bad := e.addTask("bad", map[string]string{"a.txt": "a\n"})
			e.addTask("good", map[string]string{"g.txt": "g\n"})
			tc.mutate(e, bad)

			out := e.mustLand()

			require.Len(t, out, 2)
			assert.Equal(t, registry.StateActive, out[0].State)
			assert.Contains(t, out[0].Detail, tc.reason)
			assert.Equal(t, registry.StateActive, e.task("bad").State)
			assert.True(t, e.task("bad").QueuedAt.IsZero())
			assert.DirExists(t, bad.Worktree)
			assert.True(t, e.branchExists("bad"))
			assert.Equal(t, registry.StateLanded, out[1].State, "the run continues after a bounce")
			ev := e.events(queue.EventBounced)
			require.Len(t, ev, 1)
			assert.Contains(t, ev[0].Fields[queue.FieldReason], tc.reason)
			e.requireNoLandDirs()
		})
	}

	t.Run("missing branch", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		task := e.addTask("gone", map[string]string{"a.txt": "a\n"})
		e.git(e.common, "worktree", "remove", "--force", task.Worktree)
		e.git(e.common, "branch", "-D", task.Branch)
		before := e.baseSHA()

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateActive, out[0].State)
		assert.Contains(t, out[0].Detail, "missing")
		assert.Equal(t, before, e.baseSHA())
	})
}

const generatedCfg = `base: main
generated:
  - path: manifest.txt
    regenerate: 'if [ -f src/broken ]; then echo regen-boom; exit 7; fi; ls src > manifest.txt'
`

func generatedSeed() map[string]string {
	return map[string]string{"src/seed.txt": "s\n", "manifest.txt": "seed.txt\n"}
}

func TestLandGenerated(t *testing.T) {
	t.Parallel()

	t.Run("conflicting generated file is regenerated across several stops", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, generatedCfg, generatedSeed())
		e.addTask("a", map[string]string{"src/a.txt": "a\n", "manifest.txt": "a.txt\nseed.txt\n"})
		e.addTask("b",
			map[string]string{"src/b1.txt": "b\n", "manifest.txt": "b1.txt\nseed.txt\n"},
			map[string]string{"src/b2.txt": "b\n", "manifest.txt": "b1.txt\nb2.txt\nseed.txt\n"},
		)

		out := e.mustLand()

		require.Len(t, out, 2)
		assert.Equal(t, registry.StateLanded, out[0].State)
		assert.Equal(t, registry.StateLanded, out[1].State, out[1].Detail)
		got, err := os.ReadFile(filepath.Join(e.repo.Dir, "manifest.txt"))
		require.NoError(t, err)
		assert.Equal(t, "a.txt\nb1.txt\nb2.txt\nseed.txt\n", string(got))
		e.requireLinearHistory()
		e.requireGitClean()
		e.requireNoLandDirs()
	})

	t.Run("stale generated file is regenerated in its own commit", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, generatedCfg, generatedSeed())
		e.addTask("c", map[string]string{"src/c.txt": "c\n"})

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateLanded, out[0].State)
		got, err := os.ReadFile(filepath.Join(e.repo.Dir, "manifest.txt"))
		require.NoError(t, err)
		assert.Equal(t, "c.txt\nseed.txt\n", string(got))
		subjects := e.subjects()
		assert.Equal(t, "chore: regenerate manifest.txt", subjects[len(subjects)-1])
		assert.Equal(t, "manifest.txt", e.git(e.common, "show", "--name-only", "--format=", "refs/heads/main"))
	})

	t.Run("regenerate failure while resolving rejects", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, generatedCfg, generatedSeed())
		e.addTask("a", map[string]string{"src/a.txt": "a\n", "manifest.txt": "a.txt\nseed.txt\n"})
		bad := e.addTask("b", map[string]string{"src/broken": "x\n", "manifest.txt": "broken\nseed.txt\n"})

		out := e.mustLand()

		require.Len(t, out, 2)
		assert.Equal(t, registry.StateRejected, out[1].State)
		assert.Contains(t, out[1].Detail, "regen-boom")
		assert.Equal(t, out[0].Head, e.baseSHA())
		assert.DirExists(t, bad.Worktree)
		e.requireNoLandDirs()
	})

	t.Run("generated plus real conflict stays a conflict", func(t *testing.T) {
		t.Parallel()
		seed := generatedSeed()
		seed["shared.txt"] = "one\ntwo\nthree\n"
		e := newEnv(t, generatedCfg, seed)
		e.addTask("a", map[string]string{"shared.txt": "one\nA\nthree\n", "manifest.txt": "a.txt\nseed.txt\n"})
		e.addTask("b", map[string]string{"shared.txt": "one\nB\nthree\n", "manifest.txt": "b.txt\nseed.txt\n"})

		out := e.mustLand()

		require.Len(t, out, 2)
		assert.Equal(t, registry.StateConflict, out[1].State)
		assert.Contains(t, out[1].Detail, "shared.txt")
		assert.Equal(t, out[0].Head, e.baseSHA())
	})
}

func TestLandDirtyBaseCheckout(t *testing.T) {
	t.Parallel()

	t.Run("tracked change stops the run", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.addTask("t1", map[string]string{"a.txt": "a\n"})
		before := e.baseSHA()
		dirty := filepath.Join(e.repo.Dir, "README.md")
		require.NoError(t, os.WriteFile(dirty, []byte("local edit\n"), fileMode))

		out, err := e.land(context.Background())

		require.Error(t, err)
		assert.Contains(t, err.Error(), "README.md")
		assert.Empty(t, out)
		assert.Equal(t, registry.StateQueued, e.task("t1").State)
		assert.Equal(t, before, e.baseSHA())
		assert.Equal(t, " M README.md", e.git(e.repo.Dir, "status", "--porcelain", "--untracked-files=no"))
		assert.DirExists(t, e.worktreePath("t1"))
		e.requireNoLandDirs()
	})

	t.Run("untracked file does not block", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.addTask("t1", map[string]string{"a.txt": "a\n"})
		require.NoError(t, os.WriteFile(filepath.Join(e.repo.Dir, "scratch.txt"), []byte("s\n"), fileMode))
		out := e.mustLand()
		require.Len(t, out, 1)
		assert.Equal(t, registry.StateLanded, out[0].State)
	})
}

func TestLandLock(t *testing.T) {
	t.Parallel()

	t.Run("busy lock without wait", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.addTask("t1", map[string]string{"a.txt": "a\n"})
		before := e.baseSHA()
		unlock, err := e.reg.LandLock(context.Background(), false)
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, unlock()) })

		out, err := e.land(context.Background())

		require.ErrorIs(t, err, registry.ErrBusy)
		assert.Empty(t, out)
		assert.Equal(t, registry.StateQueued, e.task("t1").State)
		assert.Equal(t, before, e.baseSHA())
	})

	t.Run("two waiting runs land each task once", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		ids := []string{"t1", "t2", "t3"}
		for _, id := range ids {
			e.addTask(id, map[string]string{id + ".txt": id + "\n"})
		}
		e.opts.Wait = true

		var mu sync.Mutex
		var all []queue.Outcome
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				out, err := e.land(context.Background())
				assert.NoError(t, err)
				mu.Lock()
				all = append(all, out...)
				mu.Unlock()
			})
		}
		wg.Wait()

		seen := map[string]int{}
		for _, o := range all {
			assert.Equal(t, registry.StateLanded, o.State)
			seen[o.Task]++
		}
		assert.Equal(t, map[string]int{"t1": 1, "t2": 1, "t3": 1}, seen)
		assert.Len(t, e.events(queue.EventLanded), 3)
		e.requireLinearHistory()
		e.requireGitClean()
		e.requireNoLandDirs()
	})
}

func TestLandCrashLeftovers(t *testing.T) {
	t.Parallel()

	t.Run("plain stale directory", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.addTask("t1", map[string]string{"a.txt": "a\n"})
		stale := e.landDir("t1")
		require.NoError(t, os.MkdirAll(stale, dirMode))
		require.NoError(t, os.WriteFile(filepath.Join(stale, "junk.txt"), []byte("j\n"), fileMode))

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateLanded, out[0].State)
		e.requireNoLandDirs()
	})

	t.Run("registered stale worktree", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.addTask("t1", map[string]string{"a.txt": "a\n"})
		e.git(e.common, "worktree", "add", "--detach", e.landDir("t1"), baseBranch)

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateLanded, out[0].State)
		e.requireNoLandDirs()
	})
}

func TestLandBareLayout(t *testing.T) {
	t.Parallel()
	e := newBareEnv(t, plainCfg, nil)
	e.addTask("t1", map[string]string{"a.txt": "a\n"})
	before := e.baseSHA()
	_, err := e.tryGit(e.common, "worktree", "list", "--porcelain")
	require.NoError(t, err)

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateLanded, out[0].State, out[0].Detail)
	assert.NotEqual(t, before, e.baseSHA())
	assert.Equal(t, out[0].Head, e.baseSHA())
	assert.Equal(t, before, e.git(e.common, "rev-parse", out[0].Head+"^"))
	assert.NoDirExists(t, e.worktreePath("t1"))
	assert.False(t, e.branchExists("t1"))
	e.requireNoLandDirs()
}

func TestLandFromTaskWorktree(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	other := e.addTask("other", map[string]string{"o.txt": "o\n"})
	e.addTask("t1", map[string]string{"a.txt": "a\n"})
	e.queueAt("t1", time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	e.dir = other.Worktree

	out := e.mustLand()

	require.Len(t, out, 2)
	assert.Equal(t, registry.StateLanded, out[0].State)
	assert.Equal(t, registry.StateLanded, out[1].State, out[1].Detail)
}

func TestLandNotEnabled(t *testing.T) {
	t.Parallel()
	t.Run("empty queue returns nil", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "", nil)
		out, err := e.land(context.Background())
		require.NoError(t, err)
		assert.Empty(t, out)
	})
	t.Run("queued task is rejected with the reason", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "", nil)
		e.addTask("t1", map[string]string{"a.txt": "a\n"})
		before := e.baseSHA()
		out, err := e.land(context.Background())
		require.NoError(t, err)
		require.Len(t, out, 1)
		assert.Equal(t, registry.StateRejected, out[0].State)
		assert.Contains(t, out[0].Detail, config.ErrNotEnabled.Error())
		assert.Equal(t, before, e.baseSHA())
	})
}

func TestLandInfrastructureFailure(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	e.addTask("t1", map[string]string{"a.txt": "a\n"})
	e.commitOnMain("move base", map[string]string{"m.txt": "m\n"})
	before := e.baseSHA()
	env := append([]string{}, e.repo.Env...)
	env = append(env,
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=commit.gpgsign", "GIT_CONFIG_VALUE_0=true",
		"GIT_CONFIG_KEY_1=gpg.program", "GIT_CONFIG_VALUE_1=false",
	)
	e.opts.Git = gitx.Exec{Env: env}

	out, err := e.land(context.Background())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "gpg")
	assert.Empty(t, out)
	assert.Equal(t, registry.StateQueued, e.task("t1").State)
	assert.Empty(t, e.events(queue.EventConflict))
	assert.Equal(t, before, e.baseSHA())
	e.requireNoLandDirs()
}

func TestLandCancelledContextCleansUp(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "base: main\ngates:\n  - 'true'\n", nil)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	e.opts.Checks = []check.Check{&fakeCheck{name: "cancel", run: cancel}}
	e.addTask("t1", map[string]string{"a.txt": "a\n"})
	before := e.baseSHA()

	out, err := e.land(ctx)

	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, out)
	assert.Equal(t, registry.StateQueued, e.task("t1").State)
	assert.Equal(t, before, e.baseSHA())
	e.requireNoLandDirs()
}

func TestLandDeletesBranchWhileMainCheckoutIsOffBase(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, map[string]string{"a.txt": "a\n"})
	e.git(e.repo.Dir, "switch", "-c", "feature")
	e.addTask("t1", map[string]string{"b.txt": "b\n"})

	out := e.mustLand()

	require.Len(t, out, 1)
	require.Equal(t, registry.StateLanded, out[0].State, out[0].Detail)
	assert.False(t, e.branchExists("t1"), out[0].Detail)
}

func TestLandHoldsForIgnoredFileWhereAHiddenSubmoduleGoes(t *testing.T) {
	t.Parallel()
	// The base checkout must already have the setting, because git reads .gitmodules from there.
	e := newEnv(t, plainCfg, map[string]string{
		".gitignore":  "*.ign\n",
		".gitmodules": "[submodule \"s\"]\n\tpath = x.ign\n\turl = ./x\n\tignore = all\n",
	})
	e.addTask("t1", map[string]string{"a.txt": "a\n"})
	wt := e.worktreePath("t1")
	e.git(wt, "update-index", "--add", "--cacheinfo", "160000,"+e.baseSHA()+",x.ign")
	e.git(wt, "commit", "-m", "add submodule")
	require.NoError(t, os.Mkdir(filepath.Join(wt, "x.ign"), dirMode))
	e.setTask("t1", func(task *registry.Task) { task.SubmittedSHA = e.git(wt, "rev-parse", "HEAD") })
	require.NoError(t, os.WriteFile(filepath.Join(e.repo.Dir, "x.ign"), []byte("local\n"), fileMode))

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateQueued, out[0].State, out[0].Detail)
	assert.Equal(t, []string{"x.ign"}, out[0].Held)
}
