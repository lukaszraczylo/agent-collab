package queue_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/treelock"
)

func TestDirtyBaseRefusedBeforeGates(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "counter")
	e := newEnv(t, "base: main\ngates:\n  - 'echo run >> "+counter+"'\n", nil)
	e.addTask("t1", map[string]string{"a.txt": "a\n"})
	before := e.baseSHA()
	require.NoError(t, os.WriteFile(filepath.Join(e.repo.Dir, "README.md"), []byte("local edit\n"), fileMode))

	out, err := e.land(context.Background())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "README.md")
	assert.Empty(t, out)
	assert.NoFileExists(t, counter, "a gate ran against a dirty base")
	assert.Equal(t, registry.StateQueued, e.task("t1").State)
	assert.Equal(t, before, e.baseSHA())
	e.requireNoLandDirs()
}

func TestLandPicksUpTaskSubmittedDuringRun(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	e.addTask("t1", map[string]string{"a.txt": "a\n"})
	added := false
	e.opts.Checks = append(e.opts.Checks, &fakeCheck{name: "late", run: func() {
		if !added {
			added = true
			e.addTask("t2", map[string]string{"b.txt": "b\n"})
		}
	}})

	out := e.mustLand()

	require.Len(t, out, 2)
	assert.Equal(t, []string{"t1", "t2"}, []string{out[0].Task, out[1].Task})
	for _, o := range out {
		assert.Equal(t, registry.StateLanded, o.State, o.Task)
	}
	assert.Equal(t, registry.StateLanded, e.task("t2").State)
	e.requireLinearHistory()
}

func TestLandingStartedJournaled(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	e.addTask("t1", map[string]string{"a.txt": "a\n"})
	e.addTask("t2", map[string]string{"b.txt": "b\n"})

	e.mustLand()

	started := e.events(queue.EventLandingStarted)
	require.Len(t, started, 2)
	assert.Equal(t, "t1", started[0].Task)
	assert.Equal(t, "t2", started[1].Task)
	assert.Empty(t, e.events(queue.EventLandFailed))
}

func TestLandFailedJournaledWhenRunStops(t *testing.T) {
	t.Parallel()
	t.Run("cancelled run", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.addTask("t1", map[string]string{"a.txt": "a\n"})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		e.opts.Checks = append(e.opts.Checks, &fakeCheck{name: "cancel", run: cancel})

		_, err := e.land(ctx)

		require.ErrorIs(t, err, context.Canceled)
		failed := e.events(queue.EventLandFailed)
		require.Len(t, failed, 1)
		assert.Equal(t, "t1", failed[0].Task)
		assert.Contains(t, failed[0].Fields[queue.FieldDetail], "context canceled")
		assert.Equal(t, registry.StateQueued, e.task("t1").State)
	})
	t.Run("dirty base", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.addTask("t1", map[string]string{"a.txt": "a\n"})
		require.NoError(t, os.WriteFile(filepath.Join(e.repo.Dir, "README.md"), []byte("edit\n"), fileMode))

		_, err := e.land(context.Background())

		require.Error(t, err)
		failed := e.events(queue.EventLandFailed)
		require.Len(t, failed, 1)
		assert.Contains(t, failed[0].Fields[queue.FieldDetail], "README.md")
	})
}

func TestBouncedEntryNamesNewTip(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	task := e.addTask("t1", map[string]string{"a.txt": "a\n"})
	e.commitIn(task.Worktree, "late", map[string]string{"late.txt": "l\n"})
	tip := e.git(task.Worktree, "rev-parse", "HEAD")

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateActive, out[0].State)
	bounced := e.events(queue.EventBounced)
	require.Len(t, bounced, 1)
	assert.Equal(t, tip, bounced[0].Fields[queue.FieldTip])
}

