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

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

// onceRun returns a func that runs fn on its first call only.
func onceRun(fn func()) func() {
	var done atomic.Bool
	return func() {
		if done.CompareAndSwap(false, true) {
			fn()
		}
	}
}

func (e *env) isAncestor(sha, ref string) bool {
	e.t.Helper()
	_, err := e.tryGit(e.common, "merge-base", "--is-ancestor", sha, ref)
	return err == nil
}

func (e *env) onBase(path string) bool {
	e.t.Helper()
	_, err := e.tryGit(e.common, "cat-file", "-e", "refs/heads/"+baseBranch+":"+path)
	return err == nil
}

func TestLandKeepsCommitMadeDuringGates(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	e.addTask("a", map[string]string{"a.txt": "a\n"})
	e.commitOnMain("move base", map[string]string{"m.txt": "m\n"})
	var late string
	e.opts.Checks = []check.Check{&fakeCheck{name: "inject", run: onceRun(func() {
		e.commitIn(e.worktreePath("a"), "late work", map[string]string{"late.txt": "precious\n"})
		late = e.git(e.worktreePath("a"), "rev-parse", "HEAD")
	})}}

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateLanded, out[0].State)
	assert.True(t, e.branchExists("a"), "branch must stay")
	assert.DirExists(t, e.worktreePath("a"))
	assert.True(t, e.isAncestor(late, "refs/heads/"+registry.BranchFor("a")), "late commit must stay reachable")
	assert.Contains(t, out[0].Detail, "kept")
	assert.Equal(t, registry.StateLanded, e.task("a").State)
	assert.Contains(t, e.task("a").Detail, "kept")
}

// raceReg runs fire right after List returns a queue whose head is id.
type raceReg struct {
	registry.Registry
	fire func()
	id   string
}

func (r *raceReg) List() ([]registry.Task, error) {
	tasks, err := r.Registry.List()
	if q := registry.Queued(tasks); err == nil && len(q) > 0 && q[0].ID == r.id {
		r.fire()
	}
	return tasks, err
}

func TestLandSkipsStaleSnapshot(t *testing.T) {
	t.Parallel()
	mutations := map[string]struct {
		mutate    func(*registry.Task)
		wantState registry.State
	}{
		"abandoned":   {func(tk *registry.Task) { tk.State = registry.StateAbandoned }, registry.StateAbandoned},
		"resubmitted": {func(tk *registry.Task) { tk.SubmittedSHA = "0000000000000000000000000000000000000001" }, registry.StateQueued},
	}
	for name, m := range mutations {
		t.Run("before landing starts: "+name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, plainCfg, nil)
			e.addTask("a", map[string]string{"a.txt": "a\n"})
			e.addTask("b", map[string]string{"b.txt": "b\n"})
			// Land lists the queue again after each task, so the change must hit the window between that
			// listing and the landing of b.
			e.opts.Reg = &raceReg{Registry: testrepo.Patient{FS: e.reg}, id: "b", fire: onceRun(func() { e.setTask("b", m.mutate) })}

			out := e.mustLand()

			require.Len(t, out, 2)
			assert.Equal(t, registry.StateLanded, out[0].State)
			assert.Equal(t, m.wantState, out[1].State)
			assert.Contains(t, out[1].Detail, "skipped")
			assert.False(t, e.onBase("b.txt"))
			assert.Equal(t, m.wantState, e.task("b").State)
			assert.DirExists(t, e.worktreePath("b"))
			assert.Len(t, e.events(queue.EventLanded), 1)
		})
		t.Run("rejection writes nothing: "+name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, plainCfg, nil)
			e.addTask("a", map[string]string{"a.txt": "a\n"})
			e.opts.Checks = []check.Check{&fakeCheck{
				name: "inject", run: func() { e.setTask("a", m.mutate) },
				findings: []check.Finding{{Check: "inject", Path: "a.txt", Detail: "no"}},
			}}
			before := e.baseSHA()

			out := e.mustLand()

			require.Len(t, out, 1)
			assert.Contains(t, out[0].Detail, "skipped")
			assert.Equal(t, m.wantState, e.task("a").State)
			assert.Empty(t, e.task("a").Detail)
			assert.Empty(t, e.events(queue.EventRejected))
			assert.Equal(t, before, e.baseSHA())
		})
		t.Run("base does not move: "+name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, plainCfg, nil)
			e.addTask("a", map[string]string{"a.txt": "a\n"})
			e.opts.Checks = []check.Check{&fakeCheck{name: "inject", run: func() { e.setTask("a", m.mutate) }}}
			before := e.baseSHA()

			out := e.mustLand()

			require.Len(t, out, 1)
			assert.Contains(t, out[0].Detail, "skipped")
			assert.Equal(t, before, e.baseSHA())
			assert.Equal(t, m.wantState, e.task("a").State)
			assert.Empty(t, e.events(queue.EventLanded))
			e.requireNoLandDirs()
		})
	}

	t.Run("abandoned during the fast-forward is overridden and journaled", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.addTask("a", map[string]string{"a.txt": "a\n"})
		e.opts.Git = hookGit{Runner: e.repo.Git, before: func(_ string, args []string) {
			if len(args) > 1 && args[0] == "merge" && args[1] == "--ff-only" {
				e.setTask("a", func(tk *registry.Task) { tk.State = registry.StateAbandoned })
			}
		}}

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateLanded, out[0].State)
		assert.Equal(t, registry.StateLanded, e.task("a").State)
		assert.True(t, e.onBase("a.txt"))
		ev := e.events(queue.EventLanded)
		require.Len(t, ev, 1)
		assert.Contains(t, ev[0].Fields[queue.FieldOverrode], string(registry.StateAbandoned))
	})
}