func TestOnOutcomeFiresAsEachTaskSettles(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	e.addTask("t1", map[string]string{"a.txt": "a\n"})
	e.addTask("t2", map[string]string{"b.txt": "b\n"})
	var seen []string
	var seenWhenT2Checked []string
	e.opts.OnOutcome = func(o queue.Outcome) { seen = append(seen, o.Task) }
	e.opts.Checks = append(e.opts.Checks, &fakeCheck{name: "probe", run: func() {
		if len(seen) == 1 {
			seenWhenT2Checked = append([]string(nil), seen...)
		}
	}})

	out := e.mustLand()

	require.Len(t, out, 2)
	assert.Equal(t, []string{"t1", "t2"}, seen)
	assert.Equal(t, []string{"t1"}, seenWhenT2Checked, "t1 must be reported before t2 is checked")
}

func TestGateTimeoutRejectsAndRunContinues(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "pid")
	const marker = "61.37"
	gate := "if [ -f a.txt ]; then echo $$ > " + pidFile + "; echo started; sleep " + marker + "; fi"
	e := newEnv(t, "base: main\ngate_timeout: 1s\ngates:\n  - '"+gate+"'\n", nil)
	e.addTask("t1", map[string]string{"a.txt": "a\n"})
	e.addTask("t2", map[string]string{"b.txt": "b\n"})
	before := e.baseSHA()

	start := time.Now()
	out := e.mustLand()

	require.Len(t, out, 2)
	assert.Equal(t, registry.StateRejected, out[0].State)
	assert.Contains(t, out[0].Detail, "gate timed out after 1s: "+gate)
	assert.Equal(t, registry.StateLanded, out[1].State)
	assert.Less(t, time.Since(start), 30*time.Second)
	assert.NotEqual(t, before, e.baseSHA())
	assert.False(t, e.onBase("a.txt"))
	assert.Equal(t, registry.StateRejected, e.task("t1").State)
	rejected := e.events(queue.EventRejected)
	require.Len(t, rejected, 1)
	assert.Equal(t, gate, rejected[0].Fields[queue.FieldGate])
	// The gate shell leads its own process group, so its pid is the group id. Matching only this
	// group keeps parallel runs of this test in other worktrees from failing it.
	pid, err := os.ReadFile(pidFile) // #nosec G304 -- path under t.TempDir()
	require.NoError(t, err)
	pgrep := exec.Command("pgrep", "-g", strings.TrimSpace(string(pid))) // #nosec G204 -- pid written by the test gate
	assert.Error(t, pgrep.Run(), "a gate process survived the timeout")
	e.requireNoLandDirs()
}

func TestGateOutputTeedToLog(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "", nil)
	logPath := filepath.Join(e.common, "collab", "logs", "t1.log")
	// The second gate reads the log while the landing runs, which proves the tee is live.
	cfg := "base: main\ngates:\n  - 'echo gate-one-output'\n  - 'grep -q gate-one-output " + logPath + " && echo gate-two-output'\n"
	e.repo.Write(".collab.yaml", cfg)
	e.repo.Commit("config", ".collab.yaml")
	e.addTask("t1", map[string]string{"a.txt": "a\n"})
	e.addTask("t2", map[string]string{"b.txt": "b\n"})
	var starts []queue.GateStart
	e.opts.OnGate = func(g queue.GateStart) { starts = append(starts, g) }

	out := e.mustLand()

	require.Len(t, out, 2)
	assert.Equal(t, registry.StateLanded, out[0].State, out[0].Detail)
	require.Len(t, starts, 4)
	assert.Equal(t, queue.GateStart{Task: "t1", N: 1, Total: 2, Command: "echo gate-one-output", Log: logPath}, starts[0])
	assert.Equal(t, 2, starts[1].N)
	assert.Equal(t, "t2", starts[2].Task)
	log, err := os.ReadFile(logPath) // #nosec G304 -- test path under t.TempDir
	require.NoError(t, err)
	assert.Contains(t, string(log), "gate-one-output")
	assert.Contains(t, string(log), "gate-two-output")
	t2log, err := os.ReadFile(filepath.Join(e.common, "collab", "logs", "t2.log")) // #nosec G304 -- test path
	require.NoError(t, err)
	assert.Contains(t, string(t2log), "gate-two-output")
}