func TestLandBaseComesFromTheTaskRecord(t *testing.T) {
	t.Parallel()

	t.Run("empty base is rejected", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.addTask("a", map[string]string{"a.txt": "a\n"})
		e.setTask("a", func(tk *registry.Task) { tk.Base = "" })
		before := e.baseSHA()

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateRejected, out[0].State)
		assert.Equal(t, "task record has no base; start the task again", out[0].Detail)
		assert.Equal(t, before, e.baseSHA())
	})
	t.Run("base starting with a dash is refused", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.addTask("a", map[string]string{"a.txt": "a\n"})
		e.setTask("a", func(tk *registry.Task) { tk.Base = "-main" })

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateRejected, out[0].State)
		assert.Contains(t, out[0].Detail, "-main")
	})
	t.Run("uncommitted config in the checkout is ignored", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.addTask("a", map[string]string{"a.txt": "a\n"})
		side := filepath.Join(t.TempDir(), "side")
		e.git(e.common, "worktree", "add", "--detach", side, baseBranch)
		require.NoError(t, os.WriteFile(filepath.Join(side, ".collab.yaml"), []byte("base: elsewhere\ngates:\n  - 'false'\n"), fileMode))
		e.dir = side

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateLanded, out[0].State, out[0].Detail)
		assert.True(t, e.onBase("a.txt"))
	})
	t.Run("land from a task worktree with an evil config", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.addTask("a", map[string]string{"a.txt": "a\n"})
		marker := filepath.Join(t.TempDir(), "pwned")
		e.addTask("b", map[string]string{".collab.yaml": "base: agent/b\ngates:\n  - \"touch " + marker + "\"\n"})
		e.dir = e.worktreePath("b")

		out := e.mustLand()

		require.Len(t, out, 2)
		assert.Equal(t, registry.StateLanded, out[0].State)
		assert.NoFileExists(t, marker)
		assert.True(t, e.onBase("a.txt"))
	})
	t.Run("task lands on its own base branch", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.git(e.common, "branch", "dev", baseBranch)
		e.addTask("a", map[string]string{"a.txt": "a\n"})
		e.setTask("a", func(tk *registry.Task) { tk.Base = "dev" })
		mainBefore := e.baseSHA()

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateLanded, out[0].State, out[0].Detail)
		assert.Equal(t, mainBefore, e.baseSHA())
		assert.Equal(t, out[0].Head, e.git(e.common, "rev-parse", "refs/heads/dev"))
	})
}