func TestLandingTreeHeldWhileGatesRun(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "base: main\ngates:\n  - 'true'\n", nil)
	e.addTask("t1", map[string]string{"a.txt": "a\n"})
	tree := filepath.Join(queue.LandRoot(e.common), "t1")
	var busyDuringGate bool
	var busyErr error
	e.opts.OnGate = func(queue.GateStart) { busyDuringGate, busyErr = treelock.Busy(tree) }

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateLanded, out[0].State, out[0].Detail)
	require.NoError(t, busyErr)
	assert.True(t, busyDuringGate, "the landing tree must be held while its gates run")
	busy, err := treelock.Busy(tree)
	require.NoError(t, err)
	assert.False(t, busy, "the landing must release its tree")
	_, err = os.Stat(tree + treelock.Suffix)
	assert.ErrorIs(t, err, os.ErrNotExist, "the landing must remove the lock file")
}

func TestGateLogTruncatedPerLanding(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "base: main\ngates:\n  - 'echo fresh'\n", nil)
	logPath := filepath.Join(e.common, "collab", "logs", "t1.log")
	require.NoError(t, os.MkdirAll(filepath.Dir(logPath), dirMode))
	require.NoError(t, os.WriteFile(logPath, []byte("stale-from-earlier-landing\n"), fileMode))
	e.addTask("t1", map[string]string{"a.txt": "a\n"})

	e.mustLand()

	log, err := os.ReadFile(logPath) // #nosec G304 -- test path under t.TempDir
	require.NoError(t, err)
	assert.NotContains(t, string(log), "stale-from-earlier-landing")
	assert.Contains(t, string(log), "fresh")
}

func TestLandByID(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) *env {
		t.Helper()
		e := newEnv(t, plainCfg, nil)
		e.addTask("a", map[string]string{"a.txt": "a\n"})
		e.addTask("b", map[string]string{"b.txt": "b\n"})
		e.addTask("c", map[string]string{"c.txt": "c\n"})
		return e
	}
	t.Run("good: only the named tasks land, in the given order", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		e.opts.IDs = []string{"c", "b"}

		out := e.mustLand()

		require.Len(t, out, 2)
		assert.Equal(t, []string{"c", "b"}, []string{out[0].Task, out[1].Task})
		assert.Equal(t, registry.StateQueued, e.task("a").State)
		assert.Equal(t, []string{"c commit a", "b commit a"}, e.subjects()[2:], "base order follows the ids")
	})
	t.Run("bad: unknown id fails before any landing", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		before := e.baseSHA()
		e.opts.IDs = []string{"a", "nope"}

		out, err := e.land(context.Background())

		require.Error(t, err)
		assert.Contains(t, err.Error(), "nope")
		assert.Empty(t, out)
		assert.Equal(t, before, e.baseSHA())
		assert.Equal(t, registry.StateQueued, e.task("a").State)
	})
	t.Run("bad: a task that is not queued fails before any landing", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		e.setTask("b", func(tk *registry.Task) { tk.State = registry.StateActive })
		before := e.baseSHA()
		e.opts.IDs = []string{"a", "b"}

		_, err := e.land(context.Background())

		require.Error(t, err)
		assert.Contains(t, err.Error(), "b")
		assert.Contains(t, err.Error(), "not queued")
		assert.Equal(t, before, e.baseSHA())
	})
	t.Run("bad: a repeated id", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		e.opts.IDs = []string{"a", "a"}

		_, err := e.land(context.Background())

		require.Error(t, err)
		assert.Contains(t, err.Error(), "twice")
	})
}