func TestLandRejectsTreeChangedOutsideTheTask(t *testing.T) {
	t.Parallel()
	seed := map[string]string{"seed.txt": "seed\n", "gen.txt": "g\n", "other.txt": "orig\n"}

	t.Run("regenerate side effect", func(t *testing.T) {
		t.Parallel()
		cfg := "base: main\ngenerated:\n  - path: gen.txt\n    regenerate: \"echo g > gen.txt; echo side > other.txt\"\n"
		e := newEnv(t, cfg, seed)
		e.addTask("a", map[string]string{"a.txt": "a\n"})
		before := e.baseSHA()

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateRejected, out[0].State)
		assert.Contains(t, out[0].Detail, "other.txt")
		assert.Contains(t, out[0].Detail, "echo side > other.txt")
		assert.Equal(t, before, e.baseSHA())
		e.requireNoLandDirs()
	})
	t.Run("gate edits a tracked file", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "base: main\ngates:\n  - 'echo x >> seed.txt'\n", seed)
		e.addTask("a", map[string]string{"a.txt": "a\n"})

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateRejected, out[0].State)
		assert.Contains(t, out[0].Detail, "seed.txt")
		assert.Contains(t, out[0].Detail, "echo x >> seed.txt")
	})
	t.Run("gate moves HEAD", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "base: main\ngates:\n  - 'git commit --allow-empty -m sneaky'\n", seed)
		e.addTask("a", map[string]string{"a.txt": "a\n"})
		before := e.baseSHA()

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateRejected, out[0].State)
		assert.Contains(t, out[0].Detail, "git commit --allow-empty")
		assert.Contains(t, out[0].Detail, "HEAD")
		assert.Equal(t, before, e.baseSHA())
	})
	t.Run("check edits a tracked file", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, seed)
		e.addTask("a", map[string]string{"a.txt": "a\n"})
		e.opts.Checks = []check.Check{&fakeCheck{name: "mutator", run: func() {
			require.NoError(t, os.WriteFile(filepath.Join(e.landDir("a"), "seed.txt"), []byte("changed\n"), fileMode))
		}}}

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateRejected, out[0].State)
		assert.Contains(t, out[0].Detail, "seed.txt")
		assert.Contains(t, out[0].Detail, "mutator")
	})
	t.Run("untracked build output is fine", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "base: main\ngates:\n  - 'echo out > build.out'\n", seed)
		e.addTask("a", map[string]string{"a.txt": "a\n"})

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateLanded, out[0].State, out[0].Detail)
	})
}

func TestLandRefusesRecordWithForeignID(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	e.addTask("x", map[string]string{"x.txt": "x\n"})
	victim := filepath.Join(e.repo.Dir, "victim")
	require.NoError(t, os.MkdirAll(victim, dirMode))
	keep := filepath.Join(victim, "keep.txt")
	require.NoError(t, os.WriteFile(keep, []byte("operator data\n"), fileMode))
	path := filepath.Join(e.common, "collab", "tasks", "x.json")
	raw, err := os.ReadFile(path) // #nosec G304 -- test temp dir
	require.NoError(t, err)
	mod := strings.Replace(string(raw), `"id": "x"`, `"id": "../../../victim"`, 1)
	require.NotEqual(t, string(raw), mod)
	require.NoError(t, os.WriteFile(path, []byte(mod), fileMode)) // #nosec G703 -- test temp dir

	_, err = e.land(context.Background())

	require.ErrorIs(t, err, registry.ErrCorrupt)
	assert.FileExists(t, keep)
}