func TestLandPicksAMovedTaskInTheNewOrder(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	for _, id := range []string{"a", "b", "c"} {
		e.addTask(id, map[string]string{id + ".txt": id + "\n"})
	}
	// While a lands, c moves in front of b.
	moved := false
	e.opts.OnOutcome = func(o queue.Outcome) {
		if o.Task != "a" || moved {
			return
		}
		moved = true
		e.setTask("c", func(tk *registry.Task) { tk.QueuedAt = e.task("b").QueuedAt.Add(-time.Nanosecond) })
	}

	out := e.mustLand()

	require.Len(t, out, 3)
	assert.Equal(t, []string{"a", "c", "b"}, []string{out[0].Task, out[1].Task, out[2].Task})
}

func TestLandSkipsATaskUnsubmittedDuringTheRun(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	for _, id := range []string{"a", "b"} {
		e.addTask(id, map[string]string{id + ".txt": id + "\n"})
	}
	e.opts.OnOutcome = func(o queue.Outcome) {
		if o.Task == "a" {
			e.setTask("b", func(tk *registry.Task) { tk.State, tk.QueuedAt = registry.StateActive, time.Time{} })
		}
	}

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateActive, e.task("b").State)
}

func TestGateKilledBySignalRejectsAndRunContinues(t *testing.T) {
	t.Parallel()
	gate := "if [ -f a.txt ]; then kill -9 $$; fi"
	e := newEnv(t, "base: main\ngates:\n  - '"+gate+"'\n", nil)
	e.addTask("t1", map[string]string{"a.txt": "a\n"})
	e.addTask("t2", map[string]string{"b.txt": "b\n"})

	out := e.mustLand()

	require.Len(t, out, 2)
	assert.Equal(t, registry.StateRejected, out[0].State, out[0].Detail)
	assert.Equal(t, registry.StateLanded, out[1].State, out[1].Detail)
	rejected := e.events(queue.EventRejected)
	require.Len(t, rejected, 1)
	assert.Equal(t, queue.ClassTest, rejected[0].Fields[queue.FieldReasonClass])
	assert.Contains(t, rejected[0].Fields[queue.FieldReason], "killed by a signal")
	e.requireNoLandDirs()
}

func TestDeleteBranchKeepsBranchInUse(t *testing.T) {
	t.Parallel()
	const branch = "topic"
	// setup leaves branch in use by dir without a "branch" line in git worktree list.
	tests := []struct {
		setup  func(e *env, dir string)
		name   string
		linked bool
	}{
		{name: "bad stopped rebase in the main checkout", setup: func(e *env, dir string) {
			_, err := e.tryGit(dir, "rebase", "main")
			require.Error(e.t, err, "the rebase must stop on a conflict")
		}},
		{name: "bad stopped apply rebase in a linked worktree", linked: true, setup: func(e *env, dir string) {
			_, err := e.tryGit(dir, "rebase", "--apply", "main")
			require.Error(e.t, err, "the rebase must stop on a conflict")
		}},
		{name: "bad bisect in a linked worktree", linked: true, setup: func(e *env, dir string) {
			e.git(dir, "bisect", "start")
			e.git(dir, "bisect", "bad")
			e.git(dir, "bisect", "good", "HEAD~2")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, "base: main\n", nil)
			dir := e.repo.Dir
			if tt.linked {
				dir = e.worktreePath(branch)
				e.git(e.common, "worktree", "add", "-b", branch, dir, "main")
			} else {
				e.git(dir, "switch", "-c", branch)
			}
			e.commitIn(dir, "one", map[string]string{"c.txt": "one\n"})
			e.commitIn(dir, "two", map[string]string{"c.txt": "two\n"})
			tip := e.git(e.common, "rev-parse", "refs/heads/"+branch)
			if !tt.linked {
				e.git(dir, "switch", "main")
			}
			e.commitOnMain("conflict", map[string]string{"c.txt": "main\n"})
			if !tt.linked {
				e.git(dir, "switch", branch)
			}
			tt.setup(e, dir)
			require.NotContains(t, e.git(e.common, "worktree", "list", "--porcelain"), "branch refs/heads/"+branch)

			err := queue.DeleteBranch(context.Background(), e.repo.Git, e.common, branch, tip)

			require.ErrorContains(t, err, "rebased or bisected")
			assert.Equal(t, tip, e.git(e.common, "rev-parse", "refs/heads/"+branch))
		})
	}
}

func TestDeleteBranchIgnoresStrayFileInWorktreeDirs(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "base: main\n", nil)
	e.git(e.common, "worktree", "add", "-b", "other", e.worktreePath("other"), "main")
	e.git(e.repo.Dir, "branch", "topic", "main")
	require.NoError(t, os.WriteFile(filepath.Join(e.common, "worktrees", ".DS_Store"), nil, 0o600))

	err := queue.BranchInUse(t.Context(), e.repo.Git, e.common, "topic", "")

	require.NoError(t, err)
}

func TestDeleteBranchKeepsBranchOfRebaseUpdateRefs(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "base: main\n", nil)
	dir := e.repo.Dir
	e.git(dir, "switch", "-c", "lower")
	e.commitIn(dir, "one", map[string]string{"c.txt": "one\n"})
	e.git(dir, "switch", "-c", "upper")
	e.commitIn(dir, "two", map[string]string{"c.txt": "two\n"})
	e.git(dir, "switch", "main")
	e.commitOnMain("conflict", map[string]string{"c.txt": "main\n"})
	e.git(dir, "switch", "upper")
	_, err := e.tryGit(dir, "rebase", "--update-refs", "main")
	require.Error(t, err, "the rebase must stop on a conflict")
	tip := e.git(e.common, "rev-parse", "refs/heads/lower")

	err = queue.DeleteBranch(context.Background(), e.repo.Git, e.common, "lower", tip)

	require.ErrorContains(t, err, "rebased or bisected")
	assert.Equal(t, tip, e.git(e.common, "rev-parse", "refs/heads/lower"))
}

// Land rebased the branch, so cleanup would move it before it deletes it.
func TestLandKeepsBranchThatAnotherWorktreeRebases(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	e.addTask("a", map[string]string{"c.txt": "task\n"})
	tip := e.git(e.common, "rev-parse", "refs/heads/agent/a")
	other := e.worktreePath("other")
	e.git(e.common, "worktree", "add", "--detach", other, "main")
	e.commitIn(other, "clash", map[string]string{"c.txt": "other\n"})
	clash := e.git(other, "rev-parse", "HEAD")
	e.commitOnMain("move the base", map[string]string{"d.txt": "main\n"})
	// The task worktree holds the branch until land removes it, so start the rebase after that.
	e.opts.Git = &afterCall{Runner: e.repo.Git, match: removes(e.worktreePath("a")), do: func() {
		_, err := e.tryGit(other, "rebase", clash, "agent/a")
		require.Error(t, err, "the rebase must stop on a conflict")
	}}

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateLanded, out[0].State)
	assert.Contains(t, out[0].Detail, "rebased or bisected")
	assert.Equal(t, tip, e.git(e.common, "rev-parse", "refs/heads/agent/a"))
}

func removes(worktree string) func(args []string) bool {
	return func(args []string) bool {
		return gitCall("worktree", "remove")(args) && args[len(args)-1] == worktree
	}
}

// afterCall runs do after the first git call that match accepts.
type afterCall struct {
	gitx.Runner
	match func(args []string) bool
	do    func()
	done  atomic.Bool
}

func (a *afterCall) Run(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := a.Runner.Run(ctx, dir, args...)
	if err == nil && a.match(args) && a.done.CompareAndSwap(false, true) {
		a.do()
	}
	return out, err
}