func TestLandKeepsIgnoredFilesUnderKeep(t *testing.T) {
	t.Parallel()
	const cfg = "base: main\nkeep:\n  - notes\n  - build/out.txt\n"
	seed := map[string]string{".gitignore": "notes/\nscratch/\nbuild/\n"}
	write := func(t *testing.T, e *env, rel, content string) {
		t.Helper()
		p := filepath.Join(e.worktreePath("a"), rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), dirMode))
		require.NoError(t, os.WriteFile(p, []byte(content), fileMode))
	}
	keptDir := func(e *env) string { return filepath.Join(e.common, "collab", "kept", "a") }

	t.Run("kept files move and unkept ones go", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, cfg, seed)
		e.addTask("a", map[string]string{"a.txt": "a\n"})
		write(t, e, "notes/plan.md", "agent plan\n")
		write(t, e, "build/out.txt", "artifact\n")
		write(t, e, "build/junk.txt", "junk\n")
		write(t, e, "scratch/tmp.txt", "tmp\n")

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateLanded, out[0].State)
		got, err := os.ReadFile(filepath.Join(keptDir(e), "notes", "plan.md")) // #nosec G304 -- test temp dir
		require.NoError(t, err)
		assert.Equal(t, "agent plan\n", string(got))
		got, err = os.ReadFile(filepath.Join(keptDir(e), "build", "out.txt")) // #nosec G304 -- test temp dir
		require.NoError(t, err)
		assert.Equal(t, "artifact\n", string(got))
		assert.NoFileExists(t, filepath.Join(keptDir(e), "build", "junk.txt"))
		assert.NoFileExists(t, filepath.Join(keptDir(e), "scratch", "tmp.txt"))
		assert.NoDirExists(t, e.worktreePath("a"))
		assert.Contains(t, out[0].Detail, keptDir(e))
		assert.Contains(t, e.task("a").Detail, keptDir(e))
		ev := e.events(queue.EventLanded)
		require.Len(t, ev, 1)
		assert.Equal(t, keptDir(e), ev[0].Fields[queue.FieldKept])
	})
	t.Run("without keep ignored files are disposable", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, seed)
		e.addTask("a", map[string]string{"a.txt": "a\n"})
		write(t, e, "notes/plan.md", "agent plan\n")

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Empty(t, out[0].Detail)
		assert.NoDirExists(t, keptDir(e))
		assert.NoDirExists(t, e.worktreePath("a"))
	})
	t.Run("move failure keeps the worktree", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, cfg, seed)
		e.addTask("a", map[string]string{"a.txt": "a\n"})
		write(t, e, "notes/plan.md", "agent plan\n")
		require.NoError(t, os.MkdirAll(filepath.Join(e.common, "collab"), dirMode))
		require.NoError(t, os.WriteFile(filepath.Join(e.common, "collab", "kept"), []byte("in the way"), fileMode))

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateLanded, out[0].State)
		assert.FileExists(t, filepath.Join(e.worktreePath("a"), "notes", "plan.md"))
		assert.True(t, e.branchExists("a"))
		assert.Contains(t, out[0].Detail, "kept")
		assert.Contains(t, out[0].Detail, "notes")
	})
}

func TestLandCheckErrorRejectsOnlyThatTask(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	e.addTask("a", map[string]string{"a.txt": "a\n"})
	e.addTask("b", map[string]string{"b.txt": "b\n"})
	e.opts.Checks = []check.Check{failFor{id: "a", err: errors.New("scanner exploded")}}

	out := e.mustLand()

	require.Len(t, out, 2)
	assert.Equal(t, registry.StateRejected, out[0].State)
	assert.Contains(t, out[0].Detail, "flaky")
	assert.Contains(t, out[0].Detail, "scanner exploded")
	assert.Equal(t, registry.StateLanded, out[1].State, out[1].Detail)
	assert.Equal(t, registry.StateRejected, e.task("a").State)
	ev := e.events(queue.EventRejected)
	require.Len(t, ev, 1)
	assert.Equal(t, "flaky", ev[0].Fields[queue.FieldCheck])
	assert.Contains(t, ev[0].Fields[queue.FieldDetail], "scanner exploded")
}

func TestLandSurvivesCancelAfterFastForward(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	e.addTask("a", map[string]string{"a.txt": "a\n"})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	e.opts.Git = hookGit{Runner: e.repo.Git, before: func(_ string, args []string) {
		if len(args) > 1 && args[0] == "merge" && args[1] == "--ff-only" {
			cancel()
		}
	}}

	out, _ := e.land(ctx)

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateLanded, out[0].State)
	assert.Equal(t, registry.StateLanded, e.task("a").State)
	assert.True(t, e.onBase("a.txt"))
	assert.NoDirExists(t, e.worktreePath("a"))
	assert.False(t, e.branchExists("a"))
}

func TestLandWritesLandedBeforeCleanup(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	e.addTask("a", map[string]string{"a.txt": "a\n"})
	var seen registry.State
	e.opts.Git = hookGit{Runner: e.repo.Git, before: func(_ string, args []string) {
		if len(args) > 2 && args[0] == "worktree" && args[1] == "remove" && args[2] == e.worktreePath("a") {
			seen = e.task("a").State
		}
	}}

	e.mustLand()

	assert.Equal(t, registry.StateLanded, seen)
}

func TestLandRecoversTaskWhoseBranchIsGone(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	e.addTask("a", map[string]string{"a.txt": "a\n"})
	first := e.mustLand()
	require.Len(t, first, 1)
	require.Equal(t, registry.StateLanded, first[0].State)
	e.setTask("a", func(tk *registry.Task) {
		tk.State = registry.StateQueued
		tk.QueuedAt = e.clock.Now()
	})
	before := e.baseSHA()

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateLanded, out[0].State)
	assert.Contains(t, out[0].Detail, "recovered")
	assert.Equal(t, registry.StateLanded, e.task("a").State)
	assert.Equal(t, before, e.baseSHA())
	assert.Empty(t, e.events(queue.EventBounced))
}

func TestLandStopsWhenBaseMovesBackBeforeFastForward(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	e.addTask("a", map[string]string{"a.txt": "a\n"})
	e.commitOnMain("tip", map[string]string{"m.txt": "m\n"})
	var rewound string
	e.opts.Git = hookGit{Runner: e.repo.Git, before: func(_ string, args []string) {
		if len(args) > 1 && args[0] == "worktree" && args[1] == "list" && rewound == "" {
			e.git(e.repo.Dir, "reset", "--hard", "HEAD~1")
			rewound = e.baseSHA()
		}
	}}

	out, err := e.land(context.Background())

	require.Error(t, err)
	assert.Empty(t, out)
	assert.Equal(t, registry.StateQueued, e.task("a").State)
	assert.Equal(t, rewound, e.baseSHA())
}

func TestLandTreatsPathsAsLiterals(t *testing.T) {
	t.Parallel()
	cfg := "base: main\ngenerated:\n  - path: gen\n    regenerate: \"printf 'regen\\\\n' > 'gen/[ab].txt'\"\n"
	seed := map[string]string{"gen/[ab].txt": "seed\n", "gen/a.txt": "seed\n"}
	e := newEnv(t, cfg, seed)
	e.addTask("t", map[string]string{"gen/[ab].txt": "task\n", "gen/a.txt": "task a\n"})
	e.commitOnMain("base side", map[string]string{"gen/[ab].txt": "base\n"})

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateLanded, out[0].State, out[0].Detail)
	assert.Equal(t, "task a", e.git(e.common, "show", "refs/heads/main:gen/a.txt"))
	assert.Equal(t, "regen", e.git(e.common, "show", "refs/heads/main:gen/[ab].txt"))
}
